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

// quantCache holds one granule-channel's spectrum in the form the rate loop
// quantizes (see quantlines.go) and what the loop remembers about it: the 3/4
// power of every line, the same scaled by each band's current amplification,
// each band's largest usable exponent, and each band's quantization noise per
// exponent (rowNoiseHit and keepNoise). Quantizing all 576 lines at a gain is
// one short pass over y, so no quantized lines are kept.
//
// Lifetime: valid for one outer-loop call. xr is read-only inside it, but the
// Encoder reuses the same xr array with new contents every frame, which a
// pointer comparison cannot detect, so reset runs on entry to the outer loop
// and at every direct codeGranule call site. codeGranule panics on a cache bound
// to another xr or lay (check); noiseOf and noiseFor trust their caller.
//
// It is about 130 kB and lives by value in the Encoder (allocated once, so the
// steady-state encode stays allocation-free).
type quantCache struct {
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

// reset binds the cache to xr and lay and prepares the spectrum. It keeps hint.
// xr must be finite: EncodeFrame refuses NaN and Inf samples, and nothing after
// it checks again.
func (c *quantCache) reset(xr *[576]float64, lay *bandLayout) {
	c.xr, c.lay = xr, lay
	for i, x := range xr {
		c.sgn[i] = float32(x)
	}
	absPow34(c.x34[:], c.sgn[:])
	c.y = c.x34
	c.amp = [39]int{}
	off := 0
	for b := range lay.nBands {
		w := lay.width[b]
		m := maxAbs(xr[off : off+w])
		c.bandMax[b], c.qMax[b], c.top[b] = m, maxExponent(m), float32(m)
		off += w
	}
	absPow34(c.top34[:], c.top[:])
	c.topY = c.top34
	c.noiseValid = [39][(qSpan + 63) / 64]uint64{}
	c.coded = 0
}

// setAmp scales y and the band peaks in topY for sf's amplifications. Across the
// iterations of one outer-loop call the state changes in some bands at a time, so
// only the bands whose amplification moved are scaled again, always from the
// unscaled values. sf must hold values its bitstream fields can carry, which keeps
// an amplification within maxExtraQuarters.
func (c *quantCache) setAmp(sf *scfState) {
	lay, off := c.lay, 0
	for b := range lay.nBands {
		w := lay.width[b]
		if e := sf.bandExtraQuarters(b, lay); e != c.amp[b] {
			scaleLines(c.y[off:off+w], c.x34[off:off+w], ampStep[e])
			c.topY[b] = c.top34[b] * ampStep[e]
			c.amp[b] = e
		}
		off += w
	}
}

// minGain returns the smallest gain that keeps every line within maxQuant under
// the amplifications setAmp was last given, or 255 when none does.
func (c *quantCache) minGain() int {
	gg := 0
	for b := range c.lay.nBands {
		gg = max(gg, quantGainBase+c.amp[b]-c.qMax[b])
	}
	return min(gg, 255)
}

// check panics if the cache is not bound to xr and lay. codeGranule calls it
// first, because lines prepared from another spectrum would silently change
// the output.
func (c *quantCache) check(xr *[576]float64, lay *bandLayout) {
	if c.xr != xr || c.lay != lay {
		panic("enc: quantCache used with a spectrum or layout it was not reset for")
	}
}

// quantizeAt quantizes the spectrum at gg, under the amplifications setAmp was
// last given, into ix. A line the float32 rule cannot decide is rare (a few
// passes in a hundred meet one, up to about one in eight on tonal signals at 320
// kbps), so the bands are then redone one by one.
func (c *quantCache) quantizeAt(gg int, ix *[576]int32) {
	step := expStepHi[quantGainBase-gg-qMin]
	if !quantizeLines(ix[:], c.y[:], c.sgn[:], step) {
		return
	}
	off := 0
	for b := range c.lay.nBands {
		end := off + c.lay.width[b]
		c.quantizeBand(ix[off:end], c.y[off:end], off, step, quantGainBase-gg+c.amp[b])
		off = end
	}
}

// quantizeBand writes into dst the lines of xr from off on, quantized at
// exponent q: from their scaled 3/4 powers y at step, and in float64 when one of
// them is too close to a rounding boundary for that.
func (c *quantCache) quantizeBand(dst []int32, y []float32, off int, step float32, q int) {
	end := off + len(dst)
	if quantizeLines(dst, y, c.sgn[off:end], step) {
		quantizeBandGo(dst, c.xr[off:end], stepQ(q))
	}
}

// bandClasses fills c.pairs.class with the magClassOf the largest magnitude each
// band has among the big values of part, for the lines quantizeAt wrote at gg
// and c.pairs scanned. The quantizer never reverses an order, so a band's largest
// line stays its largest when quantized, and only the band the big values end
// in has to be looked at again: past them no line is above 1.
func (c *quantCache) bandClasses(gg int, part spectrumPartition) {
	var tops [40]int32
	n := (c.lay.nBands + 1) &^ 1 // the kernels take even lengths
	unsure := quantizeLines(tops[:n], c.topY[:n], c.top[:n], expStepHi[quantGainBase-gg-qMin])
	first := 0
	for b := range c.lay.nBands {
		end := first + c.lay.width[b]/2
		if unsure {
			quantizeBandGo(tops[b:b+1], c.bandMax[b:b+1], stepQ(quantGainBase-gg+c.amp[b]))
		}
		m := tops[b]
		if end > part.bigValues && m == 1 {
			m = 0
			for p := first; p < part.bigValues; p++ {
				if c.pairs.idx[p] != 0 {
					m = 1
					break
				}
			}
		}
		c.pairs.class[b] = magClassOf(m)
		first = end
	}
}

// noiseOf writes into noise the per-band noise of gc's coding, the values
// noiseGranule(c.xr, &gc.ix, gc.globalGain, &gc.sf, lay, noise) computes, and
// reports whether it could: gc must be a coding codeGranule made with this
// cache since its last reset, and its lines must be what quantizeAt wrote, which
// holds below global_gain 255 (only at 255 can codeGranule's truncation
// zero lines). It returns false at 255 without writing noise.
func (c *quantCache) noiseOf(gc *granuleCoding, lay *bandLayout, noise *[39]float64) bool {
	gg := gc.globalGain
	if gg >= 255 || c.coded == 0 {
		return false
	}
	off := 0
	for b := range lay.nBands {
		end := off + lay.width[b]
		k := quantGainBase + gc.sf.bandExtraQuarters(b, lay) - gg - qMin
		n, ok := c.rowNoiseHit(b, k)
		if !ok {
			n = c.keepNoise(b, k, bandNoise(c.xr[off:end], gc.ix[off:end], stepQ(-(k+qMin))))
		}
		noise[b] = n
		off = end
	}
	return true
}

// bandNoiseAt returns the quantization noise of band b (lines [off, off+w)) at
// exponent index k = q - qMin, quantizing the band if its noise there is not
// remembered yet. It needs no coding.
func (c *quantCache) bandNoiseAt(b, off, w, k int) float64 {
	n, ok := c.rowNoiseHit(b, k)
	if !ok {
		row, end := c.row[:w], off+w
		c.quantizeBand(row, c.x34[off:end], off, expStepHi[k], k+qMin)
		n = c.keepNoise(b, k, bandNoise(c.xr[off:end], row, stepQ(-(k+qMin))))
	}
	return n
}

// rowNoiseHit returns band b's remembered noise at exponent index k and true,
// or false when it is not known. It is small enough to inline into noiseOf and
// bandNoiseAt.
func (c *quantCache) rowNoiseHit(b, k int) (float64, bool) {
	if c.noiseValid[b][k>>6]&(uint64(1)<<(k&63)) != 0 {
		return c.noise[b][k], true
	}
	return 0, false
}

// keepNoise remembers band b's noise n at exponent index k and returns it.
func (c *quantCache) keepNoise(b, k int, n float64) float64 {
	c.noise[b][k] = n
	c.noiseValid[b][k>>6] |= uint64(1) << (k & 63)
	return n
}

// noiseFor writes into noise the per-band noise of gc's coding of xr: noiseOf's
// values where it can serve them, else noiseGranule's. xr must be the spectrum
// gc codes (the one the cache was reset for, when noiseOf serves it).
func (c *quantCache) noiseFor(xr *[576]float64, gc *granuleCoding, lay *bandLayout, noise *[39]float64) {
	if !c.noiseOf(gc, lay, noise) {
		noiseGranule(xr, &gc.ix, gc.globalGain, &gc.sf, lay, noise)
	}
}

// firstAdmissibleGain returns the smallest gg in [minGain, 254] whose pairBound
// is within effBudget bits, else 255, for the amplifications setAmp was last
// given. No gain from minGain up to it can fit: a coding costs at least the
// bound.
func (c *quantCache) firstAdmissibleGain(effBudget int) int {
	c.hint = firstWithin(c.minGain(), c.hint, effBudget*pairBoundUnit, func(gg int) int {
		return pairBound(&c.y, gainStepLo[gg])
	})
	return c.hint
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
