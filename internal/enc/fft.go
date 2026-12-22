package enc

// goRealFFT is the pure-Go form of the transform the psychoacoustic model runs
// on. The default build uses f32.RealFFT of github.com/tphakala/simd
// (fft_simd.go) and the noasm build, which links no simd code, this one
// (fft_noasm.go). It follows the operation order that f32.RealFFT documents as
// part of its interface, so both return the same bits: every operator is one
// rounded float32 operation, and a product is converted to float32 before it is
// added, so that arm64 cannot fuse the two. The transform is a self-sorting
// (Stockham) radix-8 one of half the length, with the usual split of its result
// into the spectrum of a real signal (C. Van Loan, Computational Frameworks for
// the Fast Fourier Transform, 1992).
type goRealFFT struct {
	tw   []float32 // exp(-2 pi i k/n) for k = 0..n-1, real and imaginary part in turn
	a, b []float32 // scratch, one of them the input of a pass and one its output
}

// newGoRealFFT returns the transform of n samples, 1024 or 256.
func newGoRealFFT(n int) *goRealFFT {
	t := &goRealFFT{tw: make([]float32, 2*n), a: make([]float32, n), b: make([]float32, n)}
	for k := range n {
		turn := k * (1024 / n)
		t.tw[2*k], t.tw[2*k+1] = float32(cosTurn(turn)), float32(cosTurn(turn+256)) // -sin x = cos(x + pi/2)
	}
	return t
}

// cosTurn returns cos(2 pi k/1024) for k >= 0.
func cosTurn(k int) float64 {
	k &= 1023
	k = min(k, 1024-k)
	if k > 256 {
		return -fftCos[512-k]
	}
	return fftCos[k]
}

// Forward writes bins 0 to n/2 of the unnormalized transform of src times
// window to re and im. All four slices have at least the length they need.
func (t *goRealFFT) Forward(re, im, src, window []float32) {
	n := len(t.a)
	c := n / 2 // complex points; z[2m], z[2m+1] is the m-th
	z, out := t.a, t.b
	for i := range z {
		z[i] = src[i] * window[i]
	}
	s := 1
	for ; 8*s <= c; s *= 8 {
		t.pass(out, z, s)
		z, out = out, z
	}
	if s < c { // n = 256 leaves a factor of 2
		for i := range c {
			out[i], out[c+i] = z[i]+z[c+i], z[i]-z[c+i]
		}
		z = out
	}

	re[0], im[0] = z[0]+z[1], 0
	re[c], im[c] = z[0]-z[1], 0
	re[c/2], im[c/2] = z[c], -z[c+1]
	for k := 1; k < c/2; k++ {
		ar, ai, br, bi := z[2*k], z[2*k+1], z[2*(c-k)], z[2*(c-k)+1]
		er, ei, or, oi := ar+br, ai-bi, ai+bi, br-ar
		wr, wi := t.tw[2*k], t.tw[2*k+1]
		tr := float32(or*wr) - float32(oi*wi)
		ti := float32(or*wi) + float32(oi*wr)
		re[k], im[k] = (er+tr)*0.5, (ei+ti)*0.5
		re[c-k], im[c-k] = (er-tr)*0.5, (ti-ei)*0.5
	}
}

// pass is the radix-8 pass after passes of radix product s.
func (t *goRealFFT) pass(out, in []float32, s int) {
	c := len(in) / 2
	l := c / (8 * s)
	var x [16]float32
	for i := range l {
		for k := range s {
			for j := range 8 {
				at := 2 * (k + s*(i+l*j))
				x[2*j], x[2*j+1] = in[at], in[at+1]
			}
			dft8(&x)
			at := 2 * (k + 8*s*i)
			out[at], out[at+1] = x[0], x[1]
			for q := 1; q < 8; q++ {
				at += 2 * s
				if l == 1 { // the last pass multiplies by nothing, not by 1
					out[at], out[at+1] = x[2*q], x[2*q+1]
					continue
				}
				xr, xi := x[2*q], x[2*q+1]
				turn := 2 * (2 * s * i * q) // exp(-2 pi i iq/8l), 8l being n/2s
				wr, wi := t.tw[turn], t.tw[turn+1]
				out[at] = float32(xr*wr) - float32(xi*wi)
				out[at+1] = float32(xr*wi) + float32(xi*wr)
			}
		}
	}
}

// dft4 is the DFT of four points, each a real and an imaginary part.
//
//nolint:gocritic // eight scalar results stay in registers
func dft4(x0r, x0i, x1r, x1i, x2r, x2i, x3r, x3i float32) (y0r, y0i, y1r, y1i, y2r, y2i, y3r, y3i float32) {
	ar, ai, br, bi := x0r+x2r, x0i+x2i, x0r-x2r, x0i-x2i
	cr, ci, dr, di := x1r+x3r, x1i+x3i, x1r-x3r, x1i-x3i
	return ar + cr, ai + ci, br + di, bi - dr, ar - cr, ai - ci, br - di, bi + dr
}

// dft8 replaces eight points by their DFT.
func dft8(x *[16]float32) {
	const h = float32(sqrtHalf)
	e0r, e0i, e1r, e1i, e2r, e2i, e3r, e3i := dft4(x[0], x[1], x[4], x[5], x[8], x[9], x[12], x[13])
	o0r, o0i, o1r, o1i, o2r, o2i, o3r, o3i := dft4(x[2], x[3], x[6], x[7], x[10], x[11], x[14], x[15])
	pr, pi := float32((o1r+o1i)*h), float32((o1i-o1r)*h)
	rr, ri := float32((o3i-o3r)*h), float32((o3r+o3i)*h)
	x[0], x[1], x[8], x[9] = e0r+o0r, e0i+o0i, e0r-o0r, e0i-o0i
	x[2], x[3], x[10], x[11] = e1r+pr, e1i+pi, e1r-pr, e1i-pi
	x[4], x[5], x[12], x[13] = e2r+o2i, e2i-o2r, e2r-o2i, e2i+o2r
	x[6], x[7], x[14], x[15] = e3r+rr, e3i-ri, e3r-rr, e3i+ri
}
