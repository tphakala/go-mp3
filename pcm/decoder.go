package pcm

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"time"

	mp3 "github.com/tphakala/go-mp3"
	"github.com/tphakala/go-mp3/internal/tag"
)

var (
	_ io.Reader   = (*Decoder)(nil)
	_ io.WriterTo = (*Decoder)(nil)
)

const (
	// maxFrameBytes is a safe upper bound on a single MP3 frame. A real
	// MPEG-1/2/2.5 Layer III frame tops out near 1441 bytes and minimp3 caps a
	// free-format frame at 2304; 2880 keeps a comfortable margin above both.
	// The decode loop keeps at least this many bytes buffered (when the source
	// still has them) so mp3.DecodeFrame always sees a complete frame. Task 6
	// turns this into the retained-tail size of the bounded resync window.
	maxFrameBytes = 2880
	// maxSamplesPerFrame is the Layer III samples-per-channel ceiling.
	maxSamplesPerFrame = 1152
	// maxChannels is the largest channel count this decoder produces.
	maxChannels = 2
	// bytesPerS16Sample is the size of one interleaved S16 sample.
	bytesPerS16Sample = 2
	// bytesPerF32Sample is the size of one interleaved float32 sample
	// (WithF32 output).
	bytesPerF32Sample = 4
	// readerBufSize backs the bufio.Reader; large enough that the 10-byte
	// ID3v2 and 4-byte frame-header peeks never hit bufio.ErrBufferFull.
	readerBufSize = 1 << 16
	// maxZeroReads bounds a run of (0, nil) reads inside fill. io.Reader
	// permits "nothing happened" returns, and a reader stuck returning them
	// would otherwise spin fill forever; after this many in a row fill latches
	// io.ErrNoProgress, exactly as bufio.Reader does. Surfacing a real error
	// (rather than leaving readErr nil) is essential: a nil readErr would let
	// finish mistake the give-up for a clean end and silently truncate a
	// merely-bursty source.
	maxZeroReads = 100

	// resyncWindowBytes is the search window mp3.DecodeFrame is handed while
	// recovering from a run of mid-stream garbage. It is far larger than a
	// single frame (maxFrameBytes) so DecodeFrame can skip the junk AND confirm
	// the next real frame within one window: confirmation needs the recovered
	// frame's body plus a following header, so a one-frame window could never
	// resync across garbage. The steady, post-first-audio decode stays on the
	// small maxFrameBytes window; decodeWindow also hands this wide window to the
	// first-frame decode, so frameBuf grows to this size once during construction
	// even for a clean stream, trading a larger one-time read-ahead for
	// robustness against a leading-junk first frame.
	resyncWindowBytes = 16 * 1024
	// frameHeaderSize is the MPEG frame header length in bytes: the sync word
	// plus the version/layer/bitrate/sample-rate fields frameLength reads.
	frameHeaderSize = 4
	// resyncRetainBytes is the tail kept when a full resync window turns out to
	// be all garbage. An unconfirmable real frame (one DecodeFrame could not
	// confirm because its body, plus the following header matchFrame needs to
	// confirm it, overran the window) can have its own header as low as
	// resyncWindowBytes - maxFrameBytes - frameHeaderSize: a max-size frame plus
	// that following header just reaches the window end. Retaining
	// maxFrameBytes + frameHeaderSize keeps the whole of any such header across
	// the discard boundary; retaining only maxFrameBytes could chop a header in
	// the last frameHeaderSize bytes and drop the frame during recovery. It stays
	// strictly below resyncWindowBytes, so discarding (window - retain) always
	// makes forward progress and the resync can never spin.
	resyncRetainBytes = maxFrameBytes + frameHeaderSize
	// resyncBudgetBytes bounds the total bytes skipped while hunting for the
	// next frame sync after the first audio frame (before it,
	// leadingJunkBudgetBytes applies). Past it the stream is declared corrupt
	// rather than scanned without limit, so a pure-garbage or badly-damaged
	// source fails fast instead of streaming megabytes of junk.
	resyncBudgetBytes = 128 * 1024
	// leadingJunkBudgetBytes bounds the bytes skipped before the first audio
	// frame, where handleNoFrame uses it in place of resyncBudgetBytes. A file
	// can start with more non-audio bytes than a mid-stream gap holds (a
	// mis-sized ID3v2 tag with cover art left over, a zero-filled lead-in). A
	// source that is not MP3 at all costs about this many bytes read, plus
	// resyncWindowBytes and the source buffer, before NewDecoder fails. As
	// reference points, the ffmpeg CLI decoded a stream behind 16 MiB of zero
	// bytes and the mpg123 CLI none behind 64 KiB (black-box runs, not part of
	// the test suite).
	leadingJunkBudgetBytes = 1 << 20
	// maxTrailerAllowance caps the budget a tag's declared size can add (see
	// trailerAllowance). An APEv2 size field can claim 4 GiB; 1 GiB keeps
	// resyncBudgetBytes plus the allowance far from int overflow on 32-bit
	// builds.
	maxTrailerAllowance = 1 << 30
)

// Info describes the decoded stream. SampleRate and Channels come from the
// first audio frame. A later frame of another sample rate ends Read with an
// error (a clean end when it follows the counted frames of a stream with a frame
// count), and a later frame with another channel count is converted to Channels
// (see Decoder.Read).
type Info struct {
	SampleRate int // samples per second
	Channels   int // number of channels (1 or 2)
	// TotalSamples is the number of samples per channel Read emits: exact
	// when the stream carries a Xing or VBRI frame count, otherwise estimated
	// from the byte length on a seekable source (the package documentation
	// says what the estimate counts), and 0 when unknown. Only an exact total
	// is the stream end for SeekToSample, and only when no frame of the stream
	// follows the counted frames and the stream holds all of them; an estimate
	// serves Duration and never stops decoding or seeking. Junk inside the
	// stream makes an exact total exceed what Read emits, by the frames the junk
	// destroyed and by the frames right after it that lose their bit reservoir.
	// A stream whose counted frames are followed by a frame of the same format
	// (clips joined back to back) plays those frames too, so Read emits more than
	// the count: TotalSamples stays the count taken at construction, and
	// SeekToSample walks past it. A stream that holds fewer frames than it counts
	// emits fewer, so the count is an upper bound there, and SeekToSample lands
	// where Read ends.
	TotalSamples uint64
	// EncoderDelay and EncoderPadding are the RAW LAME tag fields, 0 when
	// absent. They are not the window the decoder applies: the tag's delay
	// covers the encoder side only, so the head trim is EncoderDelay plus the
	// standard 529-sample synthesis delay and the tail trim is
	// EncoderPadding less that same 529 (never below zero), which is what
	// ffmpeg and mpg123 apply. A caller reconstructing the trim from these
	// two fields alone would disagree with the decoder by 529 at each end.
	EncoderDelay   int
	EncoderPadding int
}

// Duration reports the stream's playing time, or 0 when TotalSamples is
// unknown. The whole-seconds-plus-remainder split keeps the arithmetic exact
// and overflow-safe for stream lengths far beyond any real file.
func (i Info) Duration() time.Duration {
	const nsPerSecond = int64(time.Second)
	if i.TotalSamples == 0 || i.TotalSamples > math.MaxInt64 ||
		i.SampleRate <= 0 || int64(i.SampleRate) > math.MaxInt64/nsPerSecond {
		return 0
	}
	//nolint:gosec // G115: the guard above rejects every TotalSamples above math.MaxInt64.
	samples, rate := int64(i.TotalSamples), int64(i.SampleRate)
	whole, rem := samples/rate, samples%rate
	if whole > math.MaxInt64/nsPerSecond {
		return 0
	}
	ns, remNs := whole*nsPerSecond, rem*nsPerSecond/rate
	if ns > math.MaxInt64-remNs {
		return 0
	}
	return time.Duration(ns + remNs)
}

// config holds decoder options. f32 selects native float32 output
// (WithF32) over the default S16 conversion.
type config struct {
	f32 bool
}

// Option configures a Decoder.
type Option func(*config)

// Decoder decodes an MP3 stream into interleaved little-endian PCM: S16 (2
// bytes/sample) by default, or native float32 (4 bytes/sample) with
// WithF32. It implements io.Reader and io.WriterTo, mirroring the sibling
// pcm.Decoder shape (NewDecoder, Reset, Info, Read, WriteTo).
//
// A Decoder is not safe for concurrent use.
type Decoder struct {
	br   *bufio.Reader
	dec  *mp3.Decoder
	cfg  config
	info Info

	// frameBuf holds raw MP3 bytes read ahead of the decoder but not yet
	// consumed. The decode loop tops it up toward maxFrameBytes before each
	// mp3.DecodeFrame call (fill) and compacts the unconsumed tail forward in
	// place after each frame (consume), so its backing array is allocated once
	// and reused. Task 6 adds the sliding-window cap and retained-tail resync
	// on top of this same field.
	frameBuf []byte
	readErr  error // sticky error from filling frameBuf (io.EOF at a clean end)

	sampleBuf []float32 // reused mp3.DecodeFrame output (interleaved float32)
	s16Buf    []int16   // reused S16 quantization scratch
	outBuf    []byte    // reused packed output bytes; pending is a window into it
	pending   []byte    // decoded output not yet handed to Read/WriteTo

	// xingChecked marks that the check for a Xing/Info or VBRI tag has already
	// run, so it fires at most once per Reset, on the very first Layer III
	// frame encountered. A tag frame is metadata, never emitted as audio; the
	// parsed header is not kept, only what applyXing and applyVBRI take from it.
	xingChecked bool

	// probe and trailerBuf serve probeEnd's trailing tag search on a seekable
	// source. They live on the Decoder so a Reset does not allocate them again:
	// tag.TrailerStart takes &probe, which is pointer-shaped and so boxes
	// nothing, and trailerBuf is its read buffer.
	probe      seekReaderAt
	trailerBuf []byte

	// countEnd is the raw sample position where the frames a Xing or VBRI
	// frame count counts end, math.MaxUint64 without one. countSettled marks
	// that whether a frame of the stream follows them has been decided, and
	// runsOn is the answer (see settleCount).
	countEnd     uint64
	countSettled bool
	runsOn       bool

	// physEnd is the playable sample count the stream holds when it ends
	// before its counted frames do (a seek found it), math.MaxUint64 otherwise.
	physEnd uint64

	// Gapless-trim window, in per-channel sample positions of the raw decoded
	// stream (before any trim). gaplessStart is the LAME encoder delay plus the
	// standard lameDecoderDelay (the tag's delay field covers the encoder side
	// only; the decoder's own synthesis delay is added here, as ffmpeg and
	// mpg123 do): samples before it are dropped from the head. gaplessEnd is
	// the first sample to drop from the tail (pre-trim total minus the LAME
	// padding, plus the same lameDecoderDelay, which the padding field
	// over-counts by construction); it stays math.MaxUint64 when the total is
	// unknown, meaning no tail trim. producedSamples counts the per-channel
	// samples of the audio frames so far, plus those of the frames of the stream's
	// sample rate that decoded to no samples (leading ones, and ones after junk),
	// giving each new frame its position in that raw timeline. All three are set
	// by applyLAME and reset per Reset. settleCount reopens gaplessEnd to
	// math.MaxUint64 when a frame of the stream follows the counted frames.
	gaplessStart    uint64
	gaplessEnd      uint64
	producedSamples uint64

	// initialOffset is the source's absolute byte position when Reset ran,
	// captured before any read on a seekable source (0 otherwise). bufPos is
	// the source offset of frameBuf[0]: it starts at initialOffset plus the
	// leading ID3v2 tag and moves with every byte that leaves the front of
	// frameBuf (consume, handleNoFrame's clear, reseek). Anchoring on
	// initialOffset keeps every offset right for a pre-positioned file or an
	// io.SectionReader, not just a source that starts at 0.
	//
	// audioStart is the source offset of the anchor frame: the first frame of
	// the run that reaches the first frame yielding samples with no byte gap and
	// no format change (see decodeNextFrame), so it skips leading junk and tag
	// frames and may be a leading frame that decodes to no samples. The seek
	// walk counts frames from it and the length estimate measures bytes from
	// it. firstFrameBytes and firstBitrate (kbps, 0 for free format) are the
	// anchor frame's size and bitrate, which the estimate divides by.
	initialOffset   int64
	bufPos          int64
	audioStart      int64
	firstFrameBytes int
	firstBitrate    int

	// firstFrameSeen marks that an anchor frame has been taken. leadSamples is
	// the raw sample span of the leading frames that decoded to no samples:
	// they emit nothing but keep their place in the raw timeline (see
	// playStart).
	firstFrameSeen bool
	leadSamples    uint64

	// totalExact marks that Info.TotalSamples comes from a Xing or VBRI frame
	// count rather than the byte-length estimate; only an exact total ends a
	// seek, and only when no frame of the stream follows the counted frames
	// and the stream holds all of them.
	// trailerStart is the source offset where the tags recognized at the
	// end of a seekable stream begin, or -1 when none were found or the length
	// could not be measured.
	totalExact   bool
	trailerStart int64

	// src is the raw source retained from Reset so SeekToSample can re-seek it
	// (bufio.Reader alone cannot). seeker is that same source viewed as an
	// io.Seeker, cached at Reset so the seek path needs no repeated type
	// assertion; it is nil when the source does not implement io.Seeker, and
	// SeekToSample returns ErrSeekUnsupported in that case.
	src    io.Reader
	seeker io.Seeker

	// frameOff caches the absolute byte offset of each audio frame the seek
	// header walk has established: frameOff[i] is where frame i starts, with
	// frameOff[0] == audioStart. Entries are dense (0..len-1 all known) and are
	// appended only inside frameOffsets, by the same frameLength arithmetic as
	// the uncached walk, so a warmed walk returns byte-identical results while
	// resuming from the highest cached frame instead of re-walking from
	// audioStart. It assumes the source bytes are stable for the life of a Reset
	// binding, the same assumption the buffered reader already makes. Its
	// footprint is one int64 per frame walked, bounded by the stream's frame
	// count, so a deep seek into a long stream is the worst case; it grows only
	// on the seek path, never during a steady Read. Reset clears it (capacity
	// retained); a new source invalidates every offset.
	frameOff []int64

	done bool
	err  error // latched terminal error; cleared only by Reset
}

// NewDecoder reads enough of r to establish the stream configuration and
// returns a Decoder with Info populated. A nil reader, or a stream with no
// decodable MP3 frame, returns an error. Bytes before the first frame that are
// not a leading ID3v2 tag are skipped, up to about 1 MiB; more leading junk
// than that returns mp3.ErrCorruptStream. A source that implements io.Seeker
// but cannot report its position (a pipe) is treated as not seekable.
func NewDecoder(r io.Reader, opts ...Option) (*Decoder, error) {
	d := &Decoder{}
	if err := d.Reset(r, opts...); err != nil {
		return nil, err
	}
	return d, nil
}

// Reset rebinds the Decoder to a new source, reusing the internal buffers and
// the wrapped mp3.Decoder so a caller decoding many streams pays no per-stream
// allocation after warm-up, the length probe of a seekable source included. It
// clears any latched error and re-establishes Info from the new stream's first
// audio frame. A stream with no such frame fails with mp3.ErrCorruptStream, as
// does one whose LAME gapless window leaves no samples to play.
func (d *Decoder) Reset(r io.Reader, opts ...Option) error {
	if r == nil {
		return fmt.Errorf("go-mp3/pcm: nil reader")
	}
	d.cfg = config{}
	for _, o := range opts {
		o(&d.cfg)
	}

	if d.br == nil {
		d.br = bufio.NewReaderSize(r, readerBufSize)
	} else {
		d.br.Reset(r)
	}
	if d.dec == nil {
		d.dec = mp3.NewDecoder()
	} else {
		d.dec.Reset()
	}
	if d.sampleBuf == nil {
		d.sampleBuf = make([]float32, maxSamplesPerFrame*maxChannels)
	}

	d.src = r
	d.seeker = nil
	d.frameBuf = d.frameBuf[:0]
	d.frameOff = d.frameOff[:0] // seek offset cache: stale for a new source
	d.pending = nil
	d.readErr = nil
	d.done = false
	d.err = nil
	d.info = Info{} // cleared up front so a failed Reset leaves no stale metadata
	d.xingChecked = false
	d.countEnd = math.MaxUint64
	d.countSettled = false
	d.runsOn = false
	d.physEnd = math.MaxUint64
	d.gaplessStart = 0
	d.gaplessEnd = math.MaxUint64 // no tail trim until a LAME tag with a known total arms one
	d.producedSamples = 0
	d.initialOffset = 0
	d.bufPos = 0
	d.audioStart = 0
	d.firstFrameBytes = 0
	d.firstBitrate = 0
	d.firstFrameSeen = false
	d.leadSamples = 0
	d.totalExact = false
	d.trailerStart = -1

	// Anchor every source offset on the source's true starting position,
	// captured before any read, so a pre-positioned file or an io.SectionReader
	// is measured correctly. A SectionReader reports 0 here (its offsets are
	// relative to the section), which is exactly right. A source that cannot
	// report its position (a pipe *os.File implements io.Seeker but fails every
	// Seek) cannot be positioned by absolute offsets, so it is not seekable.
	if seeker, ok := r.(io.Seeker); ok {
		if cur, serr := seeker.Seek(0, io.SeekCurrent); serr == nil {
			d.seeker = seeker
			d.initialOffset = cur
		}
	}

	skipped, err := skipID3v2(d.br)
	if err != nil {
		d.err = err
		return d.err
	}
	d.bufPos = d.initialOffset + skipped

	// Eagerly decode the first audio frame so Info() is valid immediately and
	// its samples are queued for the first Read. decodeNextFrame checks the
	// very first Layer III frame for a Xing/Info tag and, if found, skips it
	// (never emitting its samples) and continues to the first real frame.
	if err := d.decodeNextFrame(); err != nil {
		if errors.Is(err, io.EOF) {
			if d.gaplessEnd != math.MaxUint64 && d.gaplessEnd <= max(d.gaplessStart, d.producedSamples) {
				d.err = fmt.Errorf("%w: the LAME gapless window leaves no samples to play", mp3.ErrCorruptStream)
			} else {
				d.err = fmt.Errorf("%w: no MP3 frame found", mp3.ErrCorruptStream)
			}
			return d.err
		}
		return d.err // decodeNextFrame already latched d.err
	}

	// A frame count counts the leading frames that decode to no samples, which
	// Read does not emit; leave them out so an exact total equals what Read
	// emits from the counted frames. playStart() - gaplessStart is 0 unless they outlast the head trim.
	if d.totalExact {
		d.info.TotalSamples -= min(d.info.TotalSamples, d.playStart()-d.gaplessStart)
	}

	if d.seeker != nil {
		d.probeEnd()
		if d.err != nil {
			// probeEnd latched a position-restore failure; surface it rather
			// than returning a decoder that would read from a bad offset.
			return d.err
		}
	}
	return nil
}

// playStart is the raw sample position of the first sample Read emits: the
// head trim, or the end of the leading frames that decode to no samples when
// they reach further. Playable sample s is raw sample s + playStart().
func (d *Decoder) playStart() uint64 { return max(d.gaplessStart, d.leadSamples) }

// Info returns the stream configuration. Valid after NewDecoder or Reset.
func (d *Decoder) Info() Info { return d.info }

// fill tops frameBuf up toward maxFrameBytes, the small window a steady decode
// needs. See fillTo.
func (d *Decoder) fill() { d.fillTo(maxFrameBytes) }

// decodeWindow is the byte span handed to DecodeFrame at the start of a decode
// step. Until the first audio frame establishes SampleRate it is the wide
// resync window, so DecodeFrame can see a complete first frame even when leading
// junk pushes that frame's FrameBytes (FrameOffset + body) past maxFrameBytes.
// With a too-small window DecodeFrame cannot confirm the real frame (its body
// plus the following header overrun the window) and instead locks onto a
// spurious sub-window sync, silently desyncing the whole stream (the
// l3-nonstandard-big-iscf vector). Once audio flows, contiguous frames start at
// offset 0 and fit maxFrameBytes, so the window narrows to the tight
// steady-state size. Because fillTo reaches its target before decoding, this
// widens the one-time construction read-ahead (and frameBuf's retained size) to
// resyncWindowBytes for every stream, not only ones with leading junk; that
// startup cost buys robustness the tight window cannot provide, and steady-state
// decoding is unaffected.
func (d *Decoder) decodeWindow() int {
	if d.info.SampleRate == 0 {
		return resyncWindowBytes
	}
	return maxFrameBytes
}

// fillTo tops frameBuf up toward target bytes from the underlying reader, so a
// following mp3.DecodeFrame always sees a complete frame while the source
// still has bytes. The steady decode passes maxFrameBytes; the first-frame
// decode and the mid-stream resync both pass the larger resyncWindowBytes (see
// decodeWindow) so DecodeFrame has room to skip a leading-junk or garbage run
// and still confirm the frame. It records the first read error
// (including io.EOF) in readErr and then does nothing on later calls.
func (d *Decoder) fillTo(target int) {
	if d.readErr != nil || len(d.frameBuf) >= target {
		return
	}
	if cap(d.frameBuf) < target {
		grown := make([]byte, len(d.frameBuf), target)
		copy(grown, d.frameBuf)
		d.frameBuf = grown
	}
	zeroReads := 0
	for len(d.frameBuf) < target {
		n, err := d.br.Read(d.frameBuf[len(d.frameBuf):target])
		d.frameBuf = d.frameBuf[:len(d.frameBuf)+n]
		if err != nil {
			d.readErr = err
			return
		}
		if n == 0 {
			// A (0, nil) read made no progress. Bound a run of them so a
			// pathological reader cannot spin this loop forever, and latch
			// io.ErrNoProgress (as bufio.Reader does) so the give-up surfaces
			// as a real error via finish. Leaving readErr nil here would let
			// finish report it as a clean io.EOF, silently truncating a source
			// that had only stalled in a burst.
			zeroReads++
			if zeroReads >= maxZeroReads {
				d.readErr = io.ErrNoProgress
				return
			}
			continue
		}
		zeroReads = 0
	}
}

// consume drops the first n bytes of frameBuf by compacting the unconsumed
// tail to the front of the same backing array, preserving its full capacity.
// Reslicing forward instead (frameBuf = frameBuf[n:]) would shrink the
// capacity below maxFrameBytes, forcing the next fill to re-allocate the whole
// buffer every frame; compaction keeps the steady-state decode allocation-free
// and is the same retain-the-tail operation Task 6's resync window needs. bufPos
// advances by n, so it stays the source offset of frameBuf[0].
func (d *Decoder) consume(n int) {
	remaining := copy(d.frameBuf, d.frameBuf[n:])
	d.frameBuf = d.frameBuf[:remaining]
	d.bufPos += int64(n)
}

// finish reports the terminal outcome once no further frames can be produced
// from the buffered bytes. A source that failed mid-stream (a read error other
// than a clean io.EOF) surfaces that error, latched, so a genuine I/O failure
// is never silently reported as a clean end. A clean exhaustion marks the
// decoder done and returns io.EOF.
func (d *Decoder) finish() error {
	if d.readErr != nil && !errors.Is(d.readErr, io.EOF) {
		d.err = d.readErr
		return d.err
	}
	d.done = true
	return io.EOF
}

// decodeNextFrame advances the stream to the next frame that yields audio,
// packs its samples into the output buffer, and points pending at them.
// Valid-but-skippable frames (resync, non-audio, trailing junk) are consumed
// and skipped. It returns io.EOF at a clean end, including once the gapless
// tail trim has passed its last playable sample and no frame of the stream
// follows the counted frames (nothing after it is decoded and no further bytes
// are read beyond the check for such a frame), and latches d.err on a decode
// error (e.g. an unsupported layer) and at a frame of another sample rate than
// the first audio frame's, unless that frame follows the counted frames, where
// it is a clean end. A frame with another channel count is converted to
// Info.Channels (convertChannels).
//
// The very first Layer III frame it sees (per Reset call) is checked for a
// Xing/Info or VBRI tag before being consumed. A tag frame is metadata, not
// audio: applyTagFrame records it and resets the frame decoder, and the loop
// continues to the next frame without ever packing its (meaningless) decoded
// samples into pending. Until a frame yields samples it also places the
// anchor (audioStart) and counts the leading frames that decode to no samples
// into the raw timeline; after the first audio frame a frame of the stream's
// sample rate that decodes to no samples (one the frame decoder lost its bit
// reservoir for after junk) keeps its place in it too.
func (d *Decoder) decodeNextFrame() error {
	if d.done {
		return io.EOF
	}
	// The search state resets the moment a real frame is found (see resyncRun).
	run := resyncRun{window: d.decodeWindow(), nextTag: -1}
	// While no frame has yielded samples (only in Reset's first call, which
	// returns only after emitting): prevEnd is the source offset where the
	// previous confirmed non-tag frame ended and anchorRate the anchor frame's
	// sample rate, so a gap or a format change moves the anchor. afterTag hands
	// the frame after a Xing or VBRI tag frame to the reset decoder alone.
	var prevEnd int64
	var anchorRate int
	afterTag := false
	for {
		if d.producedSamples >= d.gaplessEnd && !d.settleCount() {
			// A LAME tag and a frame count armed the tail trim and the last
			// playable sample is out (checked before every frame, so leading or
			// head-trimmed frames that reach it stop here too), and no frame of
			// the stream follows the counted frames: every later sample would be
			// dropped by the tail trim anyway, so the trailer is neither searched
			// nor read any further (settleCount reads the headers of the counted
			// frames still ahead and of the frame after them, and that frame's
			// body only when it has the stream's format). finish still reports a
			// source failure the read-ahead has already met: the early end does
			// not hide an error the source returned.
			return d.finish()
		}
		d.fillTo(run.window)
		if len(d.frameBuf) == 0 {
			return d.finish() // reader exhausted, nothing buffered
		}

		in := d.frameBuf
		if afterTag {
			afterTag = false
			in = soleFrame(in)
		}
		n, fi, err := d.dec.DecodeFrame(in, d.sampleBuf)
		// Inside a tag the search followed (see handleMiss), the window that
		// reaches the end the tag declares restarts the decode there, as at the
		// start of a stream, unless the search found a frame before that end (a
		// tag that overstates its size keeps its audio). The miss before made the
		// frame decoder skip its lead step for input that does not start with a
		// tag, so a short stream right after the tag would otherwise be skipped
		// for a longer one behind it.
		if err == nil && run.skipped > 0 && run.nextTag >= d.bufPos && run.nextTag < d.bufPos+int64(len(in)) {
			if cut := int(run.nextTag - d.bufPos); fi.FrameBytes == 0 || fi.Layer == 0 || fi.FrameOffset >= cut {
				d.dec.Reset()
				n, fi, err = d.dec.DecodeFrame(in[cut:], d.sampleBuf)
				fi.FrameOffset += cut
				fi.FrameBytes += cut
			}
		}
		if err != nil {
			// A Layer I/II frame yields mp3.ErrUnsupported. This is terminal by
			// choice: skipping and continuing would mask a malformed or mixed
			// stream, so the decoder stops here rather than dropping frames.
			d.err = err
			return d.err
		}
		if fi.FrameBytes == 0 || (n == 0 && fi.Layer == 0) {
			// No confirmable frame in the buffered window: mid-stream garbage, a
			// truncated final frame, or a clean end of trailing non-frame bytes.
			if proceed, err := d.handleMiss(&run); !proceed {
				return err
			}
			continue // buffer advanced; retry the (possibly widened) window
		}

		// A confirmable frame (audio, or a resync frame that yields no samples):
		// any garbage run is over, so return to the steady, small window.
		run = resyncRun{window: d.decodeWindow(), nextTag: -1}

		if !d.xingChecked && fi.Layer == 3 {
			d.xingChecked = true
			if d.applyTagFrame(fi) {
				afterTag = true
				continue // tag frame: metadata only, never emitted as audio
			}
		}

		// Take the anchor at the first confirmed non-tag frame, and move it while
		// no frame has yielded samples whenever bytes were skipped since the
		// previous frame or the format changed: the port resets all its state in
		// either case (internal/dec/decode.go, header.go hdrCompare), so the
		// frames before carry nothing into the frames after, and the seek walk
		// can neither cross a gap nor size two formats with one spf. This runs
		// before the n == 0 skip below, because a reservoir-dependent first frame
		// decodes with n == 0 and still anchors the walk.
		start := d.bufPos + int64(fi.FrameOffset)
		if d.startsRun(fi, start, prevEnd, anchorRate) {
			d.firstFrameSeen = true
			d.audioStart = start
			d.firstFrameBytes = fi.FrameBytes - fi.FrameOffset
			d.firstBitrate = fi.Bitrate
			anchorRate = fi.SampleRate
			d.restartTimeline()
		}
		prevEnd = d.bufPos + int64(fi.FrameBytes)

		d.consume(fi.FrameBytes)
		if n == 0 {
			d.countNoSampleFrame(fi.SampleRate)
			continue // valid-but-skippable frame; keep looking for audio
		}
		if d.info.SampleRate == 0 {
			// First audio frame establishes the stream configuration; the raw
			// timeline so far is the leading frames that decoded to no samples.
			d.info.SampleRate = fi.SampleRate
			d.info.Channels = fi.Channels
			d.leadSamples = d.producedSamples
		} else if fi.SampleRate != d.info.SampleRate {
			return d.endAtRateChange(fi.SampleRate)
		}

		// Place this frame in the raw (pre-trim) per-channel timeline and
		// intersect it with the gapless keep-window [gaplessStart, gaplessEnd).
		frameStart := d.producedSamples
		frameEnd := frameStart + uint64(n)
		d.producedSamples = frameEnd
		if frameEnd > d.gaplessEnd {
			d.settleCount() // decide before the tail trim clips this frame
		}

		if frameEnd <= d.gaplessStart {
			continue // entirely within the head trim: emit nothing, keep decoding
		}
		lo, hi := max(frameStart, d.gaplessStart), min(frameEnd, d.gaplessEnd)
		if lo >= hi {
			// Degenerate window (e.g. a malformed tag with delay >= end): no
			// playable audio remains from here on. finish reports a source
			// failure the read-ahead has met.
			return d.finish()
		}
		d.convertChannels(n, fi.Channels)
		skip := int(lo-frameStart) * d.info.Channels
		count := int(hi-lo) * d.info.Channels
		d.packOutput(d.sampleBuf[skip : skip+count])
		return nil
	}
}

// countNoSampleFrame keeps the place of a frame of sample rate rate that decoded
// to no samples in the raw timeline the gapless window, a frame count and the
// seek walk all count in, though it emits nothing, as minimp3 and the ISO
// references drop it. Before the first audio frame that is a leading frame;
// after it, a frame the frame decoder lost its bit reservoir for, after junk.
// A frame of another sample rate does not count: the seek walk stops there.
func (d *Decoder) countNoSampleFrame(rate int) {
	if d.info.SampleRate == 0 || rate == d.info.SampleRate {
		d.producedSamples += uint64(samplesPerFrame(rate))
	}
}

// endAtRateChange ends the stream at a frame of sample rate rate, which is not
// the first audio frame's: Info is fixed there and a sample rate cannot be
// converted. A frame of another rate that follows the counted frames ends the
// stream cleanly, as the frame count says it does; anywhere else the stream is
// cut short, and the caller is told.
func (d *Decoder) endAtRateChange(rate int) error {
	if d.producedSamples >= d.countEnd {
		return d.finish()
	}
	d.err = fmt.Errorf("%w: the stream changes sample rate from %d Hz to %d Hz",
		mp3.ErrUnsupported, d.info.SampleRate, rate)
	return d.err
}

// restartTimeline starts the raw timeline again at a new anchor frame. The
// leading no-sample frames counted so far are left behind, so the gapless
// window and an exact total, which a frame count and the LAME fields gave in
// the old timeline, move with it: both window edges come down by the samples
// left behind, and the total loses the part of them that lay inside the
// window, and the end of the counted frames (countEnd) comes down with the
// window edges. A frame count also counts frames the bytes skipped before the
// new anchor may have held; those cannot be known, as with junk later in a
// stream.
func (d *Decoder) restartTimeline() {
	left := d.producedSamples
	d.producedSamples = 0
	if left == 0 {
		return
	}
	if d.totalExact {
		d.info.TotalSamples -= min(d.info.TotalSamples, left-min(left, d.gaplessStart))
	}
	d.gaplessStart -= min(d.gaplessStart, left)
	if d.gaplessEnd != math.MaxUint64 {
		d.gaplessEnd -= min(d.gaplessEnd, left)
	}
	if d.countEnd != math.MaxUint64 {
		d.countEnd -= min(d.countEnd, left)
	}
}

// settleCount decides, once per Reset, whether a frame of the stream follows
// the frames its frame count counts, and when one does opens the tail trim so
// decoding runs on: clips joined back to back play through, with the first
// clip's head trim and no per-clip window, as ffmpeg and mpg123 play them.
// It reports the answer.
func (d *Decoder) settleCount() bool {
	if d.countSettled {
		return d.runsOn
	}
	runsOn, decided := d.framesAfterCount()
	if decided {
		d.settle(runsOn)
	}
	return runsOn
}

// settle records the decision whether a frame of the stream follows the
// counted frames, and when one does opens the tail trim.
func (d *Decoder) settle(runsOn bool) {
	d.countSettled, d.runsOn = true, runsOn
	if runsOn {
		d.gaplessEnd = math.MaxUint64
	}
}

// framesAfterCount reports whether a frame of the stream's sample rate and
// channel count, sized by its header and complete, begins where the counted
// frames end. frameBuf[0] is where the frame after producedSamples begins. It
// reads only what the check needs: the header of each counted frame still
// ahead, which steps over it, then the header of the frame after them and,
// when that has the stream's format, the rest of that frame. It decides from
// the bytes buffered, also when the source failed after them. decided is false
// when a source failure left the counted frames, or the frame that follows
// them, incomplete in the buffer: finish reports it.
func (d *Decoder) framesAfterCount() (runsOn, decided bool) {
	if d.info.SampleRate == 0 || d.countEnd == math.MaxUint64 || d.firstBitrate == 0 {
		return false, true
	}
	srcFailed := func() bool { return d.readErr != nil && !errors.Is(d.readErr, io.EOF) }
	spf := uint64(samplesPerFrame(d.info.SampleRate))
	off := 0
	for range (d.countEnd - min(d.countEnd, d.producedSamples)) / spf {
		d.fillTo(off + frameHeaderSize)
		if off > len(d.frameBuf) { // a counted frame is cut short
			return false, !srcFailed()
		}
		l, ok := frameLength(d.frameBuf[off:])
		if !ok {
			return false, !srcFailed()
		}
		off += l
	}
	d.fillTo(off + frameHeaderSize)
	if off > len(d.frameBuf) {
		return false, !srcFailed()
	}
	l, ok := streamFrame(d.frameBuf[off:], d.info.SampleRate, d.info.Channels)
	if ok {
		d.fillTo(off + l)
	}
	runsOn = ok && off+l <= len(d.frameBuf)
	return runsOn, runsOn || !srcFailed()
}

// startsRun reports whether the confirmed non-tag frame fi, starting at source
// offset start, takes the anchor: the first such frame, or while no frame has
// yielded samples, one that does not start at prevEnd (where the previous one
// ended) or whose sample rate or free-format-ness differs from the anchor's.
func (d *Decoder) startsRun(fi mp3.FrameInfo, start, prevEnd int64, anchorRate int) bool {
	if !d.firstFrameSeen {
		return true
	}
	if d.info.SampleRate != 0 {
		return false
	}
	return start != prevEnd || fi.SampleRate != anchorRate || (fi.Bitrate == 0) != (d.firstBitrate == 0)
}

// applyTagFrame checks the stream's first Layer III frame, described by fi and
// buffered in frameBuf, for a Xing/Info or VBRI tag. A tag frame is metadata,
// not audio: its fields are applied, the frame is consumed and the frame
// decoder is reset, and applyTagFrame reports true. The reset matters because
// decoding the tag frame saved its payload (the tag bytes) as bit reservoir,
// which the first audio frame would otherwise decode from whenever its
// main_data_begin is non-zero; SeekToSample resets the decoder after the tag
// frame, so both paths must start the audio from the reset state.
func (d *Decoder) applyTagFrame(fi mp3.FrameInfo) bool {
	// The frame's own bytes start at fi.FrameOffset, not index 0: with leading
	// garbage (or bytes DecodeFrame skipped to resync) the header is offset, so
	// every tag parse must slice from there.
	frame := d.frameBuf[fi.FrameOffset:fi.FrameBytes]
	if xh, ok := parseXing(frame, fi.SampleRate, fi.Channels); ok {
		d.applyXing(&xh, fi.SampleRate)
		// A LAME extension may follow the Xing fields; its encoder delay and
		// padding arm the gapless trim. applyXing has already set the pre-trim
		// TotalSamples applyLAME reads.
		if delay, padding, lok := parseLAME(frame, xh.lameStart); lok {
			d.applyLAME(delay, padding)
		}
	} else if vh, ok := parseVBRI(frame); ok {
		// A Fraunhofer VBRI tag sits at a fixed offset (36) rather than after
		// the side info, so it is a distinct check.
		d.applyVBRI(vh, fi.SampleRate)
	} else {
		return false
	}
	d.consume(fi.FrameBytes)
	d.dec.Reset()
	return true
}

// resyncRun is the state of one search for the next frame. window is the byte
// span handed to DecodeFrame: resyncWindowBytes until the first audio frame is
// decoded (see decodeWindow) and while skipping garbage, then the small
// maxFrameBytes for the steady decode. skipped is the running total of bytes
// discarded during the search, bounded by resyncBudgetBytes (or
// leadingJunkBudgetBytes before the first audio frame) plus allowance, the
// sizes of the tag that begins where the next frame was expected (or right
// after one unaccepted frame there) and of each further tag that begins where
// the previous one ends. nextTag is the source offset where such a further tag
// may begin, -1 when none is followed; it is the end of the tags followed so
// far, where decodeNextFrame restarts the decode when the search found no
// frame before it.
type resyncRun struct {
	window, skipped, allowance int
	nextTag                    int64
}

// handleMiss handles a miss, no confirmable frame in the buffered window. It
// reports whether to retry with more or other bytes; otherwise the stream ends
// with err (io.EOF at a clean end, or a source or corrupt-stream error).
//
// While nothing was discarded yet (run.skipped == 0), frameBuf[0] is the
// position right after a decoded frame, where a frame or a tag is expected;
// after a discard frameBuf[0] is arbitrary and a tag signature there would be
// coincidence. firstFrameSeen keeps this to bytes after the audio has started.
// A miss exactly where the trailing tags found at construction begin ends the
// stream without searching them past the window that reached them. Otherwise
// the tag there raises the budget, and so does a tag that begins right after
// one unaccepted frame there; the allowance is recomputed on every miss
// before the first discard, so a Lyrics3 end marker that arrives with the wider
// window is picked up.
// Before each discard, each further tag that begins where the previous one
// ends, within the bytes about to be discarded, raises it too. The search
// still goes through the tag's bytes, and decodeNextFrame restarts the decode
// at the end the followed tags declare when no frame was found before it.
func (d *Decoder) handleMiss(run *resyncRun) (proceed bool, err error) {
	if run.skipped == 0 && d.firstFrameSeen {
		if d.bufPos == d.trailerStart {
			// finish still reports a source error the read-ahead has met.
			return false, d.finish()
		}
		at := 0
		allowance, size := trailerAllowance(d.frameBuf)
		if allowance == 0 {
			// A single frame the frame decoder did not accept (one that fails
			// its cold-start checks) with a tag right behind it: the tag still
			// raises the budget, and the frame's own bytes count with it.
			if l, ok := frameLength(d.frameBuf); ok && l < len(d.frameBuf) {
				if a, sz := trailerAllowance(d.frameBuf[l:]); a > 0 {
					at, allowance, size = l, min(a+l, maxTrailerAllowance), sz
				}
			}
		}
		run.allowance = allowance
		run.nextTag = -1
		if size > 0 {
			run.nextTag = d.bufPos + int64(at) + size
		}
	}
	if d.readErr == nil && len(d.frameBuf) >= resyncWindowBytes {
		d.followTags(run)
	}
	return d.handleNoFrame(run)
}

// followTags raises run.allowance by each tag that begins at run.nextTag while
// that lies in the bytes handleNoFrame is about to discard, so at least
// resyncRetainBytes follow it, enough for any fixed tag header. No tag there
// ends the chain; a Lyrics3 tag whose end is not in view adds the largest size
// its format allows and ends it, since where it ends is unknown.
func (d *Decoder) followTags(run *resyncRun) {
	limit := d.bufPos + int64(len(d.frameBuf)-resyncRetainBytes)
	for run.nextTag >= d.bufPos && run.nextTag < limit {
		allowance, size := trailerAllowance(d.frameBuf[run.nextTag-d.bufPos:])
		if allowance == 0 {
			run.nextTag = -1
			return
		}
		// Sum in int64: two allowances near the cap would wrap an int on a
		// 32-bit build.
		run.allowance = int(min(int64(run.allowance)+int64(allowance), maxTrailerAllowance))
		if size == 0 {
			run.nextTag = -1 // a Lyrics3 tag whose end is not in view
		} else {
			run.nextTag += size // every tag has a positive size, so the chain advances
		}
	}
}

// handleNoFrame decides what to do when mp3.DecodeFrame found no confirmable
// frame in the buffered window (mid-stream garbage, a truncated final frame, or
// a clean end). It updates run's window and skipped count and reports whether
// the caller should retry; otherwise the stream ends with err.
//
// While the source still has bytes, the miss is treated as recoverable garbage:
// the search window widens to resyncWindowBytes (giving DecodeFrame room to skip
// the junk and confirm the next frame in one pass), and once a full window is
// still all garbage the confirmed-garbage head is discarded while a frame-sized
// tail is retained, so a frame bridging the discard boundary is not lost. It
// gives up with mp3.ErrCorruptStream only after skipping more than the budget
// (resyncBudgetBytes, or leadingJunkBudgetBytes before the first audio frame,
// plus run.allowance), so a pure-garbage source fails fast rather than
// scanning without limit. At true EOF a leftover whose frame header overruns
// the remaining bytes is a truncated frame (mp3.ErrCorruptStream); any other
// leftover (an ID3v1 tag, trailing padding) is a clean end, reported by finish.
func (d *Decoder) handleNoFrame(run *resyncRun) (proceed bool, err error) {
	if d.readErr == nil {
		run.window = resyncWindowBytes
		if len(d.frameBuf) < resyncWindowBytes {
			return true, nil // read more before judging this garbage
		}
		discard := len(d.frameBuf) - resyncRetainBytes
		run.skipped += discard
		budget := resyncBudgetBytes
		if d.info.SampleRate == 0 {
			budget = leadingJunkBudgetBytes // before the first audio frame
		}
		if run.skipped > budget+run.allowance {
			d.err = fmt.Errorf("%w: no frame sync within %d bytes", mp3.ErrCorruptStream, run.skipped)
			return false, d.err
		}
		d.consume(discard)
		return true, nil
	}
	if errors.Is(d.readErr, io.EOF) && truncatedFrame(d.frameBuf) {
		d.err = wrapTruncation()
		return false, d.err
	}
	d.consume(len(d.frameBuf))
	return false, d.finish() // clean end (or a latched read error)
}

// trailerAllowance returns how many bytes beyond the skip budget
// (resyncBudgetBytes, or leadingJunkBudgetBytes before the first audio frame)
// may be searched for the next frame when b, the bytes where that frame was
// expected, begins with a tag: the size the tag declares, or
// tag.MaxLyrics3Size for a Lyrics3 tag whose end is not yet in b, capped at
// maxTrailerAllowance. It is 0 when b does not begin with a recognized tag.
// size is the declared size, where a further tag may begin, or 0 when there is
// no tag or its end is not in view.
// Nothing is skipped: the tag's bytes are still searched, so frames after the
// tag are found as before and a trailer made of the tag ends the stream cleanly
// instead of overrunning the budget, and the decode restarts exactly at the
// declared end when the search finds no frame before it.
func trailerAllowance(b []byte) (allowance int, size int64) {
	k, size := tag.At(b)
	switch {
	case k == tag.None:
		return 0, 0
	case k == tag.Lyrics3 && size == 0:
		return tag.MaxLyrics3Size, 0
	}
	return int(min(size, maxTrailerAllowance)), size
}

// soleFrame returns b cut to the frame at its start when the header sizes that
// frame and it lies complete in b, else b. mp3.DecodeFrame accepts a frame
// that fills its input without the confirming headers that follow it, which a
// short stream lacks; the frames handed this way are known to start at b[0]
// (one after a tag frame, or one the seek header walk located).
func soleFrame(b []byte) []byte {
	if l, ok := frameLength(b); ok && l <= len(b) {
		return b[:l]
	}
	return b
}

// truncatedFrame reports whether buf begins with a valid MPEG frame header whose
// declared length runs past the bytes present, i.e. a frame cut short at end of
// input.
//
// Offset 0 is the discriminator, and only offset 0 is trusted. In a healthy
// stream a genuine final frame cut short starts exactly where the decoder
// expected the next frame's sync: consume compacts every preceding complete
// frame away, so the leftover this sees at EOF begins at that frame's own
// header. A valid-looking header at a deeper offset is then an incidental byte
// match inside trailing non-frame bytes (an ID3v1 tag, padding, an arbitrary
// binary blob), which must end the stream cleanly rather than raise
// mp3.ErrCorruptStream. Scanning every offset conflated the two and
// false-rejected healthy streams whose trailer happened to satisfy frameLength
// somewhere inside.
//
// One case this deliberately gives up: if un-resynced mid-stream garbage sits
// immediately before a genuinely truncated final frame, offset 0 is that garbage
// (frameLength fails there) and the real header is deeper, so the truncation is
// reported as a clean io.EOF rather than mp3.ErrCorruptStream. That is an
// accepted trade-off, not an oversight: the stream is already corrupt, no audio
// is lost (the unusable tail frame is dropped either way), only the terminal
// error type changes, and it buys freedom from the far more common trailing-junk
// false-positive. TestTruncatedFrameOffsetZeroOnly's deeper-offset case pins the
// underlying rule: a valid header past offset 0 reports a clean end.
//
// The offset is the only usable signal: an adversarial trailer can carry a header
// byte-identical to a real frame of this stream, so no sample-rate or side-info
// check separates them, and a minimum-length check would wrongly reject a real
// frame truncated down to a handful of bytes. A complete final frame that
// continues the stream is decoded and consumed by mp3.DecodeFrame even when a
// trailer follows it, so the leftover seen here then begins with the trailer. A
// complete final frame with no stream context (all its bytes present, nothing
// confirming it) still reports false, a clean end.
func truncatedFrame(buf []byte) bool {
	length, ok := frameLength(buf)
	return ok && length > len(buf)
}

// wrapTruncation reports a stream that ends inside a frame it promised as
// mp3.ErrCorruptStream. It is only ever called at a confirmed truncation (the
// io.EOF branch of handleNoFrame), so it takes no argument: the outcome is
// always the corrupt-stream sentinel wrapping a fixed message.
func wrapTruncation() error {
	return fmt.Errorf("%w: truncated frame at end of stream", mp3.ErrCorruptStream)
}

// applyXing takes a detected Xing/Info tag's frame count and, when it is
// present, derives TotalSamples from it. The LAME/Xing de-facto
// convention counts real audio frames only, excluding the tag frame itself
// (verified against several fixtures' raw header bytes: the field exactly
// equals the on-disk frame count minus the tag frame, with no further
// adjustment needed), so no further arithmetic is needed here beyond the
// samples-per-frame multiply, and the total is marked exact. The raw position
// where the counted frames end is kept in countEnd, for the check whether more
// frames follow them. When the flag is absent (or present but zero),
// TotalSamples is left for the length estimate.
func (d *Decoder) applyXing(xh *xingHeader, sampleRate int) {
	if xh.frames == 0 {
		return
	}
	d.info.TotalSamples = uint64(xh.frames) * uint64(samplesPerFrame(sampleRate))
	d.countEnd = d.info.TotalSamples
	d.totalExact = true
}

// applyVBRI takes a detected Fraunhofer VBRI tag's frame count and, when it is
// present and no length was established yet, derives TotalSamples from it (audio
// frames times samples-per-frame, the tag frame already excluded). Only the
// frame count is used; SeekToSample lands via the frameOffsets header walk and
// never consults the VBRI TOC. The raw position where the counted frames end
// is kept in countEnd, as for a Xing tag. A VBRI stream carries no LAME
// gapless extension, so no head/tail trim is armed here.
func (d *Decoder) applyVBRI(vh vbriHeader, sampleRate int) {
	if d.info.TotalSamples == 0 && vh.frames > 0 {
		d.info.TotalSamples = uint64(vh.frames) * uint64(samplesPerFrame(sampleRate))
		d.countEnd = d.info.TotalSamples
		d.totalExact = true
	}
}

// lameDecoderDelay is the standard Layer III synthesis delay (528 + 1
// samples per channel) that the LAME tag convention leaves out of its
// encoder-delay field: a gapless decoder skips delay + 529 samples at the
// head and padding - 529 at the tail, so the emitted audio lines up sample
// for sample with the encoder's input. ffmpeg and mpg123 (--gapless) both
// apply exactly this offset, and the root package's EncoderDelay/TotalDelay
// split documents the same constant from the encoder side. Before this
// offset was applied here the output ran 529 samples late and lost the last
// 529 real samples to the tail trim.
const lameDecoderDelay = 529

// gaplessTrims converts a LAME tag's encoder delay and padding fields into
// the per-channel sample counts a gapless decoder drops at the head and at
// the tail: head = delay + lameDecoderDelay, tail = padding -
// lameDecoderDelay (never below zero). The single source of truth for the
// trim arithmetic; applyLAME and the tests' independent ground truth both
// use it.
func gaplessTrims(delay, padding int) (head, tail int) {
	return delay + lameDecoderDelay, max(padding-lameDecoderDelay, 0)
}

// applyLAME records a detected LAME extension's encoder delay and padding and
// arms the gapless-trim window. The head trim drops the first
// delay+lameDecoderDelay samples-per-channel; the tail trim drops the last
// padding-lameDecoderDelay samples-per-channel (never fewer than zero) at the
// true end, which needs the stream's total length. It reads the pre-trim total
// from d.info.TotalSamples as applyXing set it (frames * samplesPerFrame).
//
// When that total is known, applyLAME sets gaplessEnd = total - tail and
// reduces TotalSamples by head+tail (which equals delay+padding whenever the
// padding covers the decoder delay, the normal case), so Duration reflects the
// playable length and the emitted count equals TotalSamples. When the total is
// unknown (no frame count), only the head is trimmed (gaplessEnd stays open)
// and TotalSamples is left at 0 for Reset's CBR fallback to decide. Negative
// inputs (a malformed field) are ignored.
func (d *Decoder) applyLAME(delay, padding int) {
	if delay < 0 || padding < 0 {
		return
	}
	d.info.EncoderDelay = delay
	d.info.EncoderPadding = padding
	headTrim, tailTrim := gaplessTrims(delay, padding)
	head := uint64(headTrim)
	d.gaplessStart = head

	preTrim := d.info.TotalSamples
	if preTrim == 0 {
		return // total unknown: head-only trim, tail left open, TotalSamples 0
	}

	tail := min(uint64(tailTrim), preTrim)
	d.gaplessEnd = preTrim - tail

	if head+tail > preTrim {
		d.info.TotalSamples = 0
	} else {
		d.info.TotalSamples = preTrim - head - tail
	}
}

// probeEnd measures a seekable source once at construction: it records where
// the tags recognized at the end of the stream begin (trailerStart), and when
// no frame count supplied TotalSamples, estimates it from the byte length.
//
// The length is an ESTIMATE. The span runs from the anchor frame to the
// trailing tags tag.TrailerStart finds (ID3v1, APEv2 with or without a header,
// Lyrics3, an appended ID3v2 tag with a "3DI" footer). Dividing it by the
// nominal frame size of the anchor frame's bitrate with one byte of slack makes
// the frame count exact for a CBR stream whose padding keeps the average frame
// size, as LAME's does (any run of n frames stays within one byte of n times
// the nominal size), and trailing bytes round the count up by one frame only
// once they come within two bytes of a whole frame. A free-format stream
// divides by the anchor frame's own size instead. The leading frames that
// decode to no samples and the head trim are left out through playStart, as
// Read leaves them out. Trailing bytes that are not a tag
// count as audio, and a VBR stream without a frame count is only approximated.
// A length whose sample count would not fit in an int64 leaves TotalSamples at
// 0 (unknown). SeekToSample never treats the estimate as the stream end.
//
// The probe moves the source and then restores its exact prior read position,
// so it does not disturb decoding: bufio and frameBuf already hold everything
// read so far, and reading resumes from precisely where the source was left.
// It allocates only on its first run (the trailer scratch buffer), so Reset
// stays allocation free after warm-up.
func (d *Decoder) probeEnd() {
	// The caller guarantees d.seeker != nil, so the source is an io.ReadSeeker.
	rs, ok := d.src.(io.ReadSeeker)
	if !ok {
		return
	}
	cur, err := rs.Seek(0, io.SeekCurrent)
	if err != nil {
		return
	}
	end, err := rs.Seek(0, io.SeekEnd)
	if err != nil {
		return
	}
	// TrailerStart never returns an offset at or below audioStart, so a false
	// match on a very short file cannot zero out the span. Its reads move the
	// source; the SeekStart below restores the read position regardless.
	if d.trailerBuf == nil {
		d.trailerBuf = make([]byte, tag.TrailerScratchSize)
	}
	d.probe = seekReaderAt{rs}
	audioEnd := tag.TrailerStart(&d.probe, d.audioStart, end, d.trailerBuf)
	d.probe = seekReaderAt{} // a later Reset binds another source; do not keep this one reachable through d.probe
	if _, err := rs.Seek(cur, io.SeekStart); err != nil {
		// The trailer probe moved the source and it could not be put back.
		// Continuing would decode from the wrong offset, so fail rather than
		// emit silently-wrong audio.
		d.err = fmt.Errorf("go-mp3/pcm: restoring read position after length probe: %w", err)
		return
	}
	if audioEnd < end {
		// Only found tags mark the end: a source without trailing tags that
		// grows after construction (a file still being written) is never cut at
		// its old length.
		d.trailerStart = audioEnd
	}

	if d.totalExact || d.firstFrameBytes <= 0 {
		return
	}
	audioBytes := audioEnd - d.audioStart
	if audioBytes <= 0 {
		return
	}
	sampleRate := int64(d.info.SampleRate)
	spf := int64(samplesPerFrame(d.info.SampleRate))
	var frames int64
	if d.firstBitrate > 0 && audioBytes < math.MaxInt64/(8*48000) {
		frames = (audioBytes + 1) * 8 * sampleRate / (spf * int64(d.firstBitrate) * 1000)
	} else {
		frames = audioBytes / int64(d.firstFrameBytes)
	}
	if frames <= 0 || frames > math.MaxInt64/spf {
		return // nothing to count, or a length whose sample count overflows
	}
	//nolint:gosec // G115: frames and spf are positive.
	d.info.TotalSamples = uint64(frames*spf) - min(uint64(frames*spf), d.playStart())
}

// packOutput packs the given interleaved float32 samples (a sub-slice of
// sampleBuf, already narrowed to the gapless keep-window) into pending, in
// the byte format d.cfg selects. It is the single place that knows the
// output byte format: everything upstream (the gapless trim, the decode
// loop, pending buffering) is unaware of the pack width or format.
func (d *Decoder) packOutput(samples []float32) {
	if d.cfg.f32 {
		d.packOutputF32(samples)
		return
	}
	d.packOutputS16(samples)
}

// packOutputS16 quantizes samples to S16 little-endian bytes (the default
// output) and points pending at them.
func (d *Decoder) packOutputS16(samples []float32) {
	ns := len(samples)
	if cap(d.s16Buf) < ns {
		d.s16Buf = make([]int16, ns)
	}
	d.s16Buf = d.s16Buf[:ns]
	convertF32toS16(d.s16Buf, samples)

	need := ns * bytesPerS16Sample
	if cap(d.outBuf) < need {
		d.outBuf = make([]byte, need)
	}
	d.outBuf = d.outBuf[:need]
	for i, v := range d.s16Buf {
		binary.LittleEndian.PutUint16(d.outBuf[i*bytesPerS16Sample:], uint16(v))
	}
	d.pending = d.outBuf
}

// packOutputF32 packs samples as native little-endian float32 bytes (the
// WithF32 output, bypassing S16 conversion entirely) and points pending at
// them.
func (d *Decoder) packOutputF32(samples []float32) {
	need := len(samples) * bytesPerF32Sample
	if cap(d.outBuf) < need {
		d.outBuf = make([]byte, need)
	}
	d.outBuf = d.outBuf[:need]
	for i, v := range samples {
		binary.LittleEndian.PutUint32(d.outBuf[i*bytesPerF32Sample:], math.Float32bits(v))
	}
	d.pending = d.outBuf
}

// Read fills p with interleaved little-endian PCM (S16 by default, or
// float32 with WithF32). It returns (0, io.EOF) at a clean stream end and
// returns any latched terminal error on every later call. Short reads across
// a p that is not a whole number of samples are fine: pending is
// byte-granular, so a partial sample simply resumes on the next call.
//
// Every frame is played in the layout of the first audio frame (Info). A frame
// with another channel count is converted: a mono frame in a stereo stream goes
// to both channels, and a stereo frame in a mono stream becomes (L+R)*0.5,
// computed in float32 before any S16 conversion. A frame of another sample
// rate ends the stream: Read returns every sample before it, then an error
// wrapping mp3.ErrUnsupported that names both rates, which it latches. A
// successful SeekToSample clears it: a seek before the change reads on into the
// error again, and a seek past the change lands where Read stops, with a clean
// end. When the frame follows the frames a Xing or VBRI frame count counts, it
// is a clean end instead.
func (d *Decoder) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if d.err != nil {
		return 0, d.err
	}
	for len(d.pending) == 0 {
		if err := d.decodeNextFrame(); err != nil {
			return 0, err
		}
	}
	n := copy(p, d.pending)
	d.pending = d.pending[n:]
	return n, nil
}

// WriteTo drains all decoded PCM into w, implementing io.WriterTo so
// io.Copy(w, decoder) streams the whole decode in one call. A clean end
// returns (total, nil); io.EOF is swallowed per the io.WriterTo convention.
func (d *Decoder) WriteTo(w io.Writer) (int64, error) {
	if d.err != nil {
		return 0, d.err
	}
	var total int64
	if len(d.pending) > 0 {
		n, err := w.Write(d.pending)
		total += int64(n)
		d.pending = d.pending[n:]
		if err != nil {
			return total, err
		}
	}
	for {
		err := d.decodeNextFrame()
		if errors.Is(err, io.EOF) {
			return total, nil
		}
		if err != nil {
			return total, err
		}
		n, werr := w.Write(d.pending)
		total += int64(n)
		d.pending = d.pending[n:]
		if werr != nil {
			return total, werr
		}
	}
}
