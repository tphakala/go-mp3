package enc

import "math"

// This file holds the rate loop's line quantizer. The rule it computes is the
// one quantizeBandGo states: ix = trunc((|x| * 2^(q/4))^(3/4) + quantRounding),
// clamped to maxQuant, with the exponent q = quantGainBase - gg + extra. Since
//
//	(|x| * 2^(q/4))^(3/4) = |x|^(3/4) * 2^(3*extra/16) * 2^(3*(quantGainBase-gg)/16)
//
// the power is taken once per line and spectrum (quantCache.reset), the band's
// amplification is multiplied in when it changes (quantCache.setAmp), and a
// gain is one more product, the same for all 576 lines. That product runs in
// float32. Its error is far below one quantizer step but not zero, so the rule
// tests how close it came to a rounding boundary and reports the lines it
// cannot decide; the caller quantizes those with quantizeBandGo in float64. The
// result is therefore quantizeBandGo's on every line.
//
// Why a line that is not reported is right. Let u = 2^-24, V the real value of
// the power above and N the float64 value quantizeBandGo truncates, which is
// V + quantRounding to within 5*2^-53*(V+1), far less than the slack below.
//
//  1. The product p with gainStepHi. float32(|x|), the two square roots and the
//     product in absPow34 add 0.75u, 0.5u, u and 0.5u of relative error, ampStep
//     and its product u each, the gain step's rounding and its product u each:
//     6.75u. The step is widened by 9u, so V*(1+2.2u) <= p <= V*(1+15.8u).
//  2. The sum s = p + quantHi, rounded by at most u*|s|. quantHi is 0.26u above
//     quantRounding - 0.5, so N - 0.5 < s <= N - 0.5 + 16.9u*V + 0.4u.
//  3. n is s rounded to nearest, so N < s + 0.5 <= n + 1. N is not negative, so
//     n = 0 is right.
//  4. For n >= 1 a line that is not reported has s*(1-32u) >= n - 0.5 up to the
//     two roundings of the test, u*s and 0.5u: s >= n - 0.5 + 31u*s - 0.5u. By
//     step 2, N - 0.5 >= n - 0.5 + 31u*s - 16.9u*V - 0.9u. Here s >= 0.5 and
//     V < s + 0.1, so the last three terms sum to more than 0, and n <= N < n+1.
//  5. Where quantTop cuts s, N is above maxQuant and quantizeBandGo clamps too.
//  6. Where the product in absPow34 underflows, |x| < 2^-84 and V < 0.5 at every
//     exponent the encoder forms: N < 1 and n = 0.
//
// TestQuantLinesExact walks the boundaries.
const (
	// quantHi and quantLo sit 0.26u above and 0.49u below quantRounding - 0.5.
	quantHi float32 = -0x1.837b46p-4
	quantLo float32 = -0x1.837b52p-4

	// quantTop clamps the sum so that everything from maxQuant up rounds to
	// maxQuant and is far from a boundary.
	quantTop float32 = maxQuant + 0.25

	// quantKeep is the 1-32u of the test in step 4.
	quantKeep float32 = 1 - 0x1p-19

	// roundBase rounds a value in [-0.25, 2^23) to the nearest integer, ties to
	// even, when added to it: float32 has no fraction bits left at 2^23, and the
	// integer is then in the low bits. No sum here is below quantLo.
	roundBase float32 = 0x1p23

	// stepMargin is the 9u by which the gain steps are widened.
	stepMargin = 9 * 0x1p-24
)

// pow2Sixteenth returns 2^(n/16) to within a unit in the last place. The two
// square roots are correctly rounded and Ldexp is exact, so it is the same on
// every architecture.
func pow2Sixteenth(n int) float64 {
	return math.Ldexp(math.Sqrt(math.Sqrt(stepQ(n&15))), n>>4)
}

var (
	// ampStep[e] is 2^(3e/16), what e quarter-steps of amplification multiply
	// the 3/4 power of a line by.
	ampStep = func() (t [maxExtraQuarters + 1]float32) {
		for e := range t {
			t[e] = float32(pow2Sixteenth(3 * e))
		}
		return t
	}()

	// gainStepHi[gg] and gainStepLo[gg] are 2^(3*(quantGainBase-gg)/16), a hair
	// too large for quantizeLines and a hair too small for pairBound.
	gainStepHi, gainStepLo = func() (hi, lo [256]float32) {
		for gg := range hi {
			s := pow2Sixteenth(3 * (quantGainBase - gg))
			hi[gg], lo[gg] = float32(s*(1+stepMargin)), float32(s*(1-stepMargin))
		}
		return hi, lo
	}()

	// expStepHi[k] is gainStepHi for the exponent q = k + qMin, for a band
	// quantized from unamplified lines (quantCache.bandNoiseAt).
	expStepHi = func() (t [qSpan]float32) {
		for k := range t {
			t[k] = float32(pow2Sixteenth(3*(k+qMin)) * (1 + stepMargin))
		}
		return t
	}()
)

// quantizeLinesGo quantizes the scaled lines y at step into dst, with the signs
// of sgn, and reports whether some line lies too close to a rounding boundary
// for float32 to decide; dst is then not to be used (see the comment above).
// It is the reference the kernels are checked against and the code the other
// builds run. len(dst) is even and y and sgn are at least as long.
func quantizeLinesGo(dst []int32, y, sgn []float32, step float32) (unsure bool) {
	y, sgn = y[:len(dst)], sgn[:len(dst)]
	for i := range dst {
		s := min(float32(y[i]*step)+quantHi, quantTop)
		t := float32(s + roundBase)
		if float32(s*quantKeep)-float32(t-roundBase) < -0.5 {
			unsure = true
		}
		n := int32(math.Float32bits(t) & (1<<23 - 1))
		m := int32(math.Float32bits(sgn[i])) >> 31
		dst[i] = (n ^ m) - m
	}
	return unsure
}
