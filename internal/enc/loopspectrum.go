package enc

import "math"

// maxExtraQuarters is the largest bandExtraQuarters any scalefactor state can
// produce: 116 quarter-steps for short granules (see stepQTable's comment for
// the arithmetic), at most 72 for long ones. TestStepQTable pins it.
const maxExtraQuarters = 116

// qMin and qSpan bound the quantizer exponent q = (quantGainBase - gg) + extra
// that the exact scan can form: gg is 0..255 and extra 0..maxExtraQuarters, so
// q lies in [qMin, qMin+qSpan).
const (
	qMin  = quantGainBase - 255
	qSpan = 255 + maxExtraQuarters + 1
)

// fitMax is the largest scaled magnitude |x|*2^(q/4) that quantizes to at most
// maxQuant: the test sqrt(t*sqrt(t)) + quantRounding <= maxQuant is monotone in
// t, and TestMaxExponent checks that this is the last float64 to pass it.
const fitMax = 0x1.4340efb8dc1a4p+17

// maxExponent returns the largest exponent q the rate loop can form, at most
// qMin+qSpan-1, at which a band whose largest magnitude is m stays within
// maxQuant, or qMin-1 when none does. A band with e quarter-steps of
// amplification then needs global_gain quantGainBase+e-q or more.
func maxExponent(m float64) int {
	const top = qMin + qSpan - 1
	if m*stepQ(top) <= fitMax {
		return top
	}
	// fitMax/m < 2^exp, so the answer is below 4*exp, by a few steps at most.
	_, exp := math.Frexp(fitMax / m)
	q := 4 * exp
	for q >= qMin && m*stepQ(q) > fitMax {
		q--
	}
	return max(q, qMin-1)
}

// loopSpectrum holds one granule-channel's spectrum in the form the rate loop
// quantizes (see quantlines.go) and what the loop remembers about it: the 3/4
// power of every line, the same scaled by each band's current amplification,
// each band's largest usable exponent, and each band's quantization noise per
// exponent (rowNoiseHit and keepNoise). Quantizing all 576 lines at a gain is
// one short pass over y, so no quantized lines are kept.
//
// Lifetime: valid for one outer-loop call. xr is read-only inside it, but the
// Encoder reuses the same xr array with new contents every frame, which a
// pointer comparison cannot detect, so reset runs on entry to the outer loop
// and at every direct codeGranule call site. codeGranule panics on one bound
// to another xr or lay (check); noiseOf and noiseFor trust their caller.
//
// It is about 130 kB and lives by value in the Encoder (allocated once, so the
// steady-state encode stays allocation-free).
type loopSpectrum struct {
	xr  *[576]float64
	lay *bandLayout

	sgn [576]float32 // float32(xr); the kernels read its sign bits
	x34 [576]float32 // |sgn|^(3/4)
	y   [576]float32 // x34 times ampStep[amp[b]], for the band b of the line
	amp [39]int      // the amplification y holds, in quarter-steps

	// bandMax is each band's largest |xr| and qMax its maxExponent. top, top34
	// and topY hold bandMax as sgn, x34 and y hold the lines: bandClasses
	// quantizes the peaks like lines to learn each band's largest magnitude.
	bandMax          [39]float64
	qMax             [39]int
	top, top34, topY [40]float32

	// noise[b][k] is the quantization noise of band b at exponent index
	// k = q - qMin, noiseGranule's per-band sum, valid where noiseValid has bit k
	// set. It depends only on the band's lines and the exponent (the
	// dequantization step is stepQ(-q)), so any coding at that exponent can use it.
	noise      [39][qSpan]float64
	noiseValid [39][(qSpan + 63) / 64]uint64

	// coded counts the codeGranule calls since reset. noiseOf declines while
	// it is zero: an outer loop that coded nothing leaves gc's lines and
	// global_gain as they were, which may be a coding of another spectrum.
	coded int

	// hint is the answer of the last bound search. It only chooses the first
	// gain the next search probes, never the result, so it survives reset.
	hint int

	row   [maxBandWidth]int32 // bandNoiseAt's lines
	pairs codedPairs          // the last quantization, for the bit counting
}

// maxBandWidth is the widest coding band of any layout (48 kHz long band 21).
const maxBandWidth = 192

// reset binds the spectrum to xr and lay and prepares the spectrum. It keeps hint.
// xr must be finite: EncodeFrame refuses NaN and Inf samples, and nothing after
// it checks again.
func (s *loopSpectrum) reset(xr *[576]float64, lay *bandLayout) {
	s.xr, s.lay = xr, lay
	for i, x := range xr {
		s.sgn[i] = float32(x)
	}
	absPow34(s.x34[:], s.sgn[:])
	s.y = s.x34
	s.amp = [39]int{}
	off := 0
	for b := range lay.nBands {
		w := lay.width[b]
		m := maxAbs(xr[off : off+w])
		s.bandMax[b], s.qMax[b], s.top[b] = m, maxExponent(m), float32(m)
		off += w
	}
	absPow34(s.top34[:], s.top[:])
	s.topY = s.top34
	s.noiseValid = [39][(qSpan + 63) / 64]uint64{}
	s.coded = 0
}

// setAmp scales y and the band peaks in topY for sf's amplifications. Across the
// iterations of one outer-loop call the state changes in some bands at a time, so
// only the bands whose amplification moved are scaled again, always from the
// unscaled values. sf must hold values its bitstream fields can carry, which keeps
// an amplification within maxExtraQuarters.
func (s *loopSpectrum) setAmp(sf *scfState) {
	lay, off := s.lay, 0
	for b := range lay.nBands {
		w := lay.width[b]
		if e := sf.bandExtraQuarters(b, lay); e != s.amp[b] {
			scaleLines(s.y[off:off+w], s.x34[off:off+w], ampStep[e])
			s.topY[b] = s.top34[b] * ampStep[e]
			s.amp[b] = e
		}
		off += w
	}
}

// minGain returns the smallest gain that keeps every line within maxQuant under
// the amplifications setAmp was last given, or 255 when none does.
func (s *loopSpectrum) minGain() int {
	gg := 0
	for b := range s.lay.nBands {
		gg = max(gg, quantGainBase+s.amp[b]-s.qMax[b])
	}
	return min(gg, 255)
}

// check panics if the spectrum is not bound to xr and lay. codeGranule calls it
// first, because lines prepared from another spectrum would silently change
// the output.
func (s *loopSpectrum) check(xr *[576]float64, lay *bandLayout) {
	if s.xr != xr || s.lay != lay {
		panic("enc: loopSpectrum used with a spectrum or layout it was not reset for")
	}
}

// quantizeAt quantizes the spectrum at gg, under the amplifications setAmp was
// last given, into ix. A line the float32 rule cannot decide is rare (a few
// passes in a hundred meet one, up to about one in eight on tonal signals at 320
// kbps), so the bands are then redone one by one.
func (s *loopSpectrum) quantizeAt(gg int, ix *[576]int32) {
	step := expStepHi[quantGainBase-gg-qMin]
	if !quantizeLines(ix[:], s.y[:], s.sgn[:], step) {
		return
	}
	off := 0
	for b := range s.lay.nBands {
		end := off + s.lay.width[b]
		s.quantizeBand(ix[off:end], s.y[off:end], off, step, quantGainBase-gg+s.amp[b])
		off = end
	}
}

// quantizeBand writes into dst the lines of xr from off on, quantized at
// exponent q: from their scaled 3/4 powers y at step, and in float64 when one of
// them is too close to a rounding boundary for that.
func (s *loopSpectrum) quantizeBand(dst []int32, y []float32, off int, step float32, q int) {
	end := off + len(dst)
	if quantizeLines(dst, y, s.sgn[off:end], step) {
		quantizeBandGo(dst, s.xr[off:end], stepQ(q))
	}
}

// bandClasses fills s.pairs.class with the magClassOf the largest magnitude each
// band has among the big values of part, for the lines quantizeAt wrote at gg
// and s.pairs scanned; part is that scan's partition. The quantizer never reverses
// an order, so a band's largest line stays its largest when quantized, and only
// the band the big values end in has to be looked at again: past the scan's big
// values no line is above 1. For any other partition loadClasses walks the lines.
func (s *loopSpectrum) bandClasses(gg int, part spectrumPartition) {
	var tops [40]int32
	n := (s.lay.nBands + 1) &^ 1 // the kernels take even lengths
	unsure := quantizeLines(tops[:n], s.topY[:n], s.top[:n], expStepHi[quantGainBase-gg-qMin])
	first := 0
	for b := range s.lay.nBands {
		end := first + s.lay.width[b]/2
		if unsure {
			quantizeBandGo(tops[b:b+1], s.bandMax[b:b+1], stepQ(quantGainBase-gg+s.amp[b]))
		}
		m := tops[b]
		if end > part.bigValues && m == 1 {
			m = 0
			for p := first; p < part.bigValues; p++ {
				if s.pairs.idx[p] != 0 {
					m = 1
					break
				}
			}
		}
		s.pairs.class[b] = magClassOf(m)
		first = end
	}
}

// noiseOf writes into noise the per-band noise of gc's coding, the values
// noiseGranule(s.xr, &gc.ix, gc.globalGain, &gc.sf, lay, noise) computes, and
// reports whether it could: gc must be a coding codeGranule made with this
// spectrum since its last reset, and its lines must be what quantizeAt wrote, which
// holds below global_gain 255 (only at 255 can codeGranule's truncation
// zero lines). It returns false at 255 without writing noise.
func (s *loopSpectrum) noiseOf(gc *granuleCoding, lay *bandLayout, noise *[39]float64) bool {
	gg := gc.globalGain
	if gg >= 255 || s.coded == 0 {
		return false
	}
	off := 0
	for b := range lay.nBands {
		end := off + lay.width[b]
		k := quantGainBase + gc.sf.bandExtraQuarters(b, lay) - gg - qMin
		n, ok := s.rowNoiseHit(b, k)
		if !ok {
			n = s.keepNoise(b, k, bandNoise(s.xr[off:end], gc.ix[off:end], stepQ(-(k+qMin))))
		}
		noise[b] = n
		off = end
	}
	return true
}

// bandNoiseAt returns the quantization noise of band b (lines [off, off+w)) at
// exponent index k = q - qMin, quantizing the band if its noise there is not
// remembered yet. It needs no coding.
func (s *loopSpectrum) bandNoiseAt(b, off, w, k int) float64 {
	n, ok := s.rowNoiseHit(b, k)
	if !ok {
		row, end := s.row[:w], off+w
		s.quantizeBand(row, s.x34[off:end], off, expStepHi[k], k+qMin)
		n = s.keepNoise(b, k, bandNoise(s.xr[off:end], row, stepQ(-(k+qMin))))
	}
	return n
}

// rowNoiseHit returns band b's remembered noise at exponent index k and true,
// or false when it is not known. It is small enough to inline into noiseOf and
// bandNoiseAt.
func (s *loopSpectrum) rowNoiseHit(b, k int) (float64, bool) {
	if s.noiseValid[b][k>>6]&(uint64(1)<<(k&63)) != 0 {
		return s.noise[b][k], true
	}
	return 0, false
}

// keepNoise remembers band b's noise n at exponent index k and returns it.
func (s *loopSpectrum) keepNoise(b, k int, n float64) float64 {
	s.noise[b][k] = n
	s.noiseValid[b][k>>6] |= uint64(1) << (k & 63)
	return n
}

// noiseFor writes into noise the per-band noise of gc's coding of xr: noiseOf's
// values where it can serve them, else noiseGranule's. xr must be the spectrum
// gc codes (the one s was reset for, when noiseOf serves it).
func (s *loopSpectrum) noiseFor(xr *[576]float64, gc *granuleCoding, lay *bandLayout, noise *[39]float64) {
	if !s.noiseOf(gc, lay, noise) {
		noiseGranule(xr, &gc.ix, gc.globalGain, &gc.sf, lay, noise)
	}
}

// firstAdmissibleGain returns the smallest gg in [minGain, 254] whose pairBound
// is within effBudget bits, else 255, for the amplifications setAmp was last
// given. No gain from minGain up to it can fit: a coding costs at least the
// bound.
func (s *loopSpectrum) firstAdmissibleGain(effBudget int) int {
	s.hint = firstWithin(s.minGain(), s.hint, effBudget*pairBoundUnit, func(gg int) int {
		return pairBound(&s.y, gainStepLo[gg])
	})
	return s.hint
}

// firstWithin returns the smallest gg in [lo, 254] with bound(gg) <= limit, else
// 255, for a bound that is never negative and never increases with gg; lo is at
// most 255. It probes hint first and then goes where the last value points: one
// gain step takes about a twenty-fifth off the bits, so the distance to the
// limit gives the distance to the answer.
// Every probe narrows the interval that holds the answer, so hint and the
// estimate only decide how many probes it takes; after a few it bisects.
func firstWithin(lo, hint, limit int, bound func(gg int) int) int {
	const (
		stepsPerFold = 25
		estimates    = 5
	)
	hi := 255
	gg := hint
	for n := 0; lo < hi; n++ {
		gg = min(max(gg, lo), hi-1)
		v := bound(gg)
		if v <= limit {
			hi = gg
			gg -= (limit - v) * stepsPerFold / (v + 1)
		} else {
			lo = gg + 1
			gg += 1 + (v-limit)*stepsPerFold/(v+1)
		}
		if n >= estimates {
			gg = (lo + hi) / 2
		}
	}
	return lo
}
