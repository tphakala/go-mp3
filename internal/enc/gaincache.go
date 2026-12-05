package enc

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

// quantCache holds, for one granule-channel's spectrum and band layout, every
// band's quantization at every quantizer exponent q the exact global_gain scan
// has asked for, plus the monotone bit floor (monoPairFloor summed over the
// band's pairs) of each. The exact scan quantizes the whole spectrum at every
// gain from minGlobalGain up to the first fit, and across the iterations of
// one outer-loop call it revisits the same (band, q) states over and over (an
// iteration's usual step amplifies one band under outerLoop, or a batch of
// bands under outerLoopFast, and leaves the others where they were, and a
// band's quantization depends only on its lines and q), so serving them from
// here replaces repeated quantizer work with copies. outerLoopFast's exact
// step (exactSteps) also probes a band's rows and noise at exponents above the
// coded one.
//
// It also holds each band's largest |xr|, a memo of each band's minimum gain
// per amplification (minGainHit and fillMinGain, which minGain and exactSteps
// read), each band's quantization noise per exponent (rowNoiseHit and
// fillRowNoise, which noiseOf reads for every band and bandNoiseAt for the
// exact step's probes), a count of the codings made since reset, and the answer of an
// earlier bound search (hint). The first four depend only on xr and lay (and
// the codings made with them), so reset refills and clears them with the rows;
// the hint is not one of the entries and survives reset.
//
// Keys are (band, q), never the global_gain or the scalefactor state: two gains
// and two scalefactor states that yield the same exponent for a band yield the
// same lines for it. A band's lines depend only on its own xr lines and q, not
// on neighbouring bands: quantizeBandGo reads only its own band, and
// QuantizePow34Bands keeps no state across bands, so a granule assembled from
// quantizeBand calls has exactly the lines of the whole-granule quantizer the
// parity tests compare against.
//
// Lifetime: valid for one outer-loop call (outerLoop or outerLoopFast). xr is
// read-only inside it, but the Encoder reuses the same xr array with new
// contents every frame, which a pointer comparison cannot detect, so the cache
// is invalidated explicitly: reset runs on entry to each outer loop and at every direct codeGranule call
// site.
// A cache used with a different xr or lay than the one it was reset for
// panics.
//
// It is about 1.0 MB and lives by value in the Encoder (allocated once, so the
// steady-state encode stays allocation-free).
type quantCache struct {
	xr    *[576]float64
	lay   *bandLayout
	valid [39][(qSpan + 63) / 64]uint64
	bound [39][qSpan]uint16
	ix    [qSpan][576]int32

	// noise[b][k] is the quantization noise of band b's row at exponent index
	// k, noiseGranule's per-band sum, valid where noiseValid has bit k set. A
	// band's noise depends only on its lines, its row and the exponent (the
	// dequantization step is stepQ(-q)), so like the row it is a function of
	// (band, exponent) within one reset.
	noise      [39][qSpan]float64
	noiseValid [39][(qSpan + 63) / 64]uint64

	// coded counts the codeGranule calls since reset. noiseOf declines while
	// it is zero: an outer loop that coded nothing leaves gc's lines and
	// global_gain as they were, which may be a coding of another spectrum.
	coded int

	// bandMax is each band's largest |xr|, and minGainOf[b][e] band b's
	// bandMinGain at e extra quarter-steps where minGainValid has bit e set:
	// minGain's memo. Both depend only on xr and lay, so reset refills the one
	// and clears the other.
	bandMax      [39]float64
	minGainOf    [39][maxExtraQuarters + 1]uint8
	minGainValid [39][(maxExtraQuarters + 64) / 64]uint64

	// hint is the answer of the last firstAdmissibleGain search that ran past
	// its lower end (a search answered at the lower end leaves it as it was).
	// It only chooses where the next search probes first, never the result, so
	// it survives reset.
	hint int
}

// reset binds the cache to xr and lay and drops every entry. It keeps hint.
func (c *quantCache) reset(xr *[576]float64, lay *bandLayout) {
	c.xr, c.lay = xr, lay
	c.valid = [39][(qSpan + 63) / 64]uint64{}
	bandMaxima(xr, lay, &c.bandMax)
	c.minGainValid = [39][(maxExtraQuarters + 64) / 64]uint64{}
	c.noiseValid = [39][(qSpan + 63) / 64]uint64{}
	c.coded = 0
}

// minGain is minGlobalGain(c.xr, sf, c.lay), with each band's own minimum
// gain remembered per amplification: across the iterations of one outer-loop
// call the scalefactor state changes in some bands at a time, so the others
// ask for an amplification they have asked for before. lay must be the layout the
// cache was reset for (codeGranule checks it first).
func (c *quantCache) minGain(sf *scfState, lay *bandLayout) int {
	gg := 0
	for b := range lay.nBands {
		e := sf.bandExtraQuarters(b, lay)
		g, ok := c.minGainHit(b, e)
		if !ok {
			g = c.fillMinGain(b, e)
		}
		gg = max(gg, g)
	}
	return gg
}

// minGainHit returns band b's remembered bandMinGain(c.bandMax[b], e) and
// true, or false when the memo does not hold it; fillMinGain then computes it.
// The split keeps the remembered case small enough to inline into minGain and
// exactSteps, which ask for the same amplifications over and over.
func (c *quantCache) minGainHit(b, e int) (int, bool) {
	if uint(e) <= maxExtraQuarters && c.minGainValid[b][e>>6]&(uint64(1)<<(e&63)) != 0 {
		return int(c.minGainOf[b][e]), true
	}
	return 0, false
}

// fillMinGain returns bandMinGain(c.bandMax[b], e) and remembers it when e
// has a memo slot.
func (c *quantCache) fillMinGain(b, e int) int {
	g := bandMinGain(c.bandMax[b], e)
	if uint(e) <= maxExtraQuarters {
		c.minGainOf[b][e] = uint8(g)
		c.minGainValid[b][e>>6] |= uint64(1) << (e & 63)
	}
	// Outside what the outer loops produce there is no memo slot.
	return g
}

// check panics if the cache is not bound to xr and lay. codeGranule calls it
// before any cached read, because entries computed from another spectrum
// would silently change the output.
func (c *quantCache) check(xr *[576]float64, lay *bandLayout) {
	if c.xr != xr || c.lay != lay {
		panic("enc: quantCache used with a spectrum or layout it was not reset for")
	}
}

// ensure fills band b (lines [off, off+w)) at exponent index k = q - qMin if
// it is not cached yet.
func (c *quantCache) ensure(b, off, w, k int) {
	word, bit := k>>6, uint64(1)<<(k&63)
	if c.valid[b][word]&bit != 0 {
		return
	}
	row := c.ix[k][off : off+w]
	quantizeBand(row, c.xr[off:off+w], stepQ(k+qMin))
	sum := 0
	for i := 0; i < w; i += 2 {
		sum += int(monoPairFloor[magClassOf(abs32(row[i]))][magClassOf(abs32(row[i+1]))])
	}
	c.bound[b][k] = uint16(sum)
	c.valid[b][word] |= bit
}

// boundAt returns the monotone lower bound on the part3 bits of the spectrum
// quantized at gg: the sum over bands of their floor sums. q0[b] is
// quantGainBase plus band b's extra quarter-steps, so band b's exponent at gg
// is q0[b]-gg. Every band floor is non-negative, so it stops filling bands as
// soon as the running sum exceeds limit and returns that partial sum; callers
// only compare the result with limit.
func (c *quantCache) boundAt(gg int, q0 *[39]int, lay *bandLayout, limit int) int {
	sum, off := 0, 0
	for b := range lay.nBands {
		w := lay.width[b]
		k := q0[b] - gg - qMin
		c.ensure(b, off, w, k)
		sum += int(c.bound[b][k])
		if sum > limit {
			return sum
		}
		off += w
	}
	return sum
}

// codeAt quantizes the spectrum at gg into gc.ix from the cache and sets
// gc.part, leaving gc.ri untouched: the quantize and partition half of a
// coding, served from the cache.
func (c *quantCache) codeAt(gg int, q0 *[39]int, lay *bandLayout, gc *granuleCoding) {
	off := 0
	for b := range lay.nBands {
		w := lay.width[b]
		k := q0[b] - gg - qMin
		c.ensure(b, off, w, k)
		copy(gc.ix[off:off+w], c.ix[k][off:off+w])
		off += w
	}
	gc.part = partitionSpectrum(&gc.ix)
}

// noiseOf writes into noise the per-band noise of gc's coding, the values
// noiseGranule(c.xr, &gc.ix, gc.globalGain, &gc.sf, lay, noise) computes, and
// reports whether it could: gc must be a coding codeGranule made with this
// cache since its last reset, and its lines must be the cache rows, which
// holds below global_gain 255 (only at 255 can codeGranule's truncation
// zero lines). It returns false at 255 without writing noise.
func (c *quantCache) noiseOf(gc *granuleCoding, lay *bandLayout, noise *[39]float64) bool {
	gg := gc.globalGain
	if gg >= 255 || c.coded == 0 {
		return false
	}
	off := 0
	for b := range lay.nBands {
		w := lay.width[b]
		// The coding was made from the cache rows at its gain, so each row
		// is already filled.
		k := quantGainBase + gc.sf.bandExtraQuarters(b, lay) - gg - qMin
		n, ok := c.rowNoiseHit(b, k)
		if !ok {
			n = c.fillRowNoise(b, off, w, k)
		}
		noise[b] = n
		off += w
	}
	return true
}

// bandNoiseAt returns the quantization noise of band b (lines [off, off+w)) at
// exponent index k = q - qMin, filling the band's row (ensure) and its noise
// entry if they are not cached yet. It needs no coding: the row and its noise
// are functions of (band, k) within one reset.
func (c *quantCache) bandNoiseAt(b, off, w, k int) float64 {
	// A remembered noise implies the row was filled since the last reset
	// (fillRowNoise reads it), so only a miss needs ensure.
	n, ok := c.rowNoiseHit(b, k)
	if !ok {
		c.ensure(b, off, w, k)
		n = c.fillRowNoise(b, off, w, k)
	}
	return n
}

// rowNoiseHit returns band b's remembered noise at exponent index k and true,
// or false when the memo does not hold it; fillRowNoise then measures it. It
// is small enough to inline into noiseOf and bandNoiseAt.
func (c *quantCache) rowNoiseHit(b, k int) (float64, bool) {
	if c.noiseValid[b][k>>6]&(uint64(1)<<(k&63)) != 0 {
		return c.noise[b][k], true
	}
	return 0, false
}

// fillRowNoise measures and remembers band b's noise (lines [off, off+w)) at
// exponent index k. Band b's row at k must already be filled (ensure) since
// the last reset: noiseOf's rows are, because the coding it reads was made
// from them, and bandNoiseAt fills the row first.
func (c *quantCache) fillRowNoise(b, off, w, k int) float64 {
	n := bandNoise(c.xr[off:off+w], c.ix[k][off:off+w], stepQ(-(k + qMin)))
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

// firstAdmissibleGain returns the smallest gg in [gg0, 254] whose bound
// boundAt is at most effBudget, else 255. No gain below it can fit: a coding
// costs at least the bound, which exceeds the budget there. The bound never
// increases with gg (monoPairFloor's doc comment), so a binary search finds
// the first admitted gain; 255 stands in as an always-admitted sentinel
// because the exact scan always codes it.
//
// hint (the answer of an earlier search) only picks where the probes start, so
// the answer is the same with any hint, including none.
func (c *quantCache) firstAdmissibleGain(gg0, effBudget int, q0 *[39]int, lay *bandLayout) int {
	if gg0 >= 255 || c.boundAt(gg0, q0, lay, effBudget) <= effBudget {
		return gg0
	}
	// The answer lies in [lo, hi]: lo-1 is rejected, hi is admitted (or is the
	// 255 sentinel). Consecutive searches usually land near each other, so
	// probe the hint first and gallop away from it before bisecting what is
	// left. The bound is monotone, so every probe narrows
	// the same interval a plain bisection would and the result is the same.
	lo, hi := gg0+1, 255
	if h := c.hint; h >= lo && h < hi {
		if c.boundAt(h, q0, lay, effBudget) <= effBudget {
			hi = h
			for step := 1; hi-step >= lo; step *= 2 {
				if c.boundAt(hi-step, q0, lay, effBudget) <= effBudget {
					hi -= step
				} else {
					lo = hi - step + 1
					break
				}
			}
		} else {
			lo = h + 1
			for step := 1; lo+step-1 < hi; step *= 2 {
				if p := lo + step - 1; c.boundAt(p, q0, lay, effBudget) <= effBudget {
					hi = p
					break
				} else {
					lo = p + 1
				}
			}
		}
	}
	for lo < hi {
		mid := (lo + hi) / 2
		if c.boundAt(mid, q0, lay, effBudget) <= effBudget {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	c.hint = lo
	return lo
}
