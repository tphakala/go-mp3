package pcm

import (
	"errors"
	"fmt"
	"io"
	"math"

	mp3 "github.com/tphakala/go-mp3"
)

// ErrSeekUnsupported is returned by SeekToSample when the source does not
// implement io.Seeker, or cannot be positioned by a frame-header walk (a
// free-format stream). It is a capability error: the decoder is left usable.
var ErrSeekUnsupported = errors.New("go-mp3/pcm: seek unsupported")

// ErrInvalidSeek is returned by SeekToSample for a negative sample index. It is
// an argument error: the decoder is left usable.
var ErrInvalidSeek = errors.New("go-mp3/pcm: invalid seek")

// seekPrimeFrames is the number of frames decoded and discarded ahead of the
// landing frame so its samples come out bit-exact. A frame's main_data can live
// in up to the previous ~511 bytes of bit-reservoir, and the MDCT overlap-add
// needs the preceding frame, so decoding straight at the target would yield
// wrong samples for the first frame or two. Ten lead-in frames already
// reproduce every fixture's landing frame bit-exact against a decode from the
// start; 16 keeps a comfortable margin.
const seekPrimeFrames = 16

// SeekToSample positions the decoder so the next Read or WriteTo yields audio
// starting at sampleIndex, counted in the playable (gapless-trimmed) per-channel
// timeline that Read emits, where sample 0 is the first playable sample. It
// returns the sample actually positioned at, which equals sampleIndex on
// success. When TotalSamples is non-zero and comes from a frame count, a seek to
// or past it lands at the stream end and returns it (the next read is io.EOF),
// or the samples the stream holds when it ends before the counted frames do:
// its source ends, the trailing tags found at construction begin, or a frame of
// another sample rate begins (junk in the middle ends the walk without telling
// where the stream ends, so the seek lands at the count then), unless a frame
// of the stream's sample rate begins where the counted frames end (clips joined back
// to back): Read then plays on, so the seek walks the frame headers to find
// where the stream really ends. Otherwise the frame-header walk finds where the
// stream ends, and a seek to or past that lands there and returns the samples
// that exist; an estimated TotalSamples is not used. A run of frames of another
// sample rate ends the stream where it ends Read, which returns an error there
// unless the run follows the counted frames of a frame count, where it ends
// cleanly (see Decoder.Read); the seek does not return the error: it lands at
// the change, and the next read is io.EOF, while a seek to a position before
// the change reads on to where Read ends there. A frame with another channel
// count does not end it, and Read converts it to Info.Channels.
//
// Sample 0 is the first sample Read emits. Frames at the start of a stream
// that decode to no samples (a stream cut where its first frames rely on the
// bit reservoir) are decoded as lead-in, so both timelines agree. A frame in
// the middle of a stream that decodes to no samples is dropped by Read but
// counted by the walk, so a seek past it lands that many frames after Read's
// position, and junk in the middle of a stream ends the walk like a trailer. So
// does a run of frames of another sample rate none of which decodes to samples
// (a lone frame that relies on the bit reservoir, for one): Read drops it and
// goes on past, while a seek past it lands at it.
//
// It returns ErrSeekUnsupported when the source is not an io.Seeker, or when the
// stream cannot be positioned by the frame-header walk (a free-format stream,
// whose frames carry no size in their headers). A negative index returns
// ErrInvalidSeek. Both are argument/capability errors that leave the decoder
// usable. A trailing non-frame header met after at least one real frame (an
// ID3v1 tag or junk past the last audio frame) is treated like the stream end,
// landing there rather than failing. Any other mid-seek failure (a Seek or read
// error, or a landing frame that decodes to no samples) latches sticky, so a
// later Read returns it rather than resuming from an indeterminate position; a
// subsequent successful seek clears it. When the source fails while the walk
// reads a frame header, also right after the last frame, SeekToSample returns
// that error and latches it: the walk cannot tell where the stream ends.
//
// Landing is exact rather than merely frame-accurate: SeekToSample recovers the
// target frame's exact index by an inexpensive frame-header walk from the first
// audio frame (a byte-based Xing/VBRI TOC is only approximate for a real VBR
// stream and cannot place a sample exactly), primes the bit reservoir and MDCT
// overlap by decoding seekPrimeFrames lead-in frames, then drops the leading
// samples inside the landing frame to hit sampleIndex precisely. The first
// seek to or past a frame count decides whether a frame follows the counted
// frames, which costs a header walk to the count end (one Seek and a 4-byte
// read per frame) unless a Read already decided it; the walked offsets and the
// answer are kept until Reset, except that a walk stopped by junk decides
// nothing, so a later Read decides as it would have without the seek.
func (d *Decoder) SeekToSample(sampleIndex int64) (int64, error) {
	if d.seeker == nil {
		return 0, ErrSeekUnsupported
	}
	if sampleIndex < 0 {
		return 0, ErrInvalidSeek
	}

	// Capture the source position so the non-poisoning ErrSeekUnsupported return
	// below can restore it: seekRunsOn and frameOffsets seek the raw source
	// directly, and leaving it moved would desync the bufio reader for the reads
	// that follow a failed seek. The normal (reached) path rebinds via reseek, so
	// it needs no restore. d.seeker is non-nil here, guaranteed by the check above.
	srcPos, posErr := d.seeker.Seek(0, io.SeekCurrent)

	// Clamp a seek at or past an exact playable length (a frame count) to the
	// stream end, unless a frame of the stream follows the counted frames, which
	// Read plays: then the walk below finds the end. An estimated length is never
	// the end: the walk below finds it.
	if total := d.info.TotalSamples; d.totalExact && total != 0 && total <= math.MaxInt64 &&
		sampleIndex >= int64(total) { //nolint:gosec // G115: guarded total <= math.MaxInt64.
		runsOn, err := d.seekRunsOn()
		if err != nil {
			return d.seekFailed(err)
		}
		if !runsOn {
			// The stream ends at its count, or earlier when it holds fewer
			// frames than the count says.
			return d.seekToEnd(int64(min(total, d.physEnd))) //nolint:gosec // G115: same guard.
		}
	}

	// Work in the raw (pre-gapless-trim) timeline: playable sample s maps to raw
	// sample s+playStart(), and every Layer III frame holds exactly spf samples
	// per channel, so the landing frame index and the intra-frame drop follow
	// directly. rawTarget >= playStart() (sampleIndex >= 0), so the head trim
	// and the leading no-sample frames are already passed at the landing sample.
	spf := int64(samplesPerFrame(d.info.SampleRate))
	rawTarget := sampleIndex + int64(d.playStart()) //nolint:gosec // G115: playStart is the small LAME delay plus the 529-sample decoder delay, or a few leading frames.
	if rawTarget < sampleIndex {
		// int64 overflow: sampleIndex plus the (small) playStart wrapped past
		// math.MaxInt64. Saturate rather than let a negative rawTarget drive a
		// negative slice index during priming: targetFrame is then
		// huge-positive, the frame walk runs to EOF, and the !reached branch
		// lands at the true end.
		rawTarget = math.MaxInt64
	}
	targetFrame := rawTarget / spf
	intra := rawTarget % spf
	primeFrame := max(targetFrame-seekPrimeFrames, 0)

	primeOff, avail, reached, _, err := d.frameOffsets(primeFrame, targetFrame)
	if err != nil {
		if errors.Is(err, ErrSeekUnsupported) {
			// A free-format stream cannot be header-walked. Leave the decoder
			// usable rather than latching: restore the source and return the
			// capability error, exactly like the non-seekable pre-flight check.
			if posErr != nil {
				// The prior position could not be captured, so it cannot be
				// restored; latch rather than resume from an indeterminate offset.
				return d.seekFailed(posErr)
			}
			if _, rerr := d.seeker.Seek(srcPos, io.SeekStart); rerr != nil {
				// The walk moved the source and it could not be put back, so
				// Read would continue from the wrong bytes: latch instead.
				return d.seekFailed(rerr)
			}
			return 0, err
		}
		return d.seekFailed(err)
	}
	if !reached {
		// The stream ends before the target frame: a seek past the true end of a
		// stream. Land at the end, reporting the playable samples that do exist.
		end := max(avail*spf-int64(d.playStart()), 0) //nolint:gosec // G115: the small LAME delay plus the 529-sample decoder delay, or a few leading frames.
		return d.seekToEnd(end)
	}
	if err := d.reseek(primeOff); err != nil {
		return d.seekFailed(err)
	}
	landed, err := d.primeAndLand(primeFrame, targetFrame, intra, spf)
	if err != nil {
		return d.seekFailed(err)
	}
	return landed, nil
}

// frameOffsets walks frame headers from audioStart and returns the absolute
// byte offset of frame prime (0-based over the frames from the anchor frame,
// frame 0 at audioStart; leading frames that decode to no samples count, as
// they do in the raw timeline), reporting whether the stream actually reaches
// frame target. It
// reads only each frame's four header bytes and derives the frame length from
// the MPEG header fields, seeking over the body, so it is far cheaper than
// decoding. When the stream ends before frame target, reached is false and
// avail is the number of frames present; definite tells whether the walk knows
// the stream ends there: the source ran out (a missing frame, or one cut short),
// a frame of another sample rate begins there (Read ends the stream there too,
// see decodeNextFrame, unless no frame of that run decodes to samples), or the
// tags recognized at the end of the stream begin there (trailerStart).
// Otherwise the walk stopped at a header that does not size (junk, or a
// trailer it was not told of) and cannot tell how far the stream goes. A frame counts as present only when its header sizes and its last
// byte is in the source, the target frame included (frame 0 excepted, which the construction decode confirmed). Only
// the target frame and the frame before the end are probed for that last byte:
// any other frame has a later header read after it. The walk is exact for CBR
// and VBR alike, which is what lets the landing be sample-accurate. A frame with
// another channel count than the first audio frame has the same length of
// samples, so the walk goes on through it.
//
// Offsets established along the way are cached in frameOff, so a later seek
// resumes from the highest frame already walked instead of re-walking from
// audioStart: a repeat or backward seek costs a header probe and a probe of
// the landing frame's last byte, and a forward seek pays only the frames past
// the cached range. The returns are byte-identical either way, because a
// cached entry is the very pos the uncached walk would have computed at that
// index and the cache never extends past the frame the walk stopped on.
func (d *Decoder) frameOffsets(prime, target int64) (primeOff, avail int64, reached, definite bool, err error) {
	// The caller guarantees d.seeker != nil (SeekToSample's pre-flight check).
	//
	// Seed the cache with frame 0's offset. audioStart is final by the time
	// SeekToSample can run: Reset's first decode returns only after a frame
	// yielded samples, and the anchor moves only before that.
	if len(d.frameOff) == 0 {
		d.frameOff = append(d.frameOff, d.audioStart)
	}
	// Resume from the highest cached frame at or below target. Every cached
	// offset was computed by this same walk over this same source, so skipping
	// the seek and header read for frames below the resume point changes no
	// return value; the walk re-probes the resume frame itself and everything
	// after it exactly as a cold walk would. prime < start means frames 0..prime
	// were all sized on an earlier walk, so the cold walk would have reached
	// iteration prime and set primeOff to this same cached offset.
	start := min(int64(len(d.frameOff))-1, target)
	if prime < start {
		primeOff = d.frameOff[prime]
	}
	pos := d.frameOff[start]
	var hdr [4]byte
	for i := start; i <= target; i++ {
		if i == prime {
			primeOff = pos
		}
		if _, serr := d.seeker.Seek(pos, io.SeekStart); serr != nil {
			return 0, i, false, false, serr
		}
		if _, rerr := io.ReadFull(d.src, hdr[:]); rerr != nil {
			avail, aerr := d.framesAtEnd(rerr, i, pos, hdr[:1])
			if aerr != nil {
				return 0, i, false, false, aerr
			}
			return primeOff, avail, false, true, nil
		}
		length, lok := frameLength(hdr[:])
		// A frame of another sample rate ends the stream, where Read ends it, and
		// so does it when it is the target frame. No leading frame can differ: the
		// anchor moves to the first frame of the run that has the rate of the first
		// audio frame (see startsRun).
		if lok && headerSampleRate(hdr[:]) != d.info.SampleRate {
			return primeOff, i, false, true, nil
		}
		// Frame target is present only when its header sizes, so a trailer at the
		// target (an ID3v1 "TAG" right where the frame count ends) lands at the
		// end below instead of being decoded as the landing frame. Frame 0 is the
		// exception: audioStart is the source offset of a frame the construction
		// decode confirmed, and a free-format first frame cannot be sized but can
		// still be landed on.
		if i == target && (lok || i == 0) {
			if lok && i > 0 {
				in, perr := d.hasByteAt(pos+int64(length)-1, hdr[:1])
				if perr != nil {
					return 0, i, false, false, perr
				}
				if !in {
					return primeOff, i, false, true, nil // frame target cut short: the stream ends at it
				}
			}
			return primeOff, target, true, false, nil // frame target present
		}
		if !lok {
			if i == 0 {
				// The very first audio frame cannot be sized from its header (a
				// free-format stream, whose bitrate index frameLength cannot size).
				// This stream is not seekable by header walk: report a
				// non-poisoning capability error rather than latching d.err.
				return 0, 0, false, false, ErrSeekUnsupported
			}
			// i > 0: at least one real frame was already walked, so this is a
			// non-frame header past the last audio frame (an ID3v1 "TAG" trailer or
			// trailing junk), also when it sits at the target frame itself. Treat it
			// like EOF and land at the stream end, mirroring the streaming path's
			// tolerance of trailing junk as a clean end. It is a definite end only
			// where the trailing tags found at construction begin: junk inside the
			// stream looks the same, and Read resyncs through it.
			return primeOff, i, false, pos == d.trailerStart, nil
		}
		pos += int64(length)
		// Frame i is sized, so pos is now frame i+1's confirmed start. Extend the
		// cache only on new ground: a re-walk over already-cached frames returns at
		// the i == target check above, before reaching here, and this guard keeps
		// frameOff dense and append-only. Nothing is appended past the frame a
		// failing walk stopped on, since every exit above skips it, so the
		// terminating frame is always re-probed live rather than served from cache.
		if int64(len(d.frameOff)) == i+1 {
			d.frameOff = append(d.frameOff, pos)
		}
	}
	return primeOff, target, true, false, nil
}

// framesAtEnd turns a failed header read for frame i at pos into the number of
// frames present when the stream ends before frame i (rerr is io.EOF or
// io.ErrUnexpectedEOF), or into rerr itself for any other failure. With
// nothing at all at pos, frame i-1 may itself be cut short, so its last byte
// is checked; a partial header read proves it complete. b is scratch for that
// probe.
func (d *Decoder) framesAtEnd(rerr error, i, pos int64, b []byte) (int64, error) {
	if !errors.Is(rerr, io.EOF) && !errors.Is(rerr, io.ErrUnexpectedEOF) {
		return i, rerr
	}
	if i > 0 && errors.Is(rerr, io.EOF) {
		in, perr := d.hasByteAt(pos-1, b)
		if perr != nil {
			return i, perr
		}
		if !in {
			return i - 1, nil
		}
	}
	return i, nil
}

// hasByteAt reports whether the source holds a byte at off, reading it into
// b[:1].
func (d *Decoder) hasByteAt(off int64, b []byte) (bool, error) {
	if _, err := d.seeker.Seek(off, io.SeekStart); err != nil {
		return false, err
	}
	if _, err := io.ReadFull(d.src, b[:1]); err != nil {
		if errors.Is(err, io.EOF) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// reseek repositions the source at absolute offset pos and rebinds the decode
// path there: it resets the wrapped mp3.Decoder (dropping stale reservoir and
// overlap), drops the bufio buffer and the frame buffer, rebinds bufPos to pos,
// and clears the end/error state so decoding resumes cleanly from pos.
func (d *Decoder) reseek(pos int64) error {
	// The caller guarantees d.seeker != nil (SeekToSample's pre-flight check).
	if _, err := d.seeker.Seek(pos, io.SeekStart); err != nil {
		return err
	}
	d.dec.Reset()
	d.br.Reset(d.src)
	d.frameBuf = d.frameBuf[:0]
	d.bufPos = pos
	d.pending = nil
	d.readErr = nil
	d.done = false
	d.err = nil
	return nil
}

// decodeRawFrame decodes exactly one frame from the buffered bytes, advancing
// past it, and returns its per-channel sample count n and frame info without any
// gapless trim or output packing. SeekToSample uses it to prime decoder state
// and to fetch the landing frame. Every frame it decodes is one the header walk
// located at the start of the buffer, so the decoder is handed exactly that
// frame when its header sizes it and it lies complete (see soleFrame). A frame
// whose header cannot size it (a free-format frame 0) is handed the wide
// resync window instead, so the decoder sees the headers that follow it.
//
// It decodes before looking at a latched read error, so a frame already
// buffered decodes even when the source failed after it. When no frame decodes,
// nothing is consumed and it reports why: the source's error, a frame cut short
// at the end (mp3.ErrCorruptStream), io.EOF at a clean end, or
// mp3.ErrCorruptStream when the bytes the walk located are not a frame.
func (d *Decoder) decodeRawFrame() (int, mp3.FrameInfo, error) {
	d.fill()
	// The only frame the walk hands over that its header cannot size is a
	// free-format frame 0. The decoder sizes one only with the headers that
	// follow it in view (minimp3 needs a third header, tools/oracle/minimp3.h:
	// 1681-1687), and a frame of more than about half of maxFrameBytes leaves
	// fewer than that in the small window, so widen it.
	if _, ok := frameLength(d.frameBuf); !ok {
		d.fillTo(resyncWindowBytes)
	}
	srcErr := d.readErr != nil && !errors.Is(d.readErr, io.EOF)
	if len(d.frameBuf) == 0 {
		if srcErr {
			// A real source failure must not be reported as a clean end:
			// SeekToSample latches whatever this returns, and io.EOF would be
			// mistaken for a benign stream end.
			return 0, mp3.FrameInfo{}, d.readErr
		}
		return 0, mp3.FrameInfo{}, io.EOF
	}
	n, fi, err := d.dec.DecodeFrame(soleFrame(d.frameBuf), d.sampleBuf)
	if err != nil {
		return 0, fi, err
	}
	if fi.FrameBytes == 0 || (n == 0 && fi.Layer == 0) {
		switch {
		case srcErr:
			return 0, fi, d.readErr
		case d.readErr != nil && truncatedFrame(d.frameBuf):
			return 0, fi, wrapTruncation()
		case d.readErr != nil:
			return 0, fi, io.EOF
		default:
			return 0, fi, fmt.Errorf("%w: seek could not decode the frame the header walk located", mp3.ErrCorruptStream)
		}
	}
	d.consume(fi.FrameBytes)
	return n, fi, nil
}

// primeAndLand decodes and discards the frames from primeFrame (where reseek
// positioned the decoder) up to targetFrame to converge the bit reservoir and
// MDCT/synthesis state, then decodes the landing frame and points pending at
// its samples from intra onward, intersected with the gapless tail bound. It
// sets producedSamples to the landing frame's raw end so ordinary decoding
// continues in the correct timeline and the tail trim still fires, unless a
// frame follows the counted frames, which a landing frame that reaches past
// the window settles first (see settleCount). It returns
// the playable sample landed on (== the seek's sampleIndex). Each decode gets
// exactly the frame the walk located (see decodeRawFrame).
func (d *Decoder) primeAndLand(primeFrame, targetFrame, intra, spf int64) (int64, error) {
	// Decode and discard the frames from primeFrame up to targetFrame, counting
	// frames rather than samples. reseek landed on an exact frame boundary, so
	// each decodeRawFrame consumes exactly one frame; the first lead-in frames
	// decode with an empty bit reservoir and yield no samples (n == 0), and
	// counting samples would skip over them and over-consume past the target.
	for i := primeFrame; i < targetFrame; i++ {
		if _, _, err := d.decodeRawFrame(); err != nil {
			return 0, err
		}
	}

	// The landing frame. With seekPrimeFrames of lead-in the bit reservoir and
	// MDCT overlap have converged, so it decodes to a full frame of samples.
	n, fi, err := d.decodeRawFrame()
	if err != nil {
		return 0, err
	}
	if n == 0 {
		return 0, fmt.Errorf("%w: seek landing frame at %d produced no samples", mp3.ErrCorruptStream, targetFrame)
	}

	frameStart := targetFrame * spf
	frameEnd := frameStart + int64(n)
	d.producedSamples = uint64(frameEnd) //nolint:gosec // G115: frameEnd is a non-negative sample position.
	if d.producedSamples > d.gaplessEnd {
		d.settleCount() // the landing frame reaches past the window: decide before trimming it
	}

	// Emit [rawTarget, min(frameEnd, gaplessEnd)). rawTarget lies inside the
	// frame and below gaplessEnd (sampleIndex < the trimmed total), so the first
	// emitted sample is exactly the requested playable sample.
	rawTarget := frameStart + intra
	hi := frameEnd
	if d.gaplessEnd != math.MaxUint64 {
		if ge := int64(d.gaplessEnd); ge < hi { //nolint:gosec // G115: a set gaplessEnd is a real total <= math.MaxInt64.
			hi = ge
		}
	}
	if rawTarget < hi {
		d.convertChannels(n, fi.Channels)
		skip := int(rawTarget-frameStart) * d.info.Channels
		count := int(hi-rawTarget) * d.info.Channels
		d.packOutput(d.sampleBuf[skip : skip+count])
	} else {
		d.pending = nil
	}

	return rawTarget - int64(d.playStart()), nil //nolint:gosec // G115: playStart is the small LAME delay plus the 529-sample decoder delay, or a few leading frames.
}

// seekRunsOn reports whether a frame of the stream's sample rate follows the
// frames its frame count counts, settling it by a header walk to where they end
// unless a decode already settled it (see settleCount). When that walk finds
// the stream ends before the counted frames do, it records where (physEnd), and
// this seek lands there. Only a walk that reaches the end of the counted frames
// settles whether a frame follows them: a walk that stops earlier, at the end
// of the source, at a frame of another sample rate or at a header it cannot
// size, leaves that decision to Read, so a later Read decides as it would have
// without the seek (Read can play on past a run of another sample rate none of
// whose frames decodes to samples).
func (d *Decoder) seekRunsOn() (bool, error) {
	if d.countSettled {
		return d.runsOn, nil
	}
	if d.countEnd == math.MaxUint64 || d.firstBitrate == 0 {
		return false, nil // no count, or free format: no header sizes a frame
	}
	spf := int64(samplesPerFrame(d.info.SampleRate))
	cf := int64(d.countEnd) / spf //nolint:gosec // G115: a frame count times spf.
	off, avail, reached, definite, err := d.frameOffsets(cf, cf)
	if err != nil {
		return false, err
	}
	if !reached && definite && avail < cf {
		// The stream ends before the counted frames do: Read ends there too.
		d.physEnd = uint64(max(avail*spf-int64(d.playStart()), 0)) //nolint:gosec // G115: the small LAME delay plus the 529-sample decoder delay, or a few leading frames.
	}
	if !reached {
		return false, nil
	}
	var hdr [4]byte
	if _, err := d.seeker.Seek(off, io.SeekStart); err != nil {
		return false, err
	}
	if _, err := io.ReadFull(d.src, hdr[:]); err != nil {
		return false, err
	}
	_, runsOn := streamFrame(hdr[:], d.info.SampleRate)
	d.settle(runsOn)
	return runsOn, nil
}

// seekToEnd positions the decoder at end-of-stream so the next read is io.EOF,
// and returns total (the sample count to report as landed). It clears any
// latched error, since reaching a valid end is a successful seek.
func (d *Decoder) seekToEnd(total int64) (int64, error) {
	d.done = true
	d.pending = nil
	d.err = nil
	return total, nil
}

// seekFailed latches err and returns it, so a Read or WriteTo after a seek that
// failed part-way surfaces the error rather than resuming from an indeterminate
// position. The state is recoverable: a later successful reseek clears d.err.
func (d *Decoder) seekFailed(err error) (int64, error) {
	d.err = err
	d.pending = nil
	return 0, err
}

// MPEG audio Layer III bitrate tables, in bits per second, indexed by the
// header's 4-bit bitrate field. Index 0 (free format) and 15 (reserved) are 0
// and reported undecodable by frameLength. (ISO/IEC 11172-3 for MPEG1,
// 13818-3 for MPEG2/2.5.)
var (
	bitrateV1L3 = [16]int{0, 32000, 40000, 48000, 56000, 64000, 80000, 96000, 112000, 128000, 160000, 192000, 224000, 256000, 320000, 0}
	bitrateV2L3 = [16]int{0, 8000, 16000, 24000, 32000, 40000, 48000, 56000, 64000, 80000, 96000, 112000, 128000, 144000, 160000, 0}
	// sampleRates is indexed by [version][sample-rate field]; version 1 is
	// reserved (all zero). Versions: 0=MPEG2.5, 2=MPEG2, 3=MPEG1.
	sampleRates = [4][4]int{
		{11025, 12000, 8000, 0},
		{0, 0, 0, 0},
		{22050, 24000, 16000, 0},
		{44100, 48000, 32000, 0},
	}
)

// headerSampleRate returns the sample rate in the four-byte frame header h, 0
// for a reserved field. It does not check the sync word: callers have sized the
// header with frameLength first.
func headerSampleRate(h []byte) int {
	return sampleRates[(h[1]>>3)&0x03][(h[2]>>2)&0x03]
}

// streamFrame sizes the frame whose header begins h, like frameLength, and
// reports ok only when it has the given sample rate. Its channel count does not
// matter: Read converts a frame of the other channel count to Info.Channels, so
// such a frame continues the stream.
func streamFrame(h []byte, sampleRate int) (int, bool) {
	length, ok := frameLength(h)
	if !ok {
		return 0, false
	}
	return length, headerSampleRate(h) == sampleRate
}

// frameLength derives the total byte length of the MPEG-1/2/2.5 Layer III frame
// whose four-byte header begins h, from the version, bitrate, sample-rate, and
// padding fields. It reports ok=false for a bad sync word, a non-Layer-III or
// reserved-version frame, or the free-format/reserved bitrate or sample-rate
// index, none of which can be sized from the header alone. Only the four header
// bytes are read; the frame body is not needed, which is what makes the seek
// frame walk far cheaper than decoding.
func frameLength(h []byte) (int, bool) {
	if len(h) < 4 || h[0] != 0xFF || h[1]&0xE0 != 0xE0 {
		return 0, false
	}
	version := (h[1] >> 3) & 0x03 // 0=MPEG2.5, 1=reserved, 2=MPEG2, 3=MPEG1
	layer := (h[1] >> 1) & 0x03   // 1=Layer III
	if layer != 0x01 || version == 0x01 {
		return 0, false
	}
	bitrateIdx := (h[2] >> 4) & 0x0F
	sampleIdx := (h[2] >> 2) & 0x03
	padding := int((h[2] >> 1) & 0x01)

	mpeg1 := version == 0x03
	var bitrate int
	if mpeg1 {
		bitrate = bitrateV1L3[bitrateIdx]
	} else {
		bitrate = bitrateV2L3[bitrateIdx]
	}
	sampleRate := sampleRates[version][sampleIdx]
	if bitrate == 0 || sampleRate == 0 {
		return 0, false
	}

	// Layer III frame length in bytes: (samples-per-frame / 8) * bitrate /
	// sampleRate + padding, i.e. 144*bitrate/sampleRate for MPEG1 (1152 samples)
	// and 72*bitrate/sampleRate for MPEG2/2.5 (576), with bitrate in bits/sec.
	var length int
	if mpeg1 {
		length = 144*bitrate/sampleRate + padding
	} else {
		length = 72*bitrate/sampleRate + padding
	}
	if length <= 4 {
		return 0, false
	}
	return length, true
}
