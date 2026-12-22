package enc

import (
	"encoding/binary"
	"hash/fnv"
	"math"
	"math/cmplx"
	"testing"

	"github.com/tphakala/go-mp3/internal/testsignal"
)

func TestHannWindowsKnownAnswer(t *testing.T) {
	cases := []struct {
		w []float64
		n int
	}{
		{hannWindow1024[:], 1024},
		{hannWindow256[:], 256},
	}
	norm := math.Sqrt(8.0 / 3.0) // correctly rounded, cross-arch exact
	for _, c := range cases {
		if len(c.w) != c.n {
			t.Fatalf("N=%d: window has %d entries", c.n, len(c.w))
		}
		if c.w[0] != 0 {
			t.Errorf("N=%d: w[0] = %v, want exactly 0", c.n, c.w[0])
		}
		// The generator computes i in [0, N/2] and mirrors, so symmetry is
		// bit-exact by construction, and w[N/2] hits cos(pi) = -1 exactly:
		// w[N/2] = sqrt(8/3) exactly.
		if math.Float64bits(c.w[c.n/2]) != math.Float64bits(norm) {
			t.Errorf("N=%d: w[N/2] = %x, want sqrt(8/3) = %x", c.n, c.w[c.n/2], norm)
		}
		for i := 1; i < c.n/2; i++ {
			if math.Float64bits(c.w[i]) != math.Float64bits(c.w[c.n-i]) {
				t.Errorf("N=%d: w[%d] != w[%d] (mirror symmetry broken)", c.n, i, c.n-i)
			}
		}
		for i := 0; i <= c.n/2; i++ {
			// closeToFormula (not a raw ulp bound): the reference chains
			// several roundings (2*pi*i/N, then math.Cos, then two more
			// mults and a subtract), and math.Cos is not bit-identical
			// across amd64 and arm64, so the recompute lands up to ~2 ulp
			// from the committed literal on arm64 (e.g. w[154] at N=1024).
			// The literal is the runtime truth, frozen by the checksum and
			// symmetry checks above; this only proves the transcription. The
			// 1e-12 absolute tolerance also sidesteps ulpDistance's cap of 4,
			// which would mask a >4 ulp divergence.
			want := norm * 0.5 * (1 - math.Cos(2*math.Pi*float64(i)/float64(c.n)))
			if !closeToFormula(c.w[i], want) {
				t.Errorf("N=%d w[%d] = %x: not close to closed form %x", c.n, i, c.w[i], want)
			}
		}
	}
}

// hannWindowsSHA freezes the windows; same procedure as detmathTablesSHA.
const hannWindowsSHA = "a7a22a37fafa31235be2586b7c8ce41c012f17568d9e5459769d574814da8d7a"

func TestHannWindowsChecksum(t *testing.T) {
	got := sha256Float64s(append(hannWindow1024[:], hannWindow256[:]...)...)
	if got != hannWindowsSHA {
		t.Fatalf("window tables changed: %s, frozen %s", got, hannWindowsSHA)
	}
}

// The next two functions are those of f32/realfft_inputs_test.go in
// github.com/tphakala/simd v1.20.0. TestGoRealFFTGoldenBits compares hashes
// over these signals with the ones simd publishes, so they must stay as they are.

// realFFTInput is one named test signal.
type realFFTInput struct {
	name string
	src  []float32
}

// realFFTInputs returns the signals that separate a transform with the documented
// operation order from one that is merely accurate. Random noise shows a fused or
// reordered product, but not a wrong sign of zero, an inexact zero twiddle or a scale
// factor applied in the wrong place; the sparse, constant, signed-zero, subnormal and
// near-overflow signals do. It needs nothing but the math package and draws from an
// integer generator, so the signals are the same on every architecture.
func realFFTInputs(n int) []realFFTInput {
	seed := uint64(n)
	next := func() uint64 { // splitmix64
		seed += 0x9E3779B97F4A7C15
		z := seed
		z = (z ^ z>>30) * 0xBF58476D1CE4E5B9
		z = (z ^ z>>27) * 0x94D049BB133111EB
		return z ^ z>>31
	}
	// pcm is a 16-bit sample as a multiple of 2^-15.
	pcm := func() float32 { return float32(int16(next())) / 32768 }
	fill := func(f func(i int) float32) []float32 {
		x := make([]float32, n)
		for i := range x {
			x[i] = f(i)
		}
		return x
	}
	sign := func(v float32) float32 { return math.Float32frombits(math.Float32bits(v) ^ uint32(next()>>63)<<31) }
	// sparse is silence with count samples given by f.
	sparse := func(count int, f func() float32) []float32 {
		x := make([]float32, n)
		for range count {
			x[next()%uint64(n)] = f()
		}
		return x
	}
	scaled := func(exp int) []float32 {
		return fill(func(int) float32 { return pcm() * float32(math.Ldexp(1, exp)) })
	}
	inf := float32(math.Inf(1))

	const signedZeroDraws = 160
	in := make([]realFFTInput, 0, signedZeroDraws+32)
	in = append(in, []realFFTInput{
		{"noise", fill(func(int) float32 { return pcm() })},
		{"sparse", sparse(3, pcm)},
		{"near silence", sparse(5, func() float32 { return sign(1.0 / 32768) })},
		{"constant", fill(func(int) float32 { return 0.7 })},
		{"alternating", fill(func(i int) float32 { return 0.7 - 1.4*float32(i&1) })},
		{"zeros", make([]float32, n)},
		{"negative zeros", fill(func(int) float32 { return -1 / inf })},
		{"mixed zeros", fill(func(int) float32 { return sign(0) })},
		{"subnormal", fill(func(int) float32 { return math.Float32frombits(uint32(next()) & 0x807FFFFF) })},
		{"tiny", scaled(-118)},
		{"huge 2^122", scaled(122)},
		{"huge 2^124", scaled(124)},
		{"one infinity", sparse(1, func() float32 { return -inf })},
		{"one NaN", sparse(1, func() float32 { return inf - inf })},
	}...)
	// Impulses at the first samples, inside the first half, at the middle and at the last sample.
	for _, at := range []int{0, 1, 2, 3, n / 16, n/16 + 1, n / 2, n - 1} {
		x := make([]float32, n)
		x[at] = sign(1)
		in = append(in, realFFTInput{"impulse", x})
	}
	// Zeros that are mostly negative. One draw in ten to fifty shows a term negated the
	// wrong way or a skipped product by the unit twiddle, so there are many.
	for range signedZeroDraws {
		in = append(in, realFFTInput{"mostly negative zeros", fill(func(int) float32 {
			if next()&7 == 0 {
				return 0
			}
			return -1 / inf
		})})
	}
	return in
}

// realFFTWindow is a parabola with exactly representable values, so that it does not
// depend on a library cosine.
func realFFTWindow(n int) []float32 {
	w := make([]float32, n)
	for i := range w {
		w[i] = float32(4*i*(n-i)) / float32(n*n)
	}
	return w
}

// TestGoRealFFTGoldenBits pins the pure-Go transform to the bits simd publishes
// for the operation order it documents (f32/realfft_test.go,
// TestRealFFT_GoldenBits), so also in the noasm build, which cannot compare it
// with simd itself. A different hash means that the transform is wrong, never
// that the value here needs an update.
func TestGoRealFFTGoldenBits(t *testing.T) {
	for n, want := range map[int]uint64{256: 0xe7293200eacfd6fb, 1024: 0x94db66f43bafbecf} {
		p := newGoRealFFT(n)
		h := fnv.New64a()
		for _, window := range [][]float32{unitWindow(n), realFFTWindow(n)} {
			for _, in := range realFFTInputs(n) {
				re, im := forward(p.Forward, in.src, window)
				for _, part := range [][]float32{re, im} {
					for _, v := range part {
						b := math.Float32bits(v)
						if math.IsNaN(float64(v)) {
							b = 0x7FC00000
						}
						_ = binary.Write(h, binary.LittleEndian, b)
					}
				}
			}
		}
		if got := h.Sum64(); got != want {
			t.Errorf("n=%d: hash %#x, want %#x", n, got, want)
		}
	}
}

func unitWindow(n int) []float32 {
	w := make([]float32, n)
	for i := range w {
		w[i] = 1
	}
	return w
}

// forward returns the n/2+1 bins transform computes for src, starting from
// NaN so that a bin it leaves out shows.
func forward(transform func(re, im, src, window []float32), src, window []float32) (re, im []float32) {
	bins := len(src)/2 + 1
	re, im = make([]float32, bins), make([]float32, bins)
	for i := range re {
		re[i], im[i] = float32(math.NaN()), float32(math.NaN())
	}
	transform(re, im, src, window)
	return re, im
}

// checkPsySpectrumParity requires the transform this build runs and the pure-Go
// form to return the same bits.
func checkPsySpectrumParity(t *testing.T, name string, src, window []float32) {
	t.Helper()
	n := len(src)
	gotRe, gotIm := forward(newRealFFT(n).Forward, src, window)
	wantRe, wantIm := forward(newGoRealFFT(n).Forward, src, window)
	for i := range wantRe {
		if !sameFloatBits(float64(gotRe[i]), float64(wantRe[i])) || !sameFloatBits(float64(gotIm[i]), float64(wantIm[i])) {
			t.Fatalf("n=%d %s bin %d = (%x, %x), pure Go (%x, %x)", n, name, i, gotRe[i], gotIm[i], wantRe[i], wantIm[i])
		}
	}
}

// TestPsySpectrumParity runs both forms under the model's own windows on the
// signals that tell a different operation order apart.
func TestPsySpectrumParity(t *testing.T) {
	for _, window := range [][]float32{psyWindow[:], psyWindowShort[:]} {
		for _, in := range realFFTInputs(len(window)) {
			checkPsySpectrumParity(t, in.name, in.src, window)
		}
	}
}

// FuzzPsySpectrumParity drives the samples beyond those: each byte pair of data
// is one 16-bit sample, scaled by a power of two, and the rest is silence.
func FuzzPsySpectrumParity(f *testing.F) {
	f.Add([]byte{0, 128, 255, 127, 1, 0}, int8(-15), false)
	f.Add([]byte{1, 0}, int8(-120), true)
	f.Fuzz(func(t *testing.T, data []byte, exp int8, short bool) {
		window := psyWindow[:]
		if short {
			window = psyWindowShort[:]
		}
		src := make([]float32, len(window))
		for i := range min(len(src), len(data)/2) {
			src[i] = float32(math.Ldexp(float64(int16(binary.LittleEndian.Uint16(data[2*i:]))), int(exp)))
		}
		checkPsySpectrumParity(t, "input", src, window)
	})
}

// definedSpectrum is the transform of pcm under the window hann, scaled by
// psyScale, written out in float64: real parts, then imaginary parts.
func definedSpectrum(pcm []float32, hann []float64) []float64 {
	n := len(hann)
	turn := make([]complex128, n)
	for i := range turn {
		turn[i] = cmplx.Exp(complex(0, -2*math.Pi*float64(i)/float64(n)))
	}
	bins := n/2 + 1
	out := make([]float64, 2*bins)
	for k := range bins {
		var sum complex128
		for i, w := range hann {
			sum += complex(float64(pcm[i])*w*psyScale, 0) * turn[k*i%n]
		}
		out[k], out[bins+k] = real(sum), imag(sum)
	}
	return out
}

// spectrumOf returns a row pair of the model as definedSpectrum does.
func spectrumOf(rows []float32) []float64 {
	row := len(rows) / 2
	bins := map[int]int{specLn: 513, specLnS: 129}[row]
	out := make([]float64, 0, 2*bins)
	for _, v := range append(rows[:bins:bins], rows[row:row+bins]...) {
		out = append(out, float64(v))
	}
	return out
}

// TestPsySpectrumMatchesDefinition compares the model's spectra with the
// definition of the transform: the long one of the whole window and the short
// ones of 256 samples from 64, 256 and 448 on. The mid and side spectra must be
// those of the mixed samples.
func TestPsySpectrumMatchesDefinition(t *testing.T) {
	seed := uint64(5)
	var pcm [4][1024]float32
	for i := range pcm[repL] {
		l, r := testsignal.LCGSigned(&seed), 0.3*testsignal.LCGSigned(&seed)
		pcm[repL][i], pcm[repR][i] = float32(l), float32(r)
		pcm[repM][i], pcm[repS][i] = float32((l+r)/math.Sqrt2), float32((l-r)/math.Sqrt2)
	}
	var p PsyModel
	p.Reset(0)
	for _, ch := range []int{repL, repR} {
		p.transform(ch, &pcm[ch])
		p.transformShort(ch, &pcm[ch])
	}
	p.midSide()
	p.midSideShort()
	for rep, name := range []string{"L", "R", "M", "S"} {
		requireSNR(t, name, spectrumOf(p.spectra[rep][:]), definedSpectrum(pcm[rep][:], hannWindow1024[:]), 120)
		for w := range 3 {
			requireSNR(t, name+" short", spectrumOf(p.spectraShort[rep][w][:]),
				definedSpectrum(pcm[rep][64+192*w:], hannWindow256[:]), 120)
		}
	}
}
