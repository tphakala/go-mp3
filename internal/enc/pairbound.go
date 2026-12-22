package enc

import "math"

// pairBoundUnit is what one bit counts in the pair bound.
const pairBoundUnit = 8

// The pair bound's tables, in eighths of a bit. A pair of magnitudes (x, y) is
// charged pairSmall[min(x,3)<<2 | min(y,3)] plus lineCost of each, and
// TestPairBoundTables checks over every pair that this is at most what the pair
// costs in any region and that it never falls as a magnitude grows. Any values
// with those two properties give the same output; these were fitted to stay
// close to the pairs' cheapest costs on coded spectra (a linear program over
// the pairs' frequencies) while keeping every lookup in 16 entries, which one byte
// shuffle reads.
var (
	pairSmall = [16]uint8{0, 24, 40, 56, 24, 32, 48, 56, 40, 48, 56, 64, 56, 56, 64, 64}
	pairExtra = [16]uint8{0, 0, 0, 0, 8, 8, 8, 12, 12, 16, 16, 16, 16, 16, 16, 16}

	// The linbits of an escape by h = (m-15)>>4: pairEscLo by the low four bits
	// of h, pairEscHi by the next four, the larger of the two counts.
	pairEscLo = [16]uint8{0, 16, 24, 24, 32, 32, 32, 32, 40, 40, 40, 40, 40, 40, 40, 40}
	pairEscHi = [16]uint8{0, 48, 64, 64, 64, 64, 64, 64, 80, 80, 80, 80, 80, 80, 80, 80}
)

// lineCost is what a magnitude adds to its pair's charge in pairSmall.
func lineCost(m int32) int {
	c := int(pairExtra[min(m, 15)])
	if m > 30 {
		h := min((m-escMaxDirect)>>4, 255)
		c += int(max(pairEscLo[h&15], pairEscHi[h>>4]))
	}
	return c
}

// pairCharge is what the bound counts for a pair with the magnitudes x and y.
func pairCharge(x, y int32) int {
	return int(pairSmall[min(x, 3)<<2|min(y, 3)]) + lineCost(x) + lineCost(y)
}

// boundMag returns a magnitude that is at most the quantizer's for a line
// whose product with gainStepLo is p, and never rises as p falls. By the error
// count in quantlines.go p is at most V*(1-2.2u) and quantLo is 0.49u low, more
// than the u*|sum| that rounding the sum can add.
func boundMag(p float32) int32 {
	return int32(math.Float32bits(float32(float32(p+quantLo)+roundBase)) & (1<<23 - 1))
}

// pairDirect[x<<4 | y] is the whole charge of a pair with both magnitudes below
// 16, which is nearly every pair: pairBoundGo reads it in one load.
var pairDirect = func() (t [256]uint8) {
	for i := range t {
		t[i] = uint8(pairCharge(int32(i>>4), int32(i&15)))
	}
	return t
}()

// pairBoundGo returns a lower bound, in eighths of a bit, on the part3 bits of
// the lines y quantized at a gain whose gainStepLo is step. It never increases
// with the gain, so a search on it finds the first gain that could fit
// (loopSpectrum.firstAdmissibleGain), and it needs no exactness check because
// boundMag only errs downward. It is the reference for the kernels and the code
// the other builds run. Every product must lie in [0, 2^15), which holds for a
// finite spectrum at every gain below 255 from loopSpectrum.minGain up.
func pairBoundGo(y *[576]float32, step float32) int {
	sum := 0
	for p := 0; p < len(y); p += 2 {
		a, b := boundMag(float32(y[p]*step)), boundMag(float32(y[p+1]*step))
		if a|b < 16 {
			sum += int(pairDirect[uint8(a<<4|b)])
			continue
		}
		sum += pairCharge(a, b)
	}
	return sum
}
