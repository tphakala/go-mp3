package mp3

import (
	"errors"

	"github.com/tphakala/go-mp3/internal/dec"
)

// Sentinel errors returned by this package's decoding functions.
var (
	// ErrCorruptStream is reserved for the Phase 2 streaming layer (package
	// pcm), which can distinguish a genuinely corrupt payload from a normal
	// resync-skippable frame across a whole stream. DecodeFrame does not
	// return it: at the single-frame granularity, a frame that is valid but
	// produces no samples looks identical to a corrupt one, so returning
	// this error here would be a guess. It exists now so Phase 2 code can
	// reference mp3.ErrCorruptStream, the same way go-flac's pcm package
	// imports flac.ErrCRCMismatch.
	ErrCorruptStream = errors.New("go-mp3: corrupt stream")

	// ErrUnsupported is returned by DecodeFrame when it recognizes a valid
	// frame header for a layer this decoder does not decode (Layer I or II;
	// this library decodes Layer III only). pcm.Decoder also wraps it when a
	// stream changes its sample rate after the first audio frame, unless the
	// change follows the frames a Xing or VBRI frame count counts, where the
	// stream ends cleanly.
	ErrUnsupported = errors.New("go-mp3: unsupported stream")
)

// FrameInfo carries the facts DecodeFrame determined about the frame it
// just processed.
type FrameInfo struct {
	// Channels is the number of audio channels (1 or 2).
	Channels int
	// SampleRate is the sample rate in samples per second.
	SampleRate int
	// Layer is the MPEG audio layer (1, 2, or 3) of a recognized frame
	// header, or 0 if DecodeFrame could not confirm a frame in data (see
	// DecodeFrame). This decoder produces samples only for Layer 3.
	Layer int
	// Bitrate is the frame's bitrate in kilobits per second.
	Bitrate int
	// FrameBytes is the total number of bytes consumed by this call,
	// including any leading bytes skipped before frame sync (FrameOffset).
	// A caller advances its read position by FrameBytes to reach the next
	// frame. FrameBytes is 0 only when data was empty; see DecodeFrame for
	// the full breakdown of what a zero Channels/Layer/SampleRate paired
	// with a nonzero FrameBytes means.
	FrameBytes int
	// FrameOffset is the number of bytes skipped before the frame's sync
	// word was found.
	FrameOffset int
}

// Decoder decodes MPEG-1/2/2.5 Layer III (MP3) audio frame by frame. It
// carries state between calls (bit reservoir, filterbank and overlap
// memory, a cached header for fast resync, and the cold-start rule's state
// described at DecodeFrame), so frames from the same stream
// must be decoded in order with the same Decoder. Reset clears all of it. A
// Decoder is not safe for concurrent use; use one per goroutine.
type Decoder struct {
	d *dec.Decoder
	// coldStarted is set when the cold-start rule's search step supplies a
	// frame, and stays set across later misses. It is cleared by Reset and when
	// minimp3 finds a frame by its own search. While it is set the search step
	// is not tried; the lead step still is.
	coldStarted bool
	// missed is set when the last call with non-empty data found no frame, so
	// the caller may hand the next call any position (pcm discards all but the
	// tail of a garbage window). It is not set when that data began with a
	// Layer III frame header whose frame ran past its end (dec.ColdStartCut):
	// a caller appends to such data and retries at the same position. It is
	// cleared when a call returns a frame and by Reset. While it is set the
	// lead step needs a recognized tag at the start of data.
	missed bool
}

// NewDecoder returns a new Decoder with no stream state.
func NewDecoder() *Decoder {
	return &Decoder{d: dec.NewDecoder()}
}

// DecodeFrame decodes the first MP3 frame found in data into pcm as
// interleaved float32 samples in [-1, 1] (up to 1152 samples per channel,
// so pcm must have room for 1152*Channels), and returns the number of
// samples decoded per channel along with the frame's FrameInfo.
//
// A caller drives a stream by looping: decode, then advance its read
// position by info.FrameBytes, stopping once info.FrameBytes is 0 (or once
// the position reaches the end of the buffered data, whichever comes
// first: a search that finds nothing consumes the rest of data in one
// call, exactly like TestFullStreamMatchesOracle's loop in internal/dec).
//
// A frame that continues the stream the previous call decoded, and lies
// complete in data, is decoded even when what follows it is not a frame
// (an ID3v1 or APEv2 tag, padding, junk, the start of a different stream).
// So the last frame before a trailer is returned, and the next call
// consumes the trailer with info.Layer == 0. This rule is go-mp3's own
// addition to the minimp3 port, which confirms a frame only by the header
// after it. In a free-format stream, whose header does not carry the frame
// size, this rule keeps the frame only when no header of the same format
// starts anywhere after its own header in data. If a trailer happens to
// begin with four bytes that form a valid header of the stream's own format
// and is at least one frame long, those bytes are decoded as one more frame
// (up to 1152 samples per channel of noise); ID3v1, APEv2 with a header,
// Lyrics3, ID3v2 and zero padding never begin that way.
//
// With no frame before it (the first frame of a stream, or the first after a
// resync), minimp3 accepts a frame only when 10 frame headers of the same
// stream follow it, or fewer that run up to the end of data, or when it
// fills data exactly, so it decodes nothing of a short stream followed by a
// tag or junk, and its search skips a short stream in front of one it can
// confirm. go-mp3's own cold-start rule adds runs of 1 to 10 Layer III
// frames, each starting where the previous one ends. First, before minimp3
// searches, whenever the rule above for continuing frames does not apply: a
// run at the start of data, or right after up to 8 leading tags (ID3v1,
// ID3v2, APEv2 with a header, Lyrics3), that ends where a recognized tag
// begins, at the end of data, or at bytes that are not a frame of the run,
// unless minimp3's own rule above accepts it there. The run is decoded as a
// fresh Decoder decodes the same bytes: the decoder state is cleared first,
// as minimp3 clears it whenever it searches. So short streams back to back
// each decode, and a short stream in front of a longer one is not skipped.
// Two streams of the same format with nothing between them are one stream to
// the decoder, which carries its state across the join; a caller that knows
// of such a boundary calls Reset there. After a call that found no frame,
// data may start anywhere, so this step is taken then only when data begins
// with a recognized tag, or when that call's data began with the header of a
// Layer III frame (not free format) that ran past its end, so that a retry
// with more data appended gets this step as a fresh Decoder does. Second, only
// when minimp3 finds no frame in data: a run of 2 to 10 frames at the start
// of data or right after its leading tags, whatever follows it; a run anywhere
// in data that ends where a recognized tag begins; or a single frame that
// ends at the end of data. A run of one frame is accepted only when its side
// information is valid, its main_data_begin is 0 (it needs no earlier
// frame's data, as the first frame of a stream does) and, when it carries a
// CRC, the CRC matches; random bytes where a frame is expected pass these
// checks about once in 96 million times. The second step supplies at most
// one run until minimp3 again finds a frame by its own search, or until Reset
// (a search that finds nothing does not count), which keeps a loop over one
// large buffer linear in its length: after a run it supplied, a later run
// that follows junk is not decoded until then.
// Still not decoded: frames after junk that end in junk or padding; a run
// after junk when minimp3 confirms a later stream in data (through pcm, also
// a stream its read window cuts); a single frame after junk before an APEv2
// tag without a header; a run after junk once the second step was used;
// after a call that found no frame, unless its data began with a frame cut
// short by its end, a run at the start of data without a leading tag only by
// the second step: not after that step was used, and never a single frame
// that ends in junk; runs after a Lyrics3 tag longer than 16 KiB, except by
// the second step (a crafted Lyrics3v2 tag longer than 16 KiB with LYRICSEND
// in its first 5,120 bytes reads as Lyrics3v1, so a frame run inside it can
// decode); free-format and Layer I/II short streams.
//
// The return values combine as follows:
//
//   - n > 0: a Layer III frame was decoded; pcm[:n*info.Channels] holds
//     the interleaved samples, and err is nil.
//   - n == 0, info.FrameBytes == 0: data was empty; there is nothing left
//     to search. err is nil; this is the stream-end signal, not an error.
//   - n == 0, info.FrameBytes > 0, info.Layer == 0: no frame could be
//     confirmed in data (no frame header at all, a frame cut short at the
//     end of data, or a frame with no stream context and nothing after it
//     confirming it that the cold-start rule above does not accept
//     either), so it was all treated as skippable bytes (e.g. leading
//     garbage, an ID3 tag, or trailing padding). This is normal,
//     not an error; err is nil, and the caller advances by info.FrameBytes
//     as usual (a streaming caller would instead append more data and retry,
//     since nothing conclusive was found; that retry gets the first step, as
//     a fresh Decoder does, when this call's data began with a frame cut
//     short; a stream without a leading tag may still decode less, as listed
//     above).
//   - n == 0, info.FrameBytes > 0, info.Layer == 3: a Layer III frame was
//     found and consumed but produced no samples. This is normal during
//     MP3 resync (e.g. right after a stream cut) and is not an error; err
//     is nil. The caller still advances by info.FrameBytes.
//   - n == 0, info.FrameBytes > 0, info.Layer is 1 or 2: a valid Layer I
//     or II frame was found and sized, but this decoder does not decode
//     it. err is ErrUnsupported; the caller can still advance by
//     info.FrameBytes to skip over it.
func (d *Decoder) DecodeFrame(data []byte, pcm []float32) (n int, info FrameInfo, err error) {
	var di dec.FrameInfo
	var samples int
	size := d.d.InSyncFrameSize(data)
	var off, end int
	if size == 0 {
		off, end = dec.ColdStartLead(data, d.missed)
	}
	switch {
	case size > 0:
		// The frame continues the stream: the fast path decodes it with the
		// carried state.
		samples = d.d.DecodeFrame(data[:size], pcm, &di)
	case end > 0:
		// A short run at the start of data or after its leading tags: decode
		// its first frame as a fresh Decoder decodes these bytes. Clearing the
		// state is what minimp3 does whenever it searches; without it a run of
		// the previous stream's format would take the fast path with that
		// stream's reservoir and overlap.
		d.d.Reset()
		samples = d.decodeSpan(data, off, end, pcm, &di)
	default:
		samples = d.d.DecodeFrame(data, pcm, &di)
		switch {
		case di.Layer != 0:
			// minimp3 found this frame by its own search, so the search step
			// may supply a run again after the next loss of sync. A lead step
			// or fast-path decode must not reopen it: a loop over runs after
			// junk would then scan the rest of the buffer once per run.
			d.coldStarted = false
		case di.FrameBytes > 0 && !d.coldStarted:
			// minimp3 found no frame in data: try the search step, and keep
			// the miss (which consumes all of data) when it finds nothing
			// either.
			if off, end := dec.ColdStartSpan(data); end > 0 {
				var ci dec.FrameInfo
				if n := d.decodeSpan(data, off, end, pcm, &ci); ci.Layer != 0 {
					samples, di = n, ci
					d.coldStarted = true
				}
			}
		}
	}
	if di.FrameBytes > 0 {
		// After a miss the next call's data may start anywhere, except after a
		// miss on a frame cut short at the start of data, which a streaming
		// caller completes by appending to data and retrying at the same
		// position.
		d.missed = di.Layer == 0 && !dec.ColdStartCut(data)
	}

	info = FrameInfo{
		Channels:    di.Channels,
		SampleRate:  di.SampleRateHz,
		Layer:       di.Layer,
		Bitrate:     di.BitrateKbps,
		FrameBytes:  di.FrameBytes,
		FrameOffset: di.FrameOffset,
	}

	if samples == 0 && di.FrameBytes > 0 && di.Layer != 0 && di.Layer != 3 {
		err = ErrUnsupported
	}
	return samples, info, err
}

// decodeSpan decodes the first frame of the run data[off:end] that the
// cold-start rule supplied, and reports it as consumed from the start of data.
func (d *Decoder) decodeSpan(data []byte, off, end int, pcm []float32, di *dec.FrameInfo) int {
	n := d.d.DecodeFrame(data[off:end], pcm, di)
	di.FrameBytes += off
	di.FrameOffset += off
	return n
}

// Reset clears all stream state, so the next DecodeFrame call behaves as if
// d were freshly returned by NewDecoder. Call it before decoding an
// unrelated stream with the same Decoder.
func (d *Decoder) Reset() {
	d.d.Reset()
	d.coldStarted = false
	d.missed = false
}
