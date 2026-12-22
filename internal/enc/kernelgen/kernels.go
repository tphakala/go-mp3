package main

import "math"

const (
	bands  = 32
	slots  = 18 // subband samples per granule, and spectral lines per subband
	mdctLn = 40 // row length of the MDCT output: 32 subbands padded to a multiple of 8 lanes

	// Row lengths of the psychoacoustic model's arrays, padded likewise.
	specLn  = 520 // 513 bins of a long window
	specLnS = 136 // 129 bins of a short one
	parts   = 62  // the most partitions any sample rate has, for a long window
	partLn  = 64
	partsS  = 44 // and for a short one
	partLnS = 48
)

func arr(name string, size int) param { return param{name, size} }

// kernels lists every kernel, in the order of the generated files.
func kernels() []*kernel {
	return []*kernel{
		fbFold(), fbDCT(), mdctLong(), mdctShort(), aliasOut(),
		psyMidSide("psyMidSide", specLn), psyUnpredict(), psyThreshold(), psyEntropy("psyEntropy", partLn),
		psyMidSide("psyMidSideShort", specLnS), psyEnergyShort(), psyThresholdShort(), psyEntropy("psyEntropyShort", partLnS),
	}
}

// fbFold is one time step of the polyphase filterbank up to its transform: the
// 512 products with the analysis window and the partial sums (ISO/IEC 11172-3
// C.1.3), folded around the symmetry of the 64-column matrix to the 32 inputs
// of a DCT-III (K. Konstantinides, IEEE Signal Processing Letters 1(2), 1994).
// x starts one sample before the step's 512 samples, oldest first. The comment
// on fbDown and fbUp in filterbank.go, which are the coefficients down and up,
// derives the order in which the two halves of the fold read x.
func fbFold() *kernel {
	k := newKernel("fbFold", bands/2, arr("x", 513), arr("down", 512), arr("up", 8*bands), arr("out", bands))
	for half := 0; half < bands; half += bands / 2 {
		var a, b *node
		for r := range 8 {
			p := k.mul(k.load("x", 48+64*r-half, -1), k.load("down", 47+64*r-half, -1))
			q := k.mul(k.load("x", 64*r+(48+half)%64, 1), k.load("up", bands*r+half, 1))
			if r == 0 {
				a, b = p, q
				continue
			}
			a, b = k.add(a, p), k.add(b, q)
		}
		k.store("out", half, k.add(k.reverse(a), b)) // both factors of a run down in j
	}
	return k
}

// fbDCT is the 32-point DCT-III of every time step: 18 rows of 32 in and out.
func fbDCT() *kernel {
	k := newKernel("fbDCT", slots, arr("in", slots*bands), arr("out", slots*bands))
	var x []*node
	for i := 0; i < bands; i += 4 {
		v := k.load4("in", i, bands)
		x = append(x, v[:]...)
	}
	y := k.dct3(x)
	for i := 0; i < bands; i += 4 {
		k.store4("out", i, bands, y[i:i+4])
	}
	return k
}

// mdctLong is the windowed 36-point MDCT of all 32 subbands: prev and cur hold
// 18 rows of 32 subband samples, x takes 18 rows of 40, line k of subband b at
// x[k*40+b]. w is the window, four subbands per entry; mdct.go folds the output
// scale, the frequency inversion and mdct's signs into it.
func mdctLong() *kernel {
	k := newMDCT("mdctLong")
	k.mdct(slots, 0, 0, 0)
	return k
}

// mdctShort is the three windowed 12-point MDCTs of all 32 subbands: the
// windows start 6 samples apart, 6 into prev, and take 12 entries of w each;
// line k of window s of subband b goes to x[(6*s+k)*40+b].
func mdctShort() *kernel {
	k := newMDCT("mdctShort")
	for s := range 3 {
		k.mdct(6, 6+6*s, 12*s, 6*s)
	}
	return k
}

func newMDCT(name string) *kernel {
	return newKernel(name, bands, arr("prev", slots*bands), arr("cur", slots*bands), arr("w", 36*4), arr("x", slots*mdctLn))
}

// mdct appends the MDCT of 2m windowed samples z to m lines, X[k] = sum z[n]
// cos(pi/4m (2n+1+m)(2k+1)), as the DCT-IV of the samples folded by time-domain
// aliasing (J. Princen, A. Johnson and A. Bradley, ICASSP 1987). The samples
// start at row first of prev and cur, their window at entry win of w, and the
// lines go to row line of x on. Both terms of the fold's first half are
// negative, and the window's second half carries that sign.
func (k *kernel) mdct(m, first, win, line int) {
	z := func(n int) *node {
		row, from := first+n, "prev"
		if row >= slots {
			row, from = row-slots, "cur"
		}
		return k.mul(k.load(from, row*bands, 1), k.load("w", (win+n)*4, repeat4))
	}
	u := make([]*node, m)
	for n := range m {
		if n < m/2 {
			u[n] = k.add(z(3*m/2-1-n), z(3*m/2+n))
		} else {
			u[n] = k.sub(z(n-m/2), z(3*m/2-1-n))
		}
	}
	for i, y := range k.dct4(u) {
		k.store("x", (line+i)*mdctLn, y)
	}
}

// aliasOut applies the alias reduction butterflies between subbands j and j+1
// (ISO/IEC 11172-3 Table B.9) and writes lines 8..17 of j and 0..7 of j+1 in
// line order, 18 lines per subband. With c negative, as in the table, the
// rotation is the inverse of the decoder's.
func aliasOut() *kernel {
	k := newKernel("aliasOut", bands-1, arr("x", slots*mdctLn), arr("xr", slots*bands))
	var y [2 * slots]*node // lines of subbands j and j+1
	for i, c := range []float64{-0.6, -0.535, -0.33, -0.185, -0.095, -0.041, -0.0142, -0.0037} {
		norm := math.Sqrt(1 + float64(c*c))
		cs, ca := 1/norm, c/norm
		u, d := k.load("x", i*mdctLn+1, 1), k.load("x", (17-i)*mdctLn, 1)
		y[18+i] = k.sub(k.scale(u, cs), k.scale(d, ca))
		y[17-i] = k.add(k.scale(u, ca), k.scale(d, cs))
	}
	y[8], y[9] = k.load("x", 8*mdctLn, 1), k.load("x", 9*mdctLn, 1)
	for _, i := range []int{8, 12, 14, 18, 22} { // 14 repeats two lines to write 16 and 17
		k.store4("xr", i, slots, y[i:i+4])
	}
	return k
}

// psyMidSide forms the spectra of M = (L+R)/sqrt 2 and S = (L-R)/sqrt 2 from
// those of L and R, the transform being linear.
func psyMidSide(name string, row int) *kernel {
	k := newKernel(name, 2*row, arr("l", 2*row), arr("r", 2*row), arr("m", 2*row), arr("s", 2*row))
	l, r := k.load("l", 0, 1), k.load("r", 0, 1)
	k.store("m", 0, k.scale(k.add(l, r), math.Sqrt2/2))
	k.store("s", 0, k.scale(k.sub(l, r), math.Sqrt2/2))
	return k
}

// tiny keeps a zero magnitude out of a denominator. Any other magnitude is far
// above it: as the square root of a float32 it is at least 2^-75.
const tiny = 0x1p-100

// psyUnpredict computes, for every bin, the energy and the unpredictability
// measure of psychoacoustic model 2 (ISO/IEC 11172-3 D.2.4, steps c and d). spec
// holds the bins' real and imaginary parts, a row each. h1 and h2 describe the
// spectra one and two granules back by three rows: the unit phasor's real and
// imaginary part and the magnitude; h0 takes the same for this one. energy takes
// two rows, r^2 and c r^2, c being the unpredictability.
//
// The annex predicts the magnitude 2 r1 - r2 and the phase 2 f1 - f2. The
// predicted phasor is u1^2 conj(u2), so no angle is needed.
func psyUnpredict() *kernel {
	k := newKernel("psyUnpredict", specLn, arr("spec", 2*specLn), arr("h1", 3*specLn), arr("h2", 3*specLn),
		arr("h0", 3*specLn), arr("energy", 2*specLn))
	re, im := k.load("spec", 0, 1), k.load("spec", specLn, 1)
	re1, im1, r1 := k.load("h1", 0, 1), k.load("h1", specLn, 1), k.load("h1", 2*specLn, 1)
	re2, im2, r2 := k.load("h2", 0, 1), k.load("h2", specLn, 1), k.load("h2", 2*specLn, 1)

	e := k.add(k.mul(re, re), k.mul(im, im))
	r := k.sqrt(e)
	one := k.constant(1)
	// known is 1, or 0 where a past magnitude is 0: without two granules of
	// history there is no prediction. rp = 0 then makes the distance the
	// magnitude itself and c exactly 1.
	known := k.min(k.scale(k.min(r1, r2), 0x1p75), one)
	rp := k.mul(k.sub(k.add(r1, r1), r2), known)
	cos2 := k.sub(k.mul(re1, re1), k.mul(im1, im1))
	sin2 := k.mul(k.add(re1, re1), im1)
	cosP := k.add(k.mul(cos2, re2), k.mul(sin2, im2))
	sinP := k.sub(k.mul(sin2, re2), k.mul(cos2, im2))
	dRe, dIm := k.sub(re, k.mul(rp, cosP)), k.sub(im, k.mul(rp, sinP))
	dist := k.sqrt(k.add(k.mul(dRe, dRe), k.mul(dIm, dIm)))
	absRp := k.max(rp, k.sub(k.constant(0), rp))
	c := k.min(k.div(dist, k.max(k.add(r, absRp), k.constant(tiny))), one)
	k.store("energy", 0, e)
	k.store("energy", specLn, k.mul(c, e))

	inv := k.div(one, k.max(r, k.constant(tiny)))
	k.store("h0", 0, k.mul(re, inv))
	k.store("h0", specLn, k.mul(im, inv))
	k.store("h0", 2*specLn, r)
	return k
}

// spread is the spreading convolution (ISO/IEC 11172-3 D.2.4, step f): the sum
// of row bb of sprd times value bb over n partitions. The values stand from off
// on, each four times in a row, so that a vector of them is one load. Four sums
// run side by side, so that an addition need not wait for the one before it.
func (k *kernel) spread(values string, off, n, row int) *node {
	var s [4]*node
	for bb := range n {
		p := k.mul(k.load("sprd", bb*row, 1), k.load(values, off+4*bb, repeat4))
		if bb < 4 {
			s[bb] = p
		} else {
			s[bb%4] = k.add(s[bb%4], p)
		}
	}
	return k.add(k.add(s[0], s[1]), k.add(s[2], s[3]))
}

// horner is the polynomial c[0] + c[1] x + ... at x.
func (k *kernel) horner(x *node, c []float64) *node {
	v := k.constant(c[len(c)-1])
	for i := len(c) - 2; i >= 0; i-- {
		v = k.add(k.mul(x, v), k.constant(c[i]))
	}
	return v
}

// snrPoly is 10^(-0.251) x^(0.43 ln 10 - 1) for x in [e^(-1.299/0.43),
// e^(-0.299/0.43)], interpolated at the nine Chebyshev nodes of that interval;
// the relative error stays below 1.9e-5.
var snrPoly = []float64{
	0x1.2c6c62p-01, -0x1.14ea4ep-02, 0x1.45fe68p+01, -0x1.0ba75p+04, 0x1.1e65f6p+06,
	-0x1.87a6aep+07, 0x1.4932e6p+08, -0x1.355932p+08, 0x1.f0f82cp+06,
}

// log2Poly is log2(1+y)/y for y in [0, 1], interpolated likewise; the relative
// error stays below 6e-8.
var log2Poly = []float64{
	0x1.715476p+00, -0x1.71536ap-01, 0x1.ec3716p-02, -0x1.6ee5f4p-02, 0x1.19d396p-02,
	-0x1.91e5bap-03, 0x1.ca106ep-04, -0x1.579d1p-05, 0x1.e4aa42p-08,
}

// psyThreshold is every partition's masking threshold (ISO/IEC 11172-3 D.2.4,
// steps f to k). e holds the partitions' energies and then their energies
// weighted by the unpredictability, in the layout of spread; weight is the
// normalization of the spreading, quiet the threshold in quiet and prev the
// thresholds of the granule before.
//
// The annex derives from the spread unpredictability cb the tonality
// tb = -0.299 - 0.43 ln cb, limited to [0, 1], and from that the ratio
// 10^(-(5.5 + 10 tb)/10), 5.5 dB below noise and 15.5 dB below tones. Together
// they are one power of cb, 10^(-0.251) cb^(0.43 ln 10), with cb limited to
// [e^(-1.299/0.43), e^(-0.299/0.43)].
//
// The annex limits the threshold to 2 times the last one and 16 times the one
// before that. The second limit never binds: a threshold is at most twice its
// predecessor or the threshold in quiet, so twice the last one is at most four
// times the one before.
func psyThreshold() *kernel {
	k := newKernel("psyThreshold", partLn, arr("e", 2*4*partLn), arr("sprd", partLn*partLn), arr("weight", partLn),
		arr("quiet", partLn), arr("prev", partLn), arr("nb", partLn))
	ecb := k.spread("e", 0, parts, partLn)
	ctb := k.spread("e", 4*partLn, parts, partLn)
	cb := k.div(ctb, k.max(ecb, k.constant(tiny)))
	cb = k.min(k.max(cb, k.constant(math.Exp(-1.299/0.43))), k.constant(math.Exp(-0.299/0.43)))
	ratio := k.mul(k.horner(cb, snrPoly), cb)
	raw := k.mul(k.mul(ecb, k.load("weight", 0, 1)), ratio)
	prev := k.load("prev", 0, 1)
	k.store("nb", 0, k.max(k.min(raw, k.add(prev, prev)), k.load("quiet", 0, 1)))
	return k
}

// psyEntropy is every partition's share of the perceptual entropy in bits
// (J. D. Johnston, IEEE JSAC 6(2), 1988): lines log2(e/nb) where the energy
// exceeds the threshold, else 0.
func psyEntropy(name string, n int) *kernel {
	k := newKernel(name, n, arr("e", n), arr("nb", n), arr("lines", n), arr("bits", n))
	q := k.max(k.div(k.load("e", 0, 1), k.load("nb", 0, 1)), k.constant(1))
	exponent := k.sub(k.exponent(q), k.constant(127))
	y := k.scale(k.fraction(q), 0x1p-23) // q = 2^exponent (1 + y)
	k.store("bits", 0, k.mul(k.load("lines", 0, 1), k.add(exponent, k.mul(k.horner(y, log2Poly), y))))
	return k
}

// psyEnergyShort is the energy of a short window's bins.
func psyEnergyShort() *kernel {
	k := newKernel("psyEnergyShort", specLnS, arr("spec", 2*specLnS), arr("energy", specLnS))
	re, im := k.load("spec", 0, 1), k.load("spec", specLnS, 1)
	k.store("energy", 0, k.add(k.mul(re, re), k.mul(im, im)))
	return k
}

// psyThresholdShort is the masking threshold of a short window's partitions:
// the spread energy times weight, at least the threshold in quiet. Without
// history there is neither a tonality nor a pre-echo limit.
func psyThresholdShort() *kernel {
	k := newKernel("psyThresholdShort", partLnS, arr("e", 4*partLnS), arr("sprd", partLnS*partLnS), arr("weight", partLnS),
		arr("quiet", partLnS), arr("nb", partLnS))
	ecb := k.spread("e", 0, partsS, partLnS)
	k.store("nb", 0, k.max(k.mul(ecb, k.load("weight", 0, 1)), k.load("quiet", 0, 1)))
	return k
}
