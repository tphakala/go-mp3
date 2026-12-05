package enc

import "math"

// This file implements the analysis side of psychoacoustic model 2 for
// long blocks (ISO/IEC 11172-3 informative annex; Brandenburg/Stoll;
// Painter/Spanias), on the deterministic substrate of detmath.go and
// fft.go: the only transcendentals on this path are plog and pexp2, all
// other arithmetic is +,-,*,/ and sqrt with FMA fusion blocked, and every
// nonlinear table (Bark geometry, ATH, spreading) is precomputed in
// psytables.go. Output is bit-identical across architectures; the frozen
// goldens in psymodel_test.go are the gate.
//
// The unpredictability measure uses the CARTESIAN reformulation (roadmap
// D1): the annex extrapolates magnitude and phase (rpred = 2 r1 - r2,
// fpred = 2 f1 - f2); cos/sin of fpred expand by double- and
// difference-angle identities into rational functions of the stored
// complex spectra, so no atan2/sin/cos runs at runtime.
// TestPsyCartesianMatchesPolar proves the identity against the polar form.

// psyNbInit initializes the pre-echo threshold history: large enough that
// min(nb, rpelev*nb1, rpelev2*nb2) never binds before two real frames of
// history exist.
const psyNbInit = 1e30

// Tone-masking-noise and noise-masking-tone constants, dB, and the
// two-frame pre-echo rule factors. TMN is FLAT 15.5 dB across all
// partitions: the ISO model 2 simplification, confirmed by the agy plan
// review; the Johnston-style 14.5 + bval form is rejected because it
// starves high frequencies (about 38.5 dB demanded at 24 Bark). NMT is
// 5.5 dB (Brandenburg/Stoll).
const (
	psyTmnDB   = 15.5
	psyNmtDB   = 5.5
	psyRpelev  = 2.0
	psyRpelev2 = 16.0
)

// psyLog2E is log2(e) = 1/ln2 as an exact hex literal: it converts the
// plog-based (natural log) perceptual-entropy accumulation into BITS,
// Johnston's PE convention, with a single FMA-blocked multiply and no new
// transcendental.
const psyLog2E = 0x1.71547652b82fep+00

// psyShortBC is the fixed power ratio the short path's required SNR
// converts to: with only a single 256-point spectrum per window and no
// cross-window unpredictability history, decision 8's model 2
// simplification (resolve-at-impl item 7: short tonality) is a FIXED,
// NMT-dominated required SNR rather than a per-partition tonality
// estimate, so bc = 10^(-psyNmtDB/10) is the same constant for every
// partition and every window; precomputing it once here means the short
// path's per-partition loop needs no pexp2 call at all. Computed via
// pexp2/psyLog2TenOver10 rather than math.Pow so it is exactly the value
// the FMA-blocked runtime kit would produce, not a libm approximation of
// it.
var psyShortBC = pexp2(-psyNmtDB * psyLog2TenOver10)

// PsyModel is one channel's psychoacoustic model 2 state. See the plan
// for field semantics. Not safe for concurrent use; all scratch is
// preallocated here so AnalyzeGranule is allocation-free.
type PsyModel struct {
	// The FFT buffers come first so their offsets (0, 8192, 16384, 18432)
	// stay multiples of 64 whatever the fields after them are; with the
	// padding at the end and Encoder.psy at offset 0 this puts every
	// model's buffers on a 64-byte boundary (TestPsyFFTBufferAlignment).
	// fftReS and fftImS are short-path scratch (see below).
	fftRe, fftIm   [1024]float64
	fftReS, fftImS [256]float64

	tab     *psyRateTable
	srIndex int

	// Long-path history: the previous two granules' spectra ([0] the most
	// recent), the most recent one's squared magnitudes, and both
	// granules' magnitudes, kept so the unpredictability measure does not
	// recompute them. prevMag[magLast] belongs to prevRe[0]/prevIm[0],
	// prevMag[magLast^1] to prevRe[1]/prevIm[1].
	prevRe, prevIm [2][513]float64
	prevSq         [513]float64
	prevMag        [2][513]float64
	magLast        int
	nbPrev         [2][psyMaxParts]float64

	r2, cw       [513]float64
	e, ct        [psyMaxParts]float64
	ecb, cbs, nb [psyMaxParts]float64

	// Short-path scratch (decision 8): reused across the granule's three
	// windows in sequence, never held across granules, since the short
	// path carries no cross-granule or cross-window history (unlike the
	// long path's history above).
	r2S     [129]float64
	eS, nbS [psyMaxPartsS]float64
	ecbS    [psyMaxPartsS]float64

	// Pads the size to a multiple of 64 so every element of Encoder.psy
	// starts on a 64-byte boundary, given 8-byte pointer and int fields (on
	// a 32-bit target the size differs and the layout is not kept);
	// TestPsyFFTBufferAlignment reports the size when a field change needs
	// a new value here.
	_ [40]byte
}

// Reset prepares the model for a fresh stream at srIndex (0 = 44100,
// 1 = 48000, 2 = 32000, the project's srIndex order).
func (p *PsyModel) Reset(srIndex int) {
	*p = PsyModel{tab: &psyRateTables[srIndex], srIndex: srIndex}
	for i := range p.nbPrev {
		for b := range p.nbPrev[i] {
			p.nbPrev[i][b] = psyNbInit
		}
	}
}

// analyzeSpectrum windows pcm (the most recent 1024 samples, oldest
// first), transforms, and fills r2 (squared magnitudes) and cw
// (unpredictability) for bins 0..512, rotating the spectral history.
func (p *PsyModel) analyzeSpectrum(pcm []float64) {
	_ = pcm[1023]
	// Store each windowed sample at its bit-reversed index, the order the
	// butterfly stages read, so no separate permutation pass runs. fftIm is
	// all zeros, which the permutation leaves unchanged.
	p.fftIm = [1024]float64{}
	for i := range 1024 {
		p.fftRe[fftBitrev1024[i]] = pcm[i] * hannWindow1024[i] // stored product: no fusion hazard
	}
	fftStages1024(&p.fftRe, &p.fftIm)

	mag1 := &p.prevMag[p.magLast]   // magnitudes of the previous granule
	mag2 := &p.prevMag[p.magLast^1] // two granules ago; overwritten with this granule's
	for i := range 513 {
		re, im := p.fftRe[i], p.fftIm[i]
		re1, im1 := p.prevRe[0][i], p.prevIm[0][i]
		re2, im2 := p.prevRe[1][i], p.prevIm[1][i]
		// Bin i reads only index i of the history, so the rotation (current
		// becomes [0], old [0] becomes [1]) happens in this loop.
		p.prevRe[1][i], p.prevIm[1][i] = re1, im1
		p.prevRe[0][i], p.prevIm[0][i] = re, im

		rSq := float64(re*re) + float64(im*im)
		r1Sq := p.prevSq[i]
		p.r2[i] = rSq
		p.prevSq[i] = rSq

		r := math.Sqrt(rSq)
		r1 := mag1[i]
		r2m := mag2[i]
		mag2[i] = r
		rp := float64(2*r1) - r2m

		if r1 == 0 || r2m == 0 || (r == 0 && rp == 0) {
			p.cw[i] = 1 // R3: no history basis, maximal unpredictability
		} else {
			// cos(2 f1) and sin(2 f1) over the EXACT r1Sq (R2), cos/sin f2
			// over the magnitude, combined by the angle-difference
			// identities: fpred = 2 f1 - f2.
			cos2f1 := (float64(re1*re1) - float64(im1*im1)) / r1Sq
			sin2f1 := float64(2*re1) * im1 / r1Sq
			cosf2 := re2 / r2m
			sinf2 := im2 / r2m
			cosfp := float64(cos2f1*cosf2) + float64(sin2f1*sinf2)
			sinfp := float64(sin2f1*cosf2) - float64(cos2f1*sinf2)

			dRe := re - float64(rp*cosfp)
			dIm := im - float64(rp*sinfp)
			num := math.Sqrt(float64(dRe*dRe) + float64(dIm*dIm))
			c := num / (r + math.Abs(rp))
			if c > 1 {
				c = 1 // rounding can push a hair past the analytic bound
			}
			p.cw[i] = c
		}
	}
	p.magLast ^= 1
}

// computeThresholds derives the per-partition masking threshold nb from
// the current spectrum (r2, cw): partition energies and energy-weighted
// unpredictability, spreading convolution in fixed index order (spread,
// build specific: psymodel_simd.go, psymodel_noasm.go), tonality
// tb = clamp(-0.299 - 0.43*ln(cb/ecb), 0, 1) via plog, required SNR
// tb*15.5 + (1-tb)*5.5 dB (flat TMN) converted through pexp2, spreading
// normalization, the two-frame pre-echo cap min(raw, 2*nb1, 16*nb2), and
// the threshold in quiet qthr as a floor (a noise allowance per critical
// band, psytables.go). Rotates the threshold history.
func (p *PsyModel) computeThresholds() {
	tab := p.tab
	n := tab.nParts

	for b := range n {
		p.e[b] = 0
		p.ct[b] = 0
	}
	for i := range 513 {
		b := tab.partOfLine[i]
		p.e[b] += p.r2[i]
		p.ct[b] += float64(p.cw[i] * p.r2[i])
	}

	p.spread()
	for b := range n {
		ecb, cbs := p.ecb[b], p.cbs[b]

		tb := 0.0
		if ecb > 0 {
			cbb := cbs / ecb
			switch {
			case cbb <= 0:
				tb = 1 // fully predictable in the limit: tonal
			default:
				if cbb > 1 {
					cbb = 1
				}
				tb = -0.299 - float64(0.43*plog(cbb))
				if tb < 0 {
					tb = 0
				}
				if tb > 1 {
					tb = 1
				}
			}
		}

		snr := float64(tb*psyTmnDB) + float64((1-tb)*psyNmtDB)
		bc := pexp2(-snr * psyLog2TenOver10)
		raw := float64(float64(ecb*tab.norm[b]) * bc)

		cap1 := float64(psyRpelev * p.nbPrev[0][b])
		cap2 := float64(psyRpelev2 * p.nbPrev[1][b])
		nb := min(raw, cap1, cap2)
		if nb < tab.qthr[b] {
			nb = tab.qthr[b]
		}
		p.nb[b] = nb
	}

	// Rotate threshold history with the UNFLOORED spread threshold? No:
	// the annex compares against the previous FINAL thresholds; keep nb.
	for b := range n {
		p.nbPrev[1][b] = p.nbPrev[0][b]
		p.nbPrev[0][b] = p.nb[b]
	}
}

// PsyOut is one granule-channel's psychoacoustic model output over the 22
// long scalefactor bands of the current sample rate. Xmin is the allowed
// noise energy per band (the outer loop's distortion target), En the
// model's signal energy per band, SMR their ratio (0 where En is 0), and
// PE the perceptual entropy in BITS (Johnston's convention: line counts
// times log2 of the energy-to-threshold ratio), so increment 7's
// block-switch decision can compare against the literature's absolute
// thresholds (about 1800 bits) directly.
type PsyOut struct {
	Xmin [22]float64
	En   [22]float64
	SMR  [22]float64
	PE   float64

	// XminS, EnS, and PES are the short-path counterparts, written only by
	// analyzeShort: AnalyzeGranule calls it, analyzeLong does not. Coding
	// order: band b = 3*sfb + w for short sfb 0..12 and window 0..2
	// (blocktypes.go's bandLayout convention), so XminS and EnS drop
	// straight into a short granule's bandLayout without reordering.
	XminS [39]float64
	EnS   [39]float64
	PES   float64
}

// mapToSfb distributes partition thresholds and energies over the 22 long
// scalefactor bands by per-MDCT-line density (nb[b]/mlines[b] per line),
// which conserves totals across the 576-line domain, and computes PE in
// bits (plog accumulation scaled once by the psyLog2E literal).
func (p *PsyModel) mapToSfb(out *PsyOut) {
	tab := p.tab
	sfb := &sfbWidthsLong[p.srIndex]
	line := 0
	for s := range 22 {
		var x, en float64
		for range sfb[s] {
			b := tab.partOfMdctLine[line]
			x += tab.invMlinesTimes(p.nb[b], b)
			en += tab.invMlinesTimes(p.e[b], b)
			line++
		}
		out.Xmin[s] = x
		out.En[s] = en
		if x > 0 && en > 0 {
			out.SMR[s] = en / x
		} else {
			out.SMR[s] = 0
		}
	}

	pe := 0.0
	for b := range tab.nParts {
		if ratio := p.e[b] / p.nb[b]; ratio > 1 {
			pe += float64(tab.lines[b] * plog(ratio))
		}
	}
	out.PE = float64(pe * psyLog2E) // nats -> bits: one blocked multiply
}

// invMlinesTimes returns v/mlines[b]: a helper so the division appears
// once (mlines is never zero: every partition receives at least one MDCT
// line by construction, validated by TestPsyMdctLineMap).
func (t *psyRateTable) invMlinesTimes(v float64, b uint8) float64 {
	return v / t.mlines[b]
}

// analyzeShortWindow windows the 256 samples of pcm centered at center
// (pcm[center-128:center+128)), transforms, and fills r2S with squared
// magnitudes over the non-negative-frequency bins 0..128. No spectral
// history is kept (unlike analyzeSpectrum's prevRe/prevIm rotation): the
// short path recomputes each window from scratch, decision 8.
func (p *PsyModel) analyzeShortWindow(pcm []float64, center int) {
	base := center - 128
	for i := range 256 {
		p.fftReS[i] = pcm[base+i] * hannWindow256[i] // stored product: no fusion hazard
		p.fftImS[i] = 0
	}
	fft256(&p.fftReS, &p.fftImS)
	for i := range 129 {
		re, im := p.fftReS[i], p.fftImS[i]
		p.r2S[i] = float64(re*re) + float64(im*im)
	}
}

// computeShortThresholds derives one window's per-partition energy eS and
// masking threshold nbS from the current r2S, over the short table of the
// model's own rate: partition energies, Schroeder spreading (spreadShort,
// build specific like spread), the fixed NMT-dominated required SNR
// (psyShortBC; decision 8, resolve-at-impl item 7: no unpredictability
// measure exists at 256-line resolution, so there is no per-partition
// tonality estimate to blend against TMN), and the threshold in quiet qthr
// as a floor (a noise allowance per critical band, psytables.go). There is
// no pre-echo cap here (contrast computeThresholds's
// rpelev/rpelev2): a short granule's own existence IS the pre-echo
// response, so there is no cross-window or cross-granule threshold history
// to cap against.
func (p *PsyModel) computeShortThresholds() {
	tab := &psyShortTables[p.srIndex]
	n := tab.nParts
	for b := range n {
		p.eS[b] = 0
	}
	for i := range 129 {
		b := tab.partOfLine[i]
		p.eS[b] += p.r2S[i]
	}
	p.spreadShort()
	for b := range n {
		nb := float64(p.ecbS[b]*tab.norm[b]) * psyShortBC
		if nb < tab.qthr[b] {
			nb = tab.qthr[b]
		}
		p.nbS[b] = nb
	}
}

// analyzeShort runs the short-block analysis over the granule's three
// 256-sample windows and fills out.XminS, out.EnS, out.PES. pcm is the
// re-centered 1024-sample buffer described at AnalyzeGranule (decision 11):
// the granule's own 576 samples occupy pcm[gStart:gStart+576), with gStart
// samples of history before it and 1024-gStart-576 samples of lookahead
// after it (224 on each side, a window centered on the granule rather than
// ending at it), so window w's center (gStart + 192w - 32, decision 8) and
// its +-128 span fall inside the buffer the caller assembles from pcmHist.
func (p *PsyModel) analyzeShort(pcm []float64, out *PsyOut) {
	tab := &psyShortTables[p.srIndex]
	const gStart = 224      // granule's first sample within the re-centered buffer (decision 11)
	_ = pcm[gStart+352+127] // bounds check once: window 2's span reaches furthest
	sfb := &sfbWidthsShort[p.srIndex]

	var pes float64
	for w := range 3 {
		center := gStart + 192*w - 32
		p.analyzeShortWindow(pcm, center)
		p.computeShortThresholds()

		freq := 0
		for s := range 13 {
			var x, en float64
			for range sfb[s] {
				b := tab.partOfBand[freq]
				x += p.nbS[b] / tab.mlines[b]
				en += p.eS[b] / tab.mlines[b]
				freq++
			}
			out.XminS[3*s+w] = x
			out.EnS[3*s+w] = en
		}

		for b := range tab.nParts {
			if ratio := p.eS[b] / p.nbS[b]; ratio > 1 {
				pes += float64(tab.lines[b] * plog(ratio))
			}
		}
	}
	out.PES = float64(pes * psyLog2E) // nats -> bits, same convention as PE
}

// AnalyzeGranule runs the full model 2 long-block analysis on a 1024-sample
// window of one channel's PCM (float64 in [-1, 1], oldest first), plus the
// short-path analysis, so every call fills all of out whatever the granule's
// block type. Allocation-free after Reset. The encoder does not call it:
// Encoder.analyzeRep runs analyzeLong on every granule and analyzeShort only
// where the short outputs are read.
//
// pcm is CENTERED on the granule (design decision 11, increment 7): the
// granule's own 576 samples occupy pcm[224:800), with 224 samples of
// history before them and 224 samples of lookahead after, rather than the
// pre-increment-7 causal window that ended at the granule's last sample.
// Encoder.codeFrame assembles this window from pcmHist, which holds the
// one-frame PCM lookahead the centering needs.
func (p *PsyModel) AnalyzeGranule(pcm []float64, out *PsyOut) {
	p.analyzeLong(pcm, out)
	p.analyzeShort(pcm, out)
}

// analyzeLong runs the long-block analysis alone (pcm as for AnalyzeGranule):
// it advances the spectral and threshold history and fills out.Xmin, out.En,
// out.SMR and out.PE, leaving out's short-path fields untouched. The long
// path carries state from one granule to the next (prevRe, prevIm, the kept
// magnitudes, nbPrev), so it must run on every granule in stream order.
// analyzeShort carries none and can be left out for a granule whose short
// outputs nobody reads.
func (p *PsyModel) analyzeLong(pcm []float64, out *PsyOut) {
	p.analyzeSpectrum(pcm)
	p.computeThresholds()
	p.mapToSfb(out)
}
