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
	// this library decodes Layer III only).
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
// memory, a cached header for fast resync, and whether the cold-start rule
// described at DecodeFrame may be applied), so frames from the same stream
// must be decoded in order with the same Decoder. Reset clears all of it. A
// Decoder is not safe for concurrent use; use one per goroutine.
type Decoder struct {
	d *dec.Decoder
	// coldStarted is set when the cold-start rule supplies a frame, and stays
	// set across later misses. It is cleared by Reset, and when minimp3 finds
	// a frame by its own search: with no cached header, or after skipping
	// bytes (a search at offset 0 right after a synced frame is not detected
	// and leaves it set). While it is set the rule is not tried.
	coldStarted bool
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
// fills data exactly. When it finds no frame that way, go-mp3's own
// cold-start rule also accepts the first frame of a short run of Layer III
// frames: 1 to 10 frames at the start of data, or right after one or more
// leading tags, that end where a recognized tag begins (ID3v1, ID3v2, APEv2
// with a header, Lyrics3), or, for 2 or more frames, at bytes that are not a
// frame; 2 to 10 frames anywhere in data that end where a recognized tag
// begins; or frames right after a leading tag that end exactly at the end of
// data. A single frame followed by junk or padding, a single frame after
// junk, frames after junk that end in junk, and free-format or Layer I/II
// short streams may still decode nothing. The cold-start rule supplies at
// most one run until minimp3 again finds a frame by its own search, with no
// frame before it or after skipping bytes, or until Reset: after a run it
// supplied, a later short run is not decoded until then, whether it is a
// second short stream, whatever lies between, or the tail of the first one
// after a corrupt gap. This keeps a loop over one large buffer linear in its
// length.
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
//     as usual (a streaming caller would instead append more data and
//     retry, since nothing conclusive was found).
//   - n == 0, info.FrameBytes > 0, info.Layer == 3: a Layer III frame was
//     found and consumed but produced no samples. This is normal during
//     MP3 resync (e.g. right after a stream cut) and is not an error; err
//     is nil. The caller still advances by info.FrameBytes.
//   - n == 0, info.FrameBytes > 0, info.Layer is 1 or 2: a valid Layer I
//     or II frame was found and sized, but this decoder does not decode
//     it. err is ErrUnsupported; the caller can still advance by
//     info.FrameBytes to skip over it.
func (d *Decoder) DecodeFrame(data []byte, pcm []float32) (n int, info FrameInfo, err error) {
	cold := !d.d.HeaderCached() // sync was lost, so minimp3 searches from a reset state
	if size := d.d.InSyncFrameSize(data); size > 0 {
		data = data[:size]
	}
	var di dec.FrameInfo
	samples := d.d.DecodeFrame(data, pcm, &di)
	switch {
	case di.Layer != 0 && (cold || di.FrameOffset > 0):
		// minimp3 found this frame by its own search (the fast path needs a
		// cached header and skips no bytes), so the cold-start rule may
		// supply a run again after the next loss of sync.
		d.coldStarted = false
	case di.Layer == 0 && di.FrameBytes > 0 && !d.coldStarted:
		// minimp3 found no frame in data: try the cold-start rule, and keep
		// the miss (which consumes all of data) when it finds nothing either.
		if off, end := dec.ColdStartSpan(data); end > 0 {
			var ci dec.FrameInfo
			if n := d.d.DecodeFrame(data[off:end], pcm, &ci); ci.Layer != 0 {
				ci.FrameBytes += off
				ci.FrameOffset += off
				samples, di = n, ci
				d.coldStarted = true
			}
		}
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

// Reset clears all stream state, so the next DecodeFrame call behaves as if
// d were freshly returned by NewDecoder. Call it before decoding an
// unrelated stream with the same Decoder.
func (d *Decoder) Reset() {
	d.d.Reset()
	d.coldStarted = false
}
