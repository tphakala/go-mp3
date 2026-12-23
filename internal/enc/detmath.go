package enc

import "math"

// This file is the deterministic math kit: the only transcendental
// functions the encode path may use. pexp2 and plog2 are built from IEEE-754
// + and * (every product feeding a + wrapped in float64() to block FMA fusion),
// the exact operations Ldexp, Frexp and Floor, and the fixed-order polynomial tables
// in detmathtables.go, so their results are bit-identical on every architecture.
// math.Log/Exp/Exp2/Pow and friends are NOT cross-arch bit-portable and are
// banned from internal/enc production code by the EncNoLibmTranscendentals
// ruleguard rule (rules/detmath.go); tests use them as references with stated
// tolerances.
//
// Accuracy, measured against the stdlib at plan time (linux/amd64,
// go1.26.5): pexp2 within 1 ulp of math.Exp2, exact on every integer input.
// The KAT bounds in detmath_test.go carry headroom over this measurement
// because the stdlib reference varies per architecture; pexp2 itself does not.

// pexp2 returns 2**x, bit-identically across architectures.
//
// Reduction: k is the nearest integer to x (math.Floor is exact), so
// |f| = |x - k| <= 1/2. The subtraction is exact away from the
// round-half-to-even ties (e.g. x = 1/2 - 2^-54, where x + 1/2 rounds up
// across a binade); at a tie it rounds to a value still within |f| <= 1/2,
// which the Taylor series handles the same. Then 2^f = P(f), the series in
// pexp2Poly evaluated in fixed Horner order, and Ldexp(P(f), k) applies
// the exact power-of-two scale, correctly rounding into subnormals and
// to 0/+Inf at the extremes.
//
// Special cases:
//
//	pexp2(NaN) = NaN; pexp2(x >= 1100) = +Inf; pexp2(x <= -1100) = 0
//
// (which covers +-Inf). The +-1100 guards also keep the int conversion of
// k in range: converting an out-of-range float64 to int is
// implementation-defined and differs between amd64 and arm64, the same
// hazard quantizeBandGo documents.
func pexp2(x float64) float64 {
	switch {
	case math.IsNaN(x):
		return math.NaN()
	case x >= 1100:
		return math.Inf(1)
	case x <= -1100:
		return 0
	}

	k := int(math.Floor(x + 0.5)) // nearest integer to x
	f := x - float64(k)           // |f| <= 1/2 (exact off the round-to-even ties)
	p := pexp2Poly[len(pexp2Poly)-1]
	for i := len(pexp2Poly) - 2; i >= 0; i-- {
		p = float64(p*f) + pexp2Poly[i]
	}
	return math.Ldexp(p, k)
}

// plog2 returns log2(x) for a positive, finite x to within 1e-7, bit-identically
// across architectures and exactly for a power of two. The allocator turns
// logarithms into quarter-steps of the quantizer, so more digits would buy nothing.
//
// Reduction: x = 2^e (1+y) with y in [0, 1), and log2(1+y) = y P(y), plog2Poly in
// fixed Horner order.
func plog2(x float64) float64 {
	f, e := math.Frexp(x)
	y := float64(2*f) - 1
	p := plog2Poly[len(plog2Poly)-1]
	for i := len(plog2Poly) - 2; i >= 0; i-- {
		p = float64(p*y) + plog2Poly[i]
	}
	return float64(e-1) + float64(p*y)
}
