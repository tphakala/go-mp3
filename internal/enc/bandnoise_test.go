package enc

import (
	"math"
	"testing"

	"github.com/tphakala/go-mp3/internal/testsignal"
)

// checkBandNoise compares bandNoise with bandNoiseGo bit for bit on n lines
// from off, and with a plain sum in line order to within its rounding.
func checkBandNoise(t *testing.T, xr *[576]float64, ix *[576]int32, off, n int, inv float64) {
	t.Helper()
	x, q := xr[off:off+n], ix[off:off+n]
	got, want := bandNoise(x, q, inv), bandNoiseGo(x, q, inv)
	if !sameFloatBits(got, want) {
		t.Fatalf("off %d n %d inv %v: %v, reference %v", off, n, inv, got, want)
	}
	plain := 0.0
	for i := range x {
		d := math.Abs(x[i]) - float64(pow43[abs32(q[i])]*inv)
		plain += float64(d * d)
	}
	if math.Abs(got-plain) > 1e-12*plain {
		t.Fatalf("off %d n %d inv %v: %v, plain sum %v", off, n, inv, got, plain)
	}
}

// noiseInput draws a spectrum and unrelated quantized lines, up to maxQuant or a
// smaller bound, 40% of them zero.
func noiseInput(seed *uint64) (xr [576]float64, ix [576]int32) {
	shift := int(testsignal.LCG(seed) * 14)
	for i := range xr {
		xr[i] = testsignal.LCGSigned(seed) * 30000
		if testsignal.LCG(seed) < 0.6 { // four zeros in a row take the AVX2 and NEON kernels' other path
			ix[i] = int32(testsignal.LCGSigned(seed)*maxQuant) >> shift
		}
	}
	return xr, ix
}

func TestBandNoiseParity(t *testing.T) {
	seed := uint64(5)
	for n := range maxBandWidth + 1 {
		xr, ix := noiseInput(&seed)
		checkBandNoise(t, &xr, &ix, int(testsignal.LCG(&seed)*float64(577-n)), n, stepQ(int(testsignal.LCG(&seed)*300)-250))
	}
}

// TestBandNoiseBounds puts maxQuant in every place of a kernel's four lines and
// of the two after them, then magnitudes past it, which may panic but must not
// be looked up past the end of pow43. A short ix must panic.
func TestBandNoiseBounds(t *testing.T) {
	noise := func(n int, ix []int32) (sum float64, panicked bool) {
		defer func() { panicked = recover() != nil }()
		return bandNoise(make([]float64, n), ix, 1), false
	}
	want := float64(pow43[maxQuant] * pow43[maxQuant])
	for _, q := range []int32{maxQuant, -maxQuant, maxQuant + 1, -maxQuant - 1, math.MaxInt32, math.MinInt32} {
		for i := range 6 {
			ix := make([]int32, 6)
			ix[i] = q
			got, panicked := noise(6, ix)
			if panicked && abs32(q) == maxQuant || !panicked && got != want {
				t.Fatalf("line %d = %d: noise %v, panicked %v, want %v", i, q, got, panicked, want)
			}
		}
	}
	for _, n := range []int{5, 6} { // the reference takes the odd length
		if _, panicked := noise(n, make([]int32, 2, 6)); !panicked {
			t.Errorf("%d lines measured with 2 quantized lines", n)
		}
	}
}

func FuzzBandNoiseParity(f *testing.F) {
	f.Add(uint64(1), uint16(158), uint16(418), 0.5)
	f.Add(uint64(2), uint16(4), uint16(0), 1e-6)
	f.Fuzz(func(t *testing.T, seed uint64, n, off uint16, inv float64) {
		if !(inv > 0x1p-90 && inv < 0x1p20) {
			return
		}
		size := int(n) % (maxBandWidth + 1)
		xr, ix := noiseInput(&seed)
		checkBandNoise(t, &xr, &ix, int(off)%(577-size), size, inv)
	})
}
