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
// amplification then needs global_gain quantGainBase+e-q or more. The rounding of m
// to float32 can put a line a hair above fitMax there; quantizeLines and
// quantizeBandGo clamp it.
func maxExponent(m float32) int {
	const top = qMin + qSpan - 1
	x := float64(m)
	if x*stepQ(top) <= fitMax {
		return top
	}
	// fitMax is 2^17.34 and m at least 2^e, so the answer is at most 4(17-e)+1, and
	// four steps below that at the least.
	e := int(math.Float32bits(m)>>23) - 127
	q := min(4*(17-e)+1, top)
	for q >= qMin && x*stepQ(q) > fitMax {
		q--
	}
	return max(q, qMin-1)
}

// loopSpectrum holds one granule-channel's spectrum in the form the rate loop
// quantizes (see quantlines.go): the 3/4 power of every line, the same scaled by each
// band's current amplification, and each band's largest usable exponent. Quantizing all
// 576 lines at a gain is one short pass over y, so no quantized lines are kept.
//
// Lifetime: valid until xr changes. The Encoder reuses the same xr array with new
// contents every frame, so reset runs for every granule-channel of every frame.
//
// It is about 10 kB and lives by value in the Encoder, one for each
// granule-channel of a frame (allocated once, so the steady-state encode stays
// allocation-free).
type loopSpectrum struct {
	xr  *[576]float64
	lay *bandLayout

	sgn [576]float32 // float32(xr); the kernels read its sign bits
	x34 [576]float32 // |sgn|^(3/4)
	y   [576]float32 // x34 times ampStep[amp[b]], for the band b of the line
	amp [39]int      // the amplification y holds, in quarter-steps

	// top is each band's largest |sgn|, roots the sum of its |sgn|^(1/2) (loadLines), and
	// qMax the maxExponent of top. top34 and topY hold top as x34 and y hold the
	// lines: bandClasses quantizes the peaks like lines to learn each band's largest
	// magnitude. Entries beyond the layout's bands stay zero.
	top, roots, top34, topY [40]float32
	qMax                    [39]int

	// minGain is the smallest gain that keeps every line within maxQuant under
	// the amplifications y holds, or 255 when none does.
	minGain int

	// hint is the answer of the last bound search. It only chooses the first
	// gain the next search probes, never the result, so it survives reset.
	hint int

	pairs codedPairs // the last quantization, for the bit counting
}

// reset binds the spectrum to xr and lay and prepares the spectrum. It keeps hint.
// xr must be finite: EncodeFrame refuses NaN and Inf samples, and nothing after
// it checks again.
func (s *loopSpectrum) reset(xr *[576]float64, lay *bandLayout) {
	s.xr, s.lay = xr, lay
	s.top, s.roots = [40]float32{}, [40]float32{}
	loadLines(xr, &lay.width, lay.nBands, &s.sgn, &s.x34, &s.top, &s.roots)
	s.minGain = 0
	for b := range lay.nBands {
		s.qMax[b] = maxExponent(s.top[b])
		s.minGain = max(s.minGain, quantGainBase-s.qMax[b])
	}
	s.minGain = min(s.minGain, 255)
	absPow34(s.top34[:], s.top[:])
	s.y, s.topY = s.x34, s.top34
	s.amp = [39]int{}
}

// setAmp scales y and the band peaks in topY for sf's amplifications and sets minGain
// for them. Only the bands
// whose amplification moved are scaled again, always from the unscaled values. sf must hold values its bitstream fields can carry, which keeps
// an amplification within maxExtraQuarters.
func (s *loopSpectrum) setAmp(sf *scfState) {
	lay, off := s.lay, 0
	s.minGain = 0
	for b := range lay.nBands {
		w := lay.width[b]
		if e := sf.bandExtraQuarters(b, lay); e != s.amp[b] {
			scaleLines(s.y[off:off+w], s.x34[off:off+w], ampStep[e])
			s.topY[b] = s.top34[b] * ampStep[e]
			s.amp[b] = e
		}
		s.minGain = max(s.minGain, quantGainBase+s.amp[b]-s.qMax[b])
		off += w
	}
	s.minGain = min(s.minGain, 255)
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
// band has among the big values of part, for the lines ix quantizeAt wrote at gg
// and s.pairs scanned; part is that scan's partition. The quantizer never reverses
// an order, so a band's largest line stays its largest when quantized, and only
// the band the big values end in has to be looked at again: past the scan's big
// values no line is above 1. When float32 cannot decide a peak, and for any other
// partition, loadClasses walks the lines.
func (s *loopSpectrum) bandClasses(gg int, ix *[576]int32, part spectrumPartition) {
	var tops [40]int32
	n := (s.lay.nBands + 1) &^ 1 // the kernels take even lengths
	if quantizeLines(tops[:n], s.topY[:n], s.top[:n], expStepHi[quantGainBase-gg-qMin]) {
		s.pairs.loadClasses(ix, part, s.lay)
		return
	}
	first := 0
	for b := range s.lay.nBands {
		end := first + s.lay.width[b]/2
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

// firstAdmissibleGain returns the smallest gg in [minGain, 254] whose pairBound
// is within effBudget bits, else 255, for the amplifications setAmp was last
// given. No gain from minGain up to it can fit: a coding costs at least the
// bound.
func (s *loopSpectrum) firstAdmissibleGain(effBudget int) int {
	s.hint = firstWithin(s.minGain, s.hint, effBudget*pairBoundUnit, func(gg int) int {
		return pairBound(&s.y, gainStepLo[gg])
	})
	return s.hint
}

// stepsPerFold says how far a gain search has to go: one step of global_gain takes about a
// stepsPerFold-th off the bits, so the distance to the wanted bits, in fractions of what
// there is, times stepsPerFold is the distance in steps.
const stepsPerFold = 25

// firstWithin returns the smallest gg in [lo, 254] with bound(gg) <= limit, else
// 255, for a bound that is never negative and never increases with gg; lo is at
// most 255. It probes hint first and then goes where the last value points
// (stepsPerFold).
// Every probe narrows the interval that holds the answer, so hint and the
// estimate only decide how many probes it takes; after a few it bisects.
func firstWithin(lo, hint, limit int, bound func(gg int) int) int {
	const estimates = 5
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
