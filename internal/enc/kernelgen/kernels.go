package main

import "math"

const (
	bands  = 32
	slots  = 18 // subband samples per granule, and spectral lines per subband
	mdctLn = 40 // row length of the MDCT output: 32 subbands padded to a multiple of 8 lanes
)

func arr(name string, size int) param { return param{name, size} }

// kernels lists every kernel, in the order of the generated files.
func kernels() []*kernel {
	return []*kernel{fbFold(), fbDCT(), mdctLong(), mdctShort(), aliasOut()}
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
