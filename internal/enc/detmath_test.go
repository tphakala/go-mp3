package enc

import (
	"math"
	"math/big"
	"testing"

	"github.com/tphakala/go-mp3/internal/testsignal"
)

// bigLn2 recomputes ln 2 exactly as the offline table generator does: the
// exact rational partial sum of ln 2 = sum_{k>=1} 1/(k*2^k) (the Mercator
// series -ln(1-x) at x = 1/2) truncated at k = 250 (tail < 2^-250, far
// below the 200-bit working precision), rounded to a 200-bit big.Float.
// math/big arithmetic is platform-independent, so this recomputation is
// bit-exact against the generated literals on every architecture; the
// table tests below are exact equality checks, not tolerance checks.
func bigLn2() *big.Float {
	acc := new(big.Rat)
	pow := new(big.Rat).SetInt64(1)
	two := new(big.Rat).SetInt64(2)
	term := new(big.Rat)
	for k := int64(1); k <= 250; k++ {
		pow.Quo(pow, two)
		term.SetInt64(k)
		term.Inv(term)
		term.Mul(term, pow)
		acc.Add(acc, term)
	}
	return new(big.Float).SetPrec(200).SetRat(acc)
}

func TestPexp2PolyKnownAnswer(t *testing.T) {
	if len(pexp2Poly) != 15 {
		t.Fatalf("pexp2Poly has %d entries, want 15", len(pexp2Poly))
	}
	ln2 := bigLn2()
	c := new(big.Float).SetPrec(200).SetInt64(1)
	for k, got := range pexp2Poly {
		if k > 0 {
			c.Mul(c, ln2)
			c.Quo(c, new(big.Float).SetPrec(200).SetInt64(int64(k)))
		}
		want, _ := c.Float64()
		if math.Float64bits(got) != math.Float64bits(want) {
			t.Errorf("pexp2Poly[%d] = %x, want %x (nearest float64 of ln2^%d/%d!)",
				k, got, want, k, k)
		}
	}
}

func TestSqrtHalfKnownAnswer(t *testing.T) {
	// math.Sqrt is IEEE-754 correctly rounded, hence exact cross-arch:
	// bit equality is a valid assertion.
	if math.Float64bits(sqrtHalf) != math.Float64bits(math.Sqrt(0.5)) {
		t.Errorf("sqrtHalf = %x, want math.Sqrt(0.5) = %x", sqrtHalf, math.Sqrt(0.5))
	}
}

// detmathTablesSHA freezes the detmath table constants. Freeze procedure:
// with the constant empty, the test fails and prints the measured digest;
// paste it here in the same commit. Any later change to any table value
// fails this test on both CI architectures.
const detmathTablesSHA = "e6aa3506e8e015f1e2315e9e4a2f4073ecb98f9be880bc5727cf1435680c586d" // FROZEN in Task 1 Step 4

func TestDetmathTablesChecksum(t *testing.T) {
	vs := make([]float64, 0, len(pexp2Poly)+1)
	vs = append(vs, pexp2Poly[:]...)
	vs = append(vs, sqrtHalf)
	got := sha256Float64s(vs...)
	if detmathTablesSHA == "" {
		t.Fatalf("FREEZE ME: const detmathTablesSHA = %q", got)
	}
	if got != detmathTablesSHA {
		t.Fatalf("detmath tables changed: sha256 = %s, frozen %s", got, detmathTablesSHA)
	}
}

// ulpSteps returns the number of math.Nextafter steps from a to b, capped
// at limit+1. A wider-cap sibling of ulpDistance (filterbank_test.go, cap
// 4) for the transcendental KATs, whose bounds must absorb the reference
// function's own per-architecture variation.
func ulpSteps(a, b float64, limit int) int {
	if a == b {
		return 0
	}
	for steps := 1; steps <= limit; steps++ {
		a = math.Nextafter(a, b)
		if a == b {
			return steps
		}
	}
	return limit + 1
}

func TestPexp2SpecialCases(t *testing.T) {
	if v := pexp2(math.NaN()); !math.IsNaN(v) {
		t.Errorf("pexp2(NaN) = %v, want NaN", v)
	}
	if v := pexp2(math.Inf(1)); !math.IsInf(v, 1) {
		t.Errorf("pexp2(+Inf) = %v, want +Inf", v)
	}
	if v := pexp2(math.Inf(-1)); v != 0 {
		t.Errorf("pexp2(-Inf) = %v, want 0", v)
	}
	if v := pexp2(1100); !math.IsInf(v, 1) {
		t.Errorf("pexp2(1100) = %v, want +Inf", v)
	}
	if v := pexp2(1024); !math.IsInf(v, 1) {
		// k = 1024, P(0) = 1 exactly, Ldexp(1, 1024) overflows to +Inf.
		t.Errorf("pexp2(1024) = %v, want +Inf", v)
	}
	if v := pexp2(-1075); v != 0 {
		// Ldexp(1, -1075) = 2^-1075 is exactly half the smallest subnormal:
		// rounds to 0 (ties to even).
		t.Errorf("pexp2(-1075) = %v, want 0", v)
	}
	if v := pexp2(0); v != 1 {
		t.Errorf("pexp2(0) = %v, want exactly 1", v)
	}
}

func TestPexp2IntegerExact(t *testing.T) {
	// f = 0 makes the Horner chain collapse to pexp2Poly[0] = 1 exactly,
	// and Ldexp(1, k) is exact: every integer power of two is exact. The
	// reference is math.Ldexp(1, k), exact by construction (no stdlib
	// accuracy assumption).
	for k := -1074; k <= 1023; k++ {
		got, want := pexp2(float64(k)), math.Ldexp(1, k)
		if got != want {
			t.Fatalf("pexp2(%d) = %v, want exactly %v", k, got, want)
		}
	}
}

// pexp2KATMaxULP bounds the pexp2-vs-math.Exp2 distance. Measured 1 ulp at plan
// time on linux/amd64 go1.26.5; the bound is 4, NOT tightened to the local
// measurement, because math.Exp2's error varies per architecture and this test
// must pass on both CI legs against the same bit-identical pexp2.
const pexp2KATMaxULP = 4

func TestPexp2MatchesMathExp2(t *testing.T) {
	check := func(x float64) {
		t.Helper()
		got, want := pexp2(x), math.Exp2(x)
		if u := ulpSteps(got, want, pexp2KATMaxULP); u > pexp2KATMaxULP {
			t.Fatalf("pexp2(%v) = %v, math.Exp2 = %v: > %d ulp apart",
				x, got, want, pexp2KATMaxULP)
		}
	}
	seed := uint64(3)
	for range 300000 {
		check(testsignal.LCG(&seed)*2110 - 1080) // [-1080, 1030)
	}
	for i := -100000; i <= 100000; i++ {
		check(float64(i) * 1e-8) // dense near 0
	}
	for k := -1074; k <= 1023; k++ {
		check(float64(k) + 0.5) // every half-integer (the |f| = 0.5 extreme)
	}
	for _, x := range []float64{-1074.9, -1074.5, -1022.3, 1023.9, -0.5, 0.5} {
		check(x)
	}
}

func TestPexp2MonotoneSpot(t *testing.T) {
	seed := uint64(13)
	for range 50000 {
		x := testsignal.LCG(&seed)*2000 - 1000
		if pexp2(x+1e-9) < pexp2(x) {
			t.Fatalf("pexp2 not monotone at x = %v", x)
		}
	}
}

// pexp2GoldenSHA freezes pexp2's output bits over a fixed input vector; the
// amd64+arm64 CI matrix turns this into the cross-arch determinism gate.
// A mismatch between architectures is ALWAYS a code bug (FMA leak or
// nondeterminism), never something to fix by re-freezing.
const pexp2GoldenSHA = "c7186a45ea0de70fe3f425b8cd0cace886c9a60edcd6d442606ef7bcbe938489" // FROZEN in Task 3 Step 4

func TestPexp2Golden(t *testing.T) {
	seed := uint64(99)
	out := make([]float64, 0, 4096)
	for range 4096 {
		// float64(...) around the product is load-bearing: 2110 is not a
		// power of two, so LCG*2110 rounds, and a bare LCG*2110 - 1080 fuses
		// into a single FMSUB on arm64 (no FMA under GOAMD64=v1 on amd64).
		// That fused input diverges from the amd64 input for ~half the sweep
		// and is what made this golden mismatch cross-arch; pexp2 itself is
		// bit-identical on both arches for identical inputs (including the
		// full subnormal/underflow tail). Blocking the fusion here restores
		// a cross-arch-identical input, so the frozen digest holds on both.
		out = append(out, pexp2(float64(testsignal.LCG(&seed)*2110)-1080))
	}
	got := sha256Float64s(out...)
	if pexp2GoldenSHA == "" {
		t.Fatalf("FREEZE ME: const pexp2GoldenSHA = %q", got)
	}
	if got != pexp2GoldenSHA {
		t.Fatalf("pexp2 output changed: sha256 = %s, frozen %s", got, pexp2GoldenSHA)
	}
}

func TestDetmathAllocs(t *testing.T) {
	if n := testing.AllocsPerRun(100, func() {
		_ = pexp2(-4.2)
	}); n != 0 {
		t.Fatalf("pexp2 allocates: %v allocs per run, want 0", n)
	}
}

func BenchmarkPexp2(b *testing.B) {
	x := 0.123456789
	for b.Loop() {
		x = math.Mod(pexp2(x), 1) // stays in [0, 1)
	}
}

// TestPlog2 bounds plog2's error against the standard library and requires powers of two
// to come out exact.
func TestPlog2(t *testing.T) {
	seed := uint64(5)
	for range 100_000 {
		x := math.Ldexp(1+testsignal.LCG(&seed), int(testsignal.LCG(&seed)*400)-200)
		if got, want := plog2(x), math.Log2(x); math.Abs(got-want) > 1e-7 {
			t.Fatalf("plog2(%v) = %v, want %v", x, got, want)
		}
	}
	for e := -1022; e < 1024; e++ {
		if got := plog2(math.Ldexp(1, e)); got != float64(e) {
			t.Fatalf("plog2(2^%d) = %v", e, got)
		}
	}
}
