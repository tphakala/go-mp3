package enc

import (
	"errors"
	"fmt"
	"math"
)

// ErrInvalidAudio is returned by EncodeFrame when samples contains a NaN or
// an Inf anywhere. Returning it appends nothing to dst and poisons the
// Encoder: every subsequent call, including a nil drain call, also returns
// ErrInvalidAudio until Reset. See EncodeFrame's doc comment for the full
// validation contract.
var ErrInvalidAudio = errors.New("go-mp3/enc: invalid audio sample")

// srIndexForRate maps a legal MPEG-1 sample rate to its header srIndex
// (0=44100, 1=48000, 2=32000), the same row order as sfbWidthsLong and
// sampleRateHzTable.
var srIndexForRate = map[int]int{44100: 0, 48000: 1, 32000: 2}

// bitrateIndexForKbps maps every legal MPEG-1 Layer III CBR bitrate to its
// header bitrate_index, ISO/IEC 11172-3 Table B.1.
var bitrateIndexForKbps = map[int]int{
	32: 1, 40: 2, 48: 3, 56: 4, 64: 5, 80: 6, 96: 7,
	112: 8, 128: 9, 160: 10, 192: 11, 224: 12, 256: 13, 320: 14,
}

// ValidBitrateKbps reports whether kbps is one of the 14 legal MPEG-1 Layer
// III CBR bitrates, ISO/IEC 11172-3 Table B.1. The single source of truth
// for bitrate legality: bitrateIndexForKbps's key set.
func ValidBitrateKbps(kbps int) bool {
	_, ok := bitrateIndexForKbps[kbps]
	return ok
}

// XminScale converts the psymodel's energy domain (PsyOut.Xmin/En, the
// Hann-windowed FFT analysis over raw [-1,1] PCM) into the coding path's
// xr domain (PCMScale-scaled MDCT lines quantizeBandGo works
// in): xminXr[sfb] = PsyOut.Xmin[sfb] * XminScale. MEASURED then frozen by
// internal/dec's TestPsyXrCalibration (Step 3 of Task 5): the two domains
// differ by the fixed gain between the analysis FFT and the
// polyphase+MDCT chain, the PCMScale=0.5 amplitude factor, and the window
// energy ratios; predicting it analytically repeats the quantGainBase=214
// mistake, so the measurement wins and the derivation is documented at
// TestPsyXrCalibration. Exported (unlike quantGainBase, which has no
// direct calibration test) so that test can assert against this exact
// value rather than carrying its own hand-synced copy, following
// PCMScale's and ChainDelay's precedent for measured cross-package
// calibration constants in this file.
//
// Measured as the median-of-medians of sum(xr[i]^2 over an sfb)/PsyOut.En
// [sfb] across a 3-sample-rate x 2-program grid (broadband LCG noise and
// testsignal.MultiTone), restricted to bands with non-negligible per-line
// energy density (a tonal program leaves most bands pure window-sidelobe
// leakage, whose ratio is meaningless noise): see
// psyXrCalibrationDensityFloor's doc comment in encx_roundtrip_test.go.
// The winning case was 32kHz LCG noise, 9.514823425525474e-07; the six
// per-case medians clustered tightly (9.4466e-07 to 1.0171e-06, under 8%
// spread end to end), and TestPsyXrCalibration re-asserts every surviving
// individual per-band ratio stays within 4x of this frozen value.
const XminScale float64 = 0x1.fed2bcc6bd0f8p-21

// XminScaleShort is XminScale's short-block counterpart (design decision
// 14): xminXr[b] = PsyOut.XminS[b] * XminScaleShort for a short granule's
// coding band b. Decision 14 predicted XminScale itself would apply
// unchanged to XminS, since the psymodel's band-energy mapping and the
// coding-path spectrum transform look structurally identical for short
// bands; that prediction did NOT hold. TestPsyXrCalibrationShort
// (internal/enc/psymodel_test.go) measures the SAME ratio methodology
// TestPsyXrCalibration uses for XminScale (sum(xr[i]^2 over a coding
// band)/PsyOut.EnS[band], density-floored, median-of-medians across a
// 3-sample-rate x 2-program grid of STATIONARY content, entirely bypassing
// the Encoder and quantizeBandGo so the freeze is not tautological) and
// found a systematic, tightly-clustered factor of about 15.76x XminScale
// (the six per-case medians spanned only 1.31e-05 to 1.53e-05, a much
// TIGHTER spread than XminScale's own long-block calibration grid), not
// the "applies unchanged" the decision predicted. This surfaced as a real
// masking-contract regression before the freeze: thresholds were missed
// on a hard silence-to-full-amplitude onset once short blocks were live,
// because XminScale alone made XminS-derived thresholds far tighter than the
// short-band coding path could ever satisfy, independent of budget.
// Freezing this separate, measured constant is exactly decision 14's
// documented contingency for that outcome, not a silent absorption.
const XminScaleShort float64 = 0x1.f72d3b5af9b7dp-17

// Config is the validated internal encoder configuration.
type Config struct {
	SampleRate  int // 32000, 44100, 48000
	Channels    int // 1 or 2
	BitrateKbps int // 32..320, the 14 MPEG-1 Layer III values
}

// validate reports whether cfg names a legal MPEG-1 Layer III CBR
// configuration: one of the three MPEG-1 sample rates, 1 or 2 channels, one of
// the 14 CBR bitrates. Scope IN per doc.go: no Layer I/II, no MPEG-2/2.5, no
// free format.
func (c Config) validate() error {
	if _, ok := srIndexForRate[c.SampleRate]; !ok {
		return fmt.Errorf("go-mp3/enc: invalid sample rate %d, want 32000, 44100, or 48000", c.SampleRate)
	}
	if c.Channels != 1 && c.Channels != 2 {
		return fmt.Errorf("go-mp3/enc: invalid channel count %d, want 1 or 2", c.Channels)
	}
	if !ValidBitrateKbps(c.BitrateKbps) {
		return fmt.Errorf("go-mp3/enc: invalid bitrate %d kbps, want one of the 14 MPEG-1 Layer III CBR rates", c.BitrateKbps)
	}
	return nil
}

// pcmHist layout constants (design decision 11): prevTail (the history before
// the held frame, of which granule 0's psymodel window reaches back 753
// samples) + held (the frame codeFrame is about to code) + next (the one-frame
// lookahead). See the Encoder.pcmHist field doc comment for the full rationale.
const (
	pcmPrevTailLen = 768
	pcmHeldLen     = 1152
	pcmNextLen     = 1152
	pcmHistLen     = pcmPrevTailLen + pcmHeldLen + pcmNextLen // 3072

	// mdctCenter is the center of the samples a granule's MDCT codes, counted
	// from the granule's first sample. The subband sample of slot k comes from
	// the 512 samples up to 32k+31, whose center is 32k-225, and the MDCT spans
	// slots -18 to 17, whose center is -0.5: 32*(-0.5) - 225 = -241. The centers
	// of its three short windows are 192 samples apart around the same point.
	mdctCenter = -241
)

// pcmWindowStart returns pcmHist's offset for granule g's (0 or 1) 1024-sample
// psymodel analysis window, which is centered on mdctCenter like the MDCT whose
// thresholds it gives. Granule 0's reaches back into prevTail, and granule 1's
// ends inside held.
func pcmWindowStart(g int) int {
	return pcmPrevTailLen + g*576 + mdctCenter - 512
}

// Encoder is a stateful MPEG-1 Layer III encoder: it carries the PCM history
// of the analysis filterbank, the MDCT overlap history, and the CBR padding
// accumulator between EncodeFrame calls, so frames from the same stream
// must be encoded in order with the same Encoder. An Encoder is not safe
// for concurrent use.
type Encoder struct {
	// The psychoacoustic model: repL/repR analyze the two physical
	// channels, repM/repS their mid and side signals. Mono uses repL only.
	psy *PsyModel

	cfg          Config
	bitrateIndex int
	srIndex      int
	mode         int // 1 = joint stereo, 3 = single_channel; constant for the stream
	nch          int

	// sub holds the subband samples of the last two granules (granule-major,
	// channel-minor): sub[g] is written when granule g of the frame is analyzed,
	// and the MDCT overlap history it needs is the other one, which for granule 0
	// is granule 1 of the frame before.
	sub [2][2][576]float32

	// xr and xminXr hold every granule-channel's spectrum and calibrated
	// threshold for the WHOLE frame (granule-major, channel-minor, the same
	// shape as gr below), not just one scratch slot, because the allocator divides
	// the frame's bits between all of them.
	xr     [2][2][576]float64
	xminXr [2][2][39]float64 // long fills indices 0..21, the rest stay zero

	// psyOuts holds every representation's per-granule psy model output
	// (representation-major, granule-minor) so the M/S decision can
	// compare all four before the coding path commits to one. Its short-path
	// fields (XminS, EnS, PES) are current only where repShort(rep, g) holds
	// for the frame being coded; elsewhere they are not computed for the
	// frame and must not be read, so a new reader of them needs that guard
	// (see analyzePsy).
	psyOuts [4][2]PsyOut // [representation][granule] psymodel output
	msFrame bool         // this frame codes M/S (mode_extension 10) rather than L/R (00)

	// reorderScratch holds a short granule's spectrum in MDCT order:
	// reorderShort cannot work in place (coding order interleaves the
	// three windows' slices), so it reads from here and writes e.xr[g][ch].
	reorderScratch [576]float64

	// pcmHist is the one-frame PCM lookahead's sliding analysis history
	// (design decision 11), per channel: samples as ingest stores them, in
	// [-1,1], laid out prevTail(768) + held(1152) + next(1152) =
	// pcmHistLen. prevTail is the samples immediately preceding the held
	// frame; held is the frame codeFrame is about to code (two granules);
	// next is the frame just staged by the current EncodeFrame call,
	// consulted only as lookahead (attack detection for attacks, which reads
	// its first 47 samples). It is also the filterbank's memory:
	// AnalyzeSubbands reads the 480 samples before each granule from it.
	// slidePcmHist advances it by one frame (1152 samples) after every
	// codeFrame call.
	pcmHist [2][pcmHistLen]float32

	// held reports whether pcmHist's held region holds a real frame ready
	// to code: false only before the very first EncodeFrame call, which
	// stashes its samples directly into held and returns without coding
	// (decision 11: there is no lookahead yet).
	held bool

	// attackCarry is attackDetect's cross-call carry (design decision 9):
	// the energy of the last sub-block of the next frame's granule 0, which is the
	// following call's held granule 0 and has its verdict in attacks already.
	// It is attackNoPrior at the start of a stream.
	attackCarry [2]float64

	// attacks holds this codeFrame call's three attack verdicts per
	// channel, in stream order: index 0 = held granule 0, 1 = held granule
	// 1, 2 = next granule 0 (which is held granule 1's wantNext).
	attacks [2][3]attackRise

	// blockPrev is channel ch's most recently CODED granule's decided
	// block type: seeds blockTypeFor's prev argument for the next call's
	// held granule 0. Updated to bt[1][ch] at the end of every codeFrame
	// call.
	blockPrev [2]int

	// bt is this frame's decided block types, granule-major: bt[g][ch].
	// Decided once per codeFrame call (decision 10's state machine) before
	// the DSP chain runs, since MDCTGranule and layoutFor both need it.
	bt [2][2]int

	pad   paddingState
	gr    [2][2]granuleCoding
	alloc allocator // the division of the frame's bits (alloc.go)

	resv reservoir // bit reservoir accountant: tracks main-data occupancy across frames
	fifo frameFIFO // pending-frame ring: the physical realization of the reservoir

	// mainScratch is the reusable render buffer for both header+side-info
	// and main-data bytes (renderFrameInto copies its output into the FIFO
	// slot via push before mainScratch is reused for renderMainData, so the
	// two renders never alias). Sized to the LARGER of the Huffman field
	// ceiling and the frame's main-data area (renderMainData pads up to the
	// area when the reservoir forces a high minimum; see Reset), plus
	// mainScratchSlack headroom, preallocated once in Reset so codeFrame
	// never grows it.
	mainScratch []byte

	poisoned bool
	drained  bool

	frames        int64
	bytes         int64
	paddedFrames  int64
	sumGlobalGain int64
	countGranules int64
	scfsiSaved    int64

	frameHook func() // test-only, nil in every production path: runs when a frame's codings in gr are final
}

// New returns a new Encoder for cfg, or an error if cfg is not a legal
// MPEG-1 Layer III CBR configuration.
func New(cfg Config) (*Encoder, error) {
	e := &Encoder{}
	if err := e.Reset(cfg); err != nil {
		return nil, err
	}
	return e, nil
}

// mainScratchSlack is headroom added on top of mainScratch's worst-case
// content size (see Reset, which sizes the buffer for the LARGER of the
// coded Huffman ceiling and the frame's main-data area) to preallocate:
// bits.Writer.Flush's final partial-byte pad can cost up to a byte per
// granule-channel, well inside this margin.
const mainScratchSlack = 8

// Reset clears all stream state (filterbank history, MDCT overlap, padding
// accumulator, bit reservoir, pending FIFO, poison, drain, and Stats) and
// revalidates cfg, as at the start of a fresh stream. It is the only way to
// clear a poisoned Encoder.
func (e *Encoder) Reset(cfg Config) error {
	if err := cfg.validate(); err != nil {
		return err
	}

	psy := e.psy
	if psy == nil {
		psy = new(PsyModel)
	}
	*e = Encoder{cfg: cfg, psy: psy, attackCarry: [2]float64{attackNoPrior, attackNoPrior}}
	e.srIndex = srIndexForRate[cfg.SampleRate]
	e.bitrateIndex = bitrateIndexForKbps[cfg.BitrateKbps]
	e.nch = cfg.Channels
	if cfg.Channels == 2 {
		// Joint stereo for L/R frames too: decoders that check neighboring
		// headers skip frames where the mode changes. In Layer III mode 01
		// with mode_extension 00 is plain L/R (ISO/IEC 11172-3 2.4.2.3).
		e.mode = 1
	} else {
		e.mode = 3
	}
	e.psy.Reset(e.srIndex)
	// renderMainData reuses this buffer for two renders: the coded Huffman
	// bytes (bounded by the part_2_3_length ceiling) and the ancillary pad
	// up to renderMainData's spendMin, which reaches the frame's main-data area when
	// occupancy sits at the reservoir cap. Size for the LARGER so codeFrame
	// never grows it (a grown slice is never stored back, so growth would
	// allocate on every frame); mono high-rate (e.g. 320kbps/32kHz, area
	// 1419) exceeds the Huffman ceiling (1024), stereo the reverse.
	huffCapBytes := (2*e.nch*maxPart23Length + 7) / 8
	maxAreaBytes := mainAreaBytes(e.bitrateIndex, e.srIndex, 1, e.nch)
	e.mainScratch = make([]byte, 0, max(huffCapBytes, maxAreaBytes)+mainScratchSlack)
	return nil
}

// Drained reports whether the encoder has emitted its final (silence,
// history-flushing) frame in response to a nil EncodeFrame call.
func (e *Encoder) Drained() bool { return e.drained }

// EncodeFrame consumes exactly 1152 samples per channel of planar float32
// PCM in [-1, 1] and appends zero or more complete MP3 frames to dst: the
// bit reservoir (Task 3) holds a coded frame in the internal FIFO until its
// main-data area is fully threaded through by later frames' spend, so one
// call may append nothing, one frame, or several frames that only just
// became complete.
//
// Validation order: while the encoder is poisoned (a prior call saw a NaN
// or Inf), every call, including a nil drain call, returns dst unchanged
// with ErrInvalidAudio; only Reset clears that state. Otherwise, samples ==
// nil drains: it encodes one final frame of silence that flushes the
// filterbank and MDCT history (ChainDelay < 1152 guarantees that one frame
// suffices), then force-flushes every frame still held in the FIFO
// (zero-filling any unfilled area bytes), marks the encoder drained, and is
// counted in Stats; further nil calls after that append nothing and return
// a nil error.
//
// Drain is terminal: once drained, any subsequent non-nil call panics
// (a caller-bug class, matching the length-mismatch panics below), rather
// than silently encoding more audio whose tail (ChainDelay samples) would
// never get flushed and whose Drained()==true state would then be
// misleading. Reset is the only way to encode more audio after draining.
//
// For a non-nil call, samples must have exactly Channels entries, each of
// exactly 1152 samples; a violation panics (a caller-bug class, distinct
// from ErrInvalidAudio, matching bits.Writer's n-range panic precedent).
// A NaN or an Inf among the samples returns dst unchanged with ErrInvalidAudio and
// poisons the stream. Every finite sample is clamped to [-1, 1]
// at ingest, which also guarantees global_gain 255 keeps every quantized
// line within maxQuant, so loud input cannot drive the quantizer out of range.
// A channel whose 1152 samples all stay below 2^-29 (-175 dBFS) is encoded as
// silence for that call (see ingest).
func (e *Encoder) EncodeFrame(dst []byte, samples [][]float32) ([]byte, error) {
	if e.poisoned {
		return dst, ErrInvalidAudio
	}

	if samples == nil {
		if e.drained {
			return dst, nil
		}
		e.drained = true
		// Drain: zero next (silence lookahead), code the currently held
		// real frame if there is one, then code the silence flush frame
		// (design decision 11's held-frame drain contract: N input calls
		// plus drain still yield N+1 stream frames). If N==0 (held is
		// still false: EncodeFrame was never called with real samples),
		// pcmHist is already all zero and only the flush frame is needed.
		for ch := range e.nch {
			for i := pcmPrevTailLen + pcmHeldLen; i < pcmHistLen; i++ {
				e.pcmHist[ch][i] = 0
			}
		}
		if e.held {
			dst = e.codeFrame(dst)
			e.slidePcmHist()
		}
		dst = e.codeFrame(dst) // the silence flush frame
		before := len(dst)
		dst = e.fifo.flushAll(dst)
		e.bytes += int64(len(dst) - before)
		return dst, nil
	}

	if e.drained {
		panic("go-mp3/enc: EncodeFrame called after drain; Reset to reuse the encoder")
	}

	if len(samples) != e.nch {
		panic("go-mp3/enc: EncodeFrame: len(samples) != Config.Channels")
	}
	for ch := range samples {
		if len(samples[ch]) != 1152 {
			panic("go-mp3/enc: EncodeFrame: channel sample count != 1152")
		}
	}

	// Call 1 stashes its samples directly into the held slot and returns without
	// coding (design decision 11: there is no lookahead yet, since held granule 1's
	// wantNext needs a NEXT frame's granule 0). Every later call stashes them into
	// next, then codes the frame that has been sitting in held since the previous call,
	// now that next supplies its lookahead.
	slot := pcmPrevTailLen + pcmHeldLen
	if !e.held {
		slot = pcmPrevTailLen
	}
	for ch := range samples {
		if !ingest(e.pcmHist[ch][slot:], samples[ch]) {
			e.poisoned = true
			return dst, ErrInvalidAudio
		}
	}
	if !e.held {
		e.held = true
		return dst, nil
	}
	dst = e.codeFrame(dst)
	e.slidePcmHist()
	return dst, nil
}

// slidePcmHist advances pcmHist by one frame (1152 samples) after a
// codeFrame call: the end of the held frame becomes the new prevTail, and next
// becomes the new held. next keeps its samples: the following
// call's stash overwrites all of them, and the drain clears it before its two frames.
func (e *Encoder) slidePcmHist() {
	for ch := range e.nch {
		h := &e.pcmHist[ch]
		copy(h[:], h[pcmHeldLen:])
	}
}

// analyzeAttacks fills e.attacks with the attack verdicts of the three granules
// the block decision needs (held granule 0, held granule 1, next granule 0), in
// stream order. A granule is judged on the 576 samples centered on mdctCenter, so
// that each third of them is what one of the MDCT's short windows is responsible for;
// next granule 0 reads the first 47 samples of next.
//
// Held granule 0 was the call before's next granule 0, whose samples
// have not changed since, so its verdict and the energy it carries into granule 1 are
// kept from there. In the first call all but the last 47 of its samples lie before the
// stream, so it is not judged (its verdict stays none), and what it holds is no level
// to compare the next sub-block with: either would make an attack of sound the stream
// opens with.
func (e *Encoder) analyzeAttacks() {
	for ch := range e.nch {
		granule := func(g int) []float32 { return e.pcmHist[ch][pcmPrevTailLen+576*g+mdctCenter-288:][:576] }
		found := &e.attacks[ch]
		found[0] = found[2]
		var carry float64
		found[1], carry = attackDetect(granule(1), e.attackCarry[ch])
		found[2], e.attackCarry[ch] = attackDetect(granule(2), carry)
	}
}

// decideBlockTypes advances the per-channel window state machine (design
// decision 10) for the held frame's two granules, from the cached
// attack verdicts and each channel's blockPrev, and leaves blockPrev
// holding this frame's granule 1 for the next call.
func (e *Encoder) decideBlockTypes() {
	for ch := range e.nch {
		want := func(granule int) bool { return e.attacks[ch][granule].any() }
		bt0 := blockTypeFor(e.blockPrev[ch], want(0), want(1))
		bt1 := blockTypeFor(bt0, want(1), want(2))
		e.bt[0][ch] = bt0
		e.bt[1][ch] = bt1
		e.blockPrev[ch] = bt1
	}
}

// silentPeak is 1/64 of a 24-bit PCM step (-175 dBFS). A channel's call that
// nowhere reaches it is stored as silence, because the float32 analysis of much
// weaker input runs into subnormal numbers, which x86 handles in microcode at a
// cost of a hundred cycles or more per operation. The rule looks at all 1152
// samples: clearing single ones would cut the zero crossings of a quiet tone
// and give the rate loop distortion to code. tinySample clears samples of
// louder input, for the same reason, where they are far below anything the
// rest of the call leaves audible (the end of a decay).
const (
	silentPeak = 0x1p-29
	tinySample = 0x1p-66
)

// ingest stores one channel's samples of one EncodeFrame call in dst, limited
// to [-1, 1], the documented input domain: it bounds |xr| so loopSpectrum.minGain
// plus the quantizer's maxQuant clamp guarantee every |ix| <= 8206, which the two
// linbits-13 escape tables (23 and 31) can always represent (maxDirect 15 +
// 2^13 - 1 = 8206), regardless of how loud the finite input was. It returns false when
// a sample is NaN or Inf; what it stored is then not to be used.
func ingest(dst, src []float32) (finite bool) {
	dst = dst[:len(src)]
	// Magnitudes are compared as bits: without the sign bit, they order like
	// the numbers, and the sign of the sample costs no branch.
	one, silent, tiny := math.Float32bits(1), math.Float32bits(silentPeak), math.Float32bits(tinySample)
	var peak uint32
	for i, x := range src {
		sign := math.Float32bits(x) & (1 << 31)
		mag := math.Float32bits(x) ^ sign
		peak = max(peak, mag)
		if mag > one {
			mag = one
		}
		if mag < tiny {
			sign, mag = 0, 0
		}
		dst[i] = math.Float32frombits(sign | mag)
	}
	if peak < silent {
		clear(dst)
	}
	return peak < math.Float32bits(float32(math.Inf(1)))
}

// forceLRForTest, when true, pins codeFrame's DECIDE outcome to L/R
// (msFrame=false) for every frame regardless of the four-way PE comparison.
// Test-only hook: production code never sets it, and its zero value makes
// the DECIDE phase byte-identical to the unhooked encoder.
// TestEncodeGoldenForcedLR uses it to pin the L/R coding path.
// Unsynchronized: a test that sets it
// must not run in parallel and must restore it via t.Cleanup.
var forceLRForTest bool

// codeFrame runs the full per-frame pipeline over the HELD frame in
// pcmHist (design decision 11: the caller has already stashed this call's
// real input, if any, into next and will slide pcmHist afterward), in four
// phases plus the reservoir/FIFO handoff:
//
// INGEST is EncodeFrame's job, not this method's: by the time codeFrame
// runs, pcmHist already holds prevTail/held/next for the frame about to be
// coded.
//
// ANALYZE: analyzeAttacks brings this frame's attack
// verdicts up to date, decideBlockTypes turns those into bt[g][ch] (design decision
// 10), then for each granule and channel the DSP chain
// (AnalyzeSubbands -> MDCTGranule, then reorderShort into coding order for a
// short block) produces the spectrum, and the four-way psychoacoustic analysis
// runs over the pcmHist window centered like the MDCT (pcmWindowStart) to get
// this granule's masking thresholds and perceptual entropy (analyzePsy).
// e.xminXr is NOT written here: it is wired from the
// chosen representation in the CODE phase, strictly after DECIDE, so an L/R
// threshold can never shape an M/S frame.
//
// CODE: allocate (alloc.go) codes the granule-channels within the reservoir's spend
// range for this frame, each against its OWN bandLayout (a frame's
// granule-channels can carry different block types). Then scfsi is
// detected and applied per channel (its savings shrink the part23 sum: an
// automatic reservoir deposit).
//
// Reservoir handoff: this frame's main_data_begin is the reservoir's
// occupancy BEFORE this frame's own spend (mdb), since that many
// previously-buffered bytes are what this frame's decoder must be able to
// reach back into. The header+side info render into mainScratch and get
// pushed into the FIFO as a new pending slot; the main data renders into
// the same (now-reused) mainScratch, floored at the reservoir's own
// physical spend lower bound (lo: what the codings leave of the frame's bits is a
// reservoir deposit, not padding, until the reservoir is full), and threads through the FIFO's pending slots via
// place. commitFrame then advances occupancy by this frame's actual spend,
// and flushInto appends every slot that is now complete.
func (e *Encoder) codeFrame(dst []byte) []byte {
	padding := e.pad.next(e.cfg.BitrateKbps, e.cfg.SampleRate)
	nGC := 2 * e.nch
	area := mainAreaBytes(e.bitrateIndex, e.srIndex, padding, e.nch)
	capBytes := resCapBytes(e.bitrateIndex, e.srIndex, e.nch)

	// ANALYZE: attack detection and the window-switching decision come
	// first (design decisions 9/10), since the DSP chain below needs
	// bt[g][ch] to pick MDCTGranule's window and reorderShort.
	e.analyzeAttacks()
	e.decideBlockTypes()

	for g := range 2 {
		for ch := range e.nch {
			hist := (*[HistoryLen + 576]float32)(e.pcmHist[ch][pcmPrevTailLen+g*576-HistoryLen:])
			cur, prev := &e.sub[g][ch], &e.sub[g^1][ch]
			AnalyzeSubbands(hist, cur)
			if e.bt[g][ch] == blockShort {
				MDCTGranule(prev, cur, blockShort, &e.reorderScratch)
				reorderShort(&e.reorderScratch, &e.xr[g][ch], &sfbWidthsShort[e.srIndex])
			} else {
				MDCTGranule(prev, cur, e.bt[g][ch], &e.xr[g][ch])
			}
		}

		e.analyzePsy(g)
	}

	// DECIDE: choose L/R or M/S from the four PEs, each summed over both
	// granules, using PES instead of PE for a granule the decided tiling
	// codes as short (design decision 13). Mono is always L/R. The
	// block-switch veto (design decision 13): mismatched channel block
	// types make M/S structurally undefined, so msDecide's PE-driven
	// choice is overridden to L/R whenever the channels disagree.
	e.msFrame = false
	if e.nch == 2 && !forceLRForTest {
		peL := e.repPE(repL, 0) + e.repPE(repL, 1)
		peR := e.repPE(repR, 0) + e.repPE(repR, 1)
		peM := e.repPE(repM, 0) + e.repPE(repM, 1)
		peS := e.repPE(repS, 0) + e.repPE(repS, 1)
		e.msFrame = msDecide(peL, peR, peM, peS) && blockTypesAgree(&e.bt)
	}

	// CODE: strictly after DECIDE. For an M/S frame, butterfly each
	// granule's L/R spectra into M/S in place, so e.xr now holds exactly
	// what the allocator and the render read. Each coded channel
	// takes its threshold (Xmin/XminS) ONLY from its
	// chosen representation (chosenRep: repL/repR for L/R, repM/repS for
	// M/S), selected by that granule's OWN decided block type; the phase
	// indexes psyOuts exclusively through chosenRep so a cross-
	// representation wiring mistake is compile-visible, not silent.
	var energy [4]float64 // of the coded spectra, by the model, indexed g*nch+ch
	for g := range 2 {
		if e.msFrame {
			butterflyXr(&e.xr[g][0], &e.xr[g][1])
		}
		for ch := range e.nch {
			bt := e.bt[g][ch]
			e.gr[g][ch].blockType = bt
			lay := layoutFor(bt, e.srIndex)
			out := &e.psyOuts[e.chosenRep(ch)][g]
			// The short branch reads only outputs analyzePsy computed this
			// frame: for L/R the chosen representation's reference channel
			// is ch itself, and an M/S frame has the same block type on both
			// channels (blockTypesAgree), so bt is channel 0's type.
			xmin, en, scale := out.Xmin[:], out.En[:], XminScale
			if bt == blockShort {
				xmin, en, scale = out.XminS[:], out.EnS[:], XminScaleShort
			}
			for s := range lay.nBands {
				e.xminXr[g][ch][s] = float64(xmin[s] * scale)
			}
			energy[g*e.nch+ch] = float64(sum64(en) * scale)
		}
	}

	lo, hi := e.resv.spendBounds(area, capBytes)
	e.allocate(nGC, area, capBytes, lo, hi, energy)
	for i := range nGC {
		e.sumGlobalGain += int64(e.gr[i/e.nch][i%e.nch].globalGain)
		e.countGranules++
	}
	if e.frameHook != nil {
		e.frameHook()
	}

	for ch := range e.nch {
		mask := detectScfsi(&e.gr[0][ch], &e.gr[1][ch])
		e.scfsiSaved += int64(applyScfsi(&e.gr[1][ch], mask))
	}

	// Only mode_extension changes inside a stream (see Reset): 10 is M/S on,
	// intensity stereo off.
	modeExt := 0
	if e.msFrame {
		modeExt = 2
	}
	mdb := e.resv.occ
	hdr, _ := renderFrameInto(e.mainScratch[:0], e.bitrateIndex, e.srIndex, padding, e.mode, modeExt, &e.gr, e.nch, mdb)
	n := frameLength(e.bitrateIndex, e.srIndex, padding)
	e.fifo.push(hdr, n)

	mainData := renderMainData(e.mainScratch[:0], &e.gr, e.nch, lo)
	e.fifo.place(mainData)
	e.resv.commitFrame(area, len(mainData))

	before := len(dst)
	dst = e.fifo.flushInto(dst)

	e.frames++
	e.bytes += int64(len(dst) - before)
	if padding != 0 {
		e.paddedFrames++
	}
	return dst
}

// repPE returns representation rep's PE-domain cost estimate for granule g
// in the DECIDE phase's four-way comparison (design decision 13): PES when
// the granule's decided tiling codes that representation's reference
// channel as short (repShort), PE otherwise.
func (e *Encoder) repPE(rep, g int) float64 {
	if e.repShort(rep, g) {
		return e.psyOuts[rep][g].PES
	}
	return e.psyOuts[rep][g].PE
}

// repShort reports whether representation rep's reference channel is coded
// as a short block in granule g. repL, repM and repS reference physical
// channel 0 (repM and repS are only ever coded when both channels already
// agree, per blockTypesAgree's veto, so channel 0's type is as good a
// reference as channel 1's); repR references channel 1. analyzePsy computes
// rep's short-path outputs under this condition and repPE reads them under
// it; codeFrame's CODE phase reads them under an equivalent block-type test.
func (e *Encoder) repShort(rep, g int) bool {
	ch := 0
	if rep == repR {
		ch = 1
	}
	return e.bt[g][ch] == blockShort
}

// analyzePsy runs the psychoacoustic analysis of granule g over its window
// (pcmWindowStart) into psyOuts, of all four representations for stereo. The
// short analysis runs only where repShort(rep, g): its outputs are read under
// that same condition, and it keeps no state between calls, so leaving it out
// cannot change the stream. The block types are final before this runs.
func (e *Encoder) analyzePsy(g int) {
	window := func(ch int) *[1024]float32 {
		return (*[1024]float32)(e.pcmHist[ch][pcmWindowStart(g):])
	}
	l, r := window(0), (*[1024]float32)(nil)
	if e.nch == 2 {
		r = window(1)
	}
	var short [4]bool
	var out [4]*PsyOut
	for rep := range out {
		short[rep] = e.repShort(rep, g)
		out[rep] = &e.psyOuts[rep][g]
	}
	e.psy.analyze(l, r, short, e.nch == 2, out) // the entropies serve the M/S decision only
}

// chosenRep maps a coded channel index (0 or 1) to the psymodel
// representation codeFrame's CODE phase reads for it: repL/repR for an L/R
// frame, repM/repS for an M/S frame. The CODE phase indexes psyOuts
// exclusively through this helper so a cross-representation wiring mistake
// (shaping an M/S frame by an L/R threshold, say) is a compile-visible oddity
// rather than a silent bug.
func (e *Encoder) chosenRep(ch int) int {
	if e.msFrame {
		if ch == 0 {
			return repM
		}
		return repS
	}
	if ch == 0 {
		return repL
	}
	return repR
}

// Stats counts what the encoder emitted since New/Reset.
type Stats struct {
	Frames         int64
	Bytes          int64
	PaddedFrames   int64
	MeanGlobalGain float64 // mean over all coded granule-channels
	ScfsiBitsSaved int64   // total part2 bits saved by scfsi across every coded frame
}

// Stats returns the encoder's cumulative counters. MeanGlobalGain divides
// the integer sum accumulated in codeFrame only here, at read time, so the
// float division never touches the encode path (and so never perturbs the
// determinism goldens).
func (e *Encoder) Stats() Stats {
	mean := 0.0
	if e.countGranules > 0 {
		mean = float64(e.sumGlobalGain) / float64(e.countGranules)
	}
	return Stats{
		Frames:         e.frames,
		Bytes:          e.bytes,
		PaddedFrames:   e.paddedFrames,
		MeanGlobalGain: mean,
		ScfsiBitsSaved: e.scfsiSaved,
	}
}

// ChainDelay is the measured encoder+decoder algorithmic delay in samples
// per channel: decoding this encoder's output reproduces the input shifted
// by exactly this many samples. Measured once at 44.1kHz/320kbps/mono by
// cross-correlating a deterministic multi-tone input against the decoded
// output (internal/dec/encx_roundtrip_test.go, TestEncoderChainDelay: the
// lag that maximizes the raw, unnormalized input-vs-output dot product,
// over a lag window of [0, 2304)): 1057 samples, exactly the predicted
// 1057 = 576 (one granule of MDCT prev-history buffering: MDCTGranule
// needs the PRECEDING granule's subband samples before it emits the first
// granule's true output) + 481
// (the analysis+synthesis polyphase filterbank chain delay, frozen as
// fbChainDelay in internal/dec/encx_filterbank_test.go:90).
//
// Re-measured (and reconfirmed at this same 1057) after the held-frame
// one-frame PCM lookahead for attack detection and block switching landed
// (design decision 11): EncodeFrame now needs one extra input call before a
// frame's coding can even start (call 1 stashes into held and appends
// nothing; call n codes the frame stashed since call n-1, once call n's
// samples supply that frame's lookahead), so N input calls plus a drain
// still total N+1 emitted frames, and the drain call itself now codes TWO
// frames back to back (the held real frame, once next is zeroed to
// silence, then the silence flush frame) instead of one. Both of those are
// CALL-LATENCY and drain-shape facts about the EncodeFrame API contract,
// not sample-domain delay: frame k of the emitted STREAM still codes input
// samples [k*1152, (k+1)*1152) exactly as before the held-frame design,
// so the decoded-output-vs-input lag this constant measures is unchanged.
// A roadmap draft once proposed 1057 + 1152 = 2209 for this constant,
// reasoning from the one-frame call latency; that conflates call latency
// with stream alignment and was rejected (decision 12): migrating the
// constant would falsely claim the bitstream carries an extra leading
// silence frame, which would corrupt any downstream gapless-playback math
// built on it. ChainDelay < 1152 is asserted alongside the measurement: it
// is what makes the drain design correct regardless of how many frames the
// drain call itself codes, since even the wider two-frame drain flush
// covers more than the chain's total lag, so draining once is enough to
// push every real sample through the pipeline and out the decoder.
const ChainDelay = 1057

// SetFrameHookPin installs a test-only hook that codeFrame calls once per frame with the
// block types by granule and channel (internal/dec's encx_ tests). A nil hook removes it.
func (e *Encoder) SetFrameHookPin(hook func(blockTypes *[2][2]int)) {
	if hook == nil {
		e.frameHook = nil
		return
	}
	e.frameHook = func() { hook(&e.bt) }
}
