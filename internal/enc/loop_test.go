package enc

import (
	"testing"

	"github.com/tphakala/go-mp3/internal/testsignal"
)

// longPatience is a patience as long as the loop. At loopPatience no
// amplification follows a rollback, so the batch sizing, the steps taken from
// a recalled pass and the recode of an accepted recalled pass need a longer
// patience to be reached.
const longPatience = outerLoopMaxIters

func outerRun(t *testing.T, xr *[576]float64, xmin *[39]float64, budget int) (gc *granuleCoding, iters int) {
	t.Helper()
	var g, best granuleCoding
	iters = outerLoop(xr, xmin, budget, &layoutLong[0], &g, &best, new(quantCache), nil, loopPatience)
	return &g, iters
}

func TestOuterLoopAmplifiesViolator(t *testing.T) {
	// A violating band with real headroom: a much louder, non-amplified
	// anchor band (band 0) pins minGlobalGain (see loop.go's outerLoop doc
	// comment on the futility check), leaving the quieter target band (3)
	// genuine slack, so amplifying it can actually reduce its own noise.
	//
	// The original version of this test made band 3 the ONLY nonzero band
	// in the spectrum, which unavoidably makes it the band that pins
	// minGlobalGain: amplifying the band that pins minGlobalGain is
	// provably self-cancelling (the amplification and minGlobalGain's
	// compensating rise exactly cancel; confirmed bit-for-bit, see
	// task-4-report.md), for any amplitude or seed, so that construction
	// could never pass under correct minGlobalGain/codeGranule behavior.
	// This construction is the fix (a band with real slack), not a
	// weakening, of that original test.
	var xr [576]float64
	seed := uint64(43)
	lay := &layoutLong[0]
	for i := range lay.width[0] {
		xr[i] = (testsignal.LCG(&seed) - 0.5) * 30000 // anchor band
	}
	lo3 := lay.width[0] + lay.width[1] + lay.width[2]
	for i := range lay.width[3] {
		xr[lo3+i] = (testsignal.LCG(&seed) - 0.5) * 100 // the target band
	}
	var xmin [39]float64
	for s := range 22 {
		xmin[s] = 1e12 // irrelevant bands, including the anchor: trivially satisfied
	}
	xmin[3] = 1e-6 // the target band: strict demand

	// Baseline noise at scf=0, so "amplified" is checked against a real
	// improvement, not just a nonzero scf.
	var zeroGC granuleCoding
	idx, part2, ok := chooseScalefacCompress(&zeroGC.sf, 0, lay)
	if !ok {
		t.Fatal("baseline chooseScalefacCompress failed")
	}
	codeGranuleFresh(&xr, 3500-part2, lay, &zeroGC)
	zeroGC.scfCompress, zeroGC.part2Bits = idx, part2
	var baseline [39]float64
	noiseGranule(&xr, &zeroGC.ix, zeroGC.globalGain, &zeroGC.sf, lay, &baseline)

	gc, _ := outerRun(t, &xr, &xmin, 3500)
	if gc.sf.scf[3] == 0 {
		t.Fatal("violating band 3 was never amplified")
	}
	var noise [39]float64
	noiseGranule(&xr, &gc.ix, gc.globalGain, &gc.sf, lay, &noise)
	if !(noise[3] < baseline[3]) {
		t.Fatalf("band 3 noise did not improve: got %g, scf=0 baseline %g", noise[3], baseline[3])
	}
	// The loop amplifies only violating bands: band 3 is the ONLY violator,
	// so every other band must finish at exactly zero; a band amplified
	// without violating would indict the worstViolators selection.
	for s := range 21 {
		if s != 3 && gc.sf.scf[s] != 0 {
			t.Errorf("band %d amplified without violating", s)
		}
	}
}

func TestOuterLoopDeterministicAndBounded(t *testing.T) {
	// Same input twice: bit-identical result. Adversarial xmin (all zero,
	// unmeetable): terminates within the cap and returns a valid coding.
	var xr [576]float64
	seed := uint64(47)
	for i := range xr {
		xr[i] = (testsignal.LCG(&seed) - 0.5) * 1e4
	}
	var xminZero [39]float64
	a, itersA := outerRun(t, &xr, &xminZero, 1500)
	b, itersB := outerRun(t, &xr, &xminZero, 1500)
	if a.sf != b.sf || a.globalGain != b.globalGain || a.ix != b.ix ||
		a.part23Length != b.part23Length || itersA != itersB {
		t.Fatal("outer loop not deterministic")
	}
	if a.part23Length > 1500 {
		t.Fatalf("part23 %d exceeds budget under unmeetable xmin", a.part23Length)
	}
}

// TestOuterLoopProgressGuard is the convergence case for the strict progress
// guard (design decision 6): violations confined to the upper bands, xmin
// unmeetable everywhere. Once the bands cap, scalefac_scale escalates and the
// bands re-cap, an iteration that changes no bandExtraQuarters entry must
// break IMMEDIATELY rather than spinning on. At loopPatience the patience stop
// ends this input first (4 iterations with or without the guard), so the test
// runs at longPatience, where the input takes 8 iterations with the guard and
// 18 without it (measured).
func TestOuterLoopProgressGuard(t *testing.T) {
	var xr [576]float64
	seed := uint64(59)
	lo := 0
	for s := range 11 {
		lo += layoutLong[0].width[s]
	}
	for i := lo; i < 576; i++ {
		xr[i] = (testsignal.LCG(&seed) - 0.5) * 9000
	}
	var xminZero [39]float64 // unmeetable everywhere
	var gc, best granuleCoding
	iters := outerLoop(&xr, &xminZero, 3500, &layoutLong[0], &gc, &best, new(quantCache), nil, longPatience)
	if iters > 12 {
		t.Errorf("iters = %d, want at most 12: the progress guard did not end the loop", iters)
	}
	if gc.part23Length > 3500 {
		t.Fatalf("invalid coding returned: part23 %d over budget", gc.part23Length)
	}
}

func TestOuterLoopPreflagReexpression(t *testing.T) {
	// An anchor band (0) pins minGlobalGain and gives bands 11..20 genuine
	// slack (the construction TestOuterLoopAmplifiesViolator verifies), so the
	// loop can drive all ten of them past their own pretabLong threshold. Seed
	// 18 with a demand of 0.03 of the scf=0 noise reaches preflag in 4
	// iterations at loopPatience; it was the only input of 4800 scanned (seeds
	// 1..200, amplitudes 1000, 300 and 3000, with and without the anchor,
	// demands 0.1, 0.03, 0.01 and 0.003) that reaches preflag at that
	// patience. A change to the amplification rule needs it found again the
	// same way.
	var xr [576]float64
	lay := &layoutLong[0]
	for i := range lay.width[0] {
		xr[i] = 30000 // anchor band
	}
	seed := uint64(18)
	lo := 0
	for s := range 11 {
		lo += lay.width[s]
	}
	hi := lo
	for s := 11; s < 21; s++ {
		hi += lay.width[s]
	}
	for i := lo; i < hi; i++ {
		xr[i] = (testsignal.LCG(&seed) - 0.5) * 1000
	}

	// Baseline at scf=0, to calibrate an achievable demand on bands 11..20.
	var zeroGC granuleCoding
	idx, part2, ok := chooseScalefacCompress(&zeroGC.sf, 0, lay)
	if !ok {
		t.Fatal("baseline chooseScalefacCompress failed")
	}
	codeGranuleFresh(&xr, 3500-part2, lay, &zeroGC)
	zeroGC.scfCompress, zeroGC.part2Bits = idx, part2
	var baseline [39]float64
	noiseGranule(&xr, &zeroGC.ix, zeroGC.globalGain, &zeroGC.sf, lay, &baseline)

	var xmin [39]float64
	for s := range 22 {
		xmin[s] = 1e12 // untargeted bands, including the anchor: trivially satisfied
	}
	for s := 11; s < 21; s++ {
		xmin[s] = baseline[s] * 0.03 // demand a measured, real reduction
	}

	gc, iters := outerRun(t, &xr, &xmin, 3500)
	if iters >= outerLoopMaxIters {
		t.Fatalf("loop ran to the cap (%d iters): input no longer reaches preflag cleanly", iters)
	}
	if gc.sf.preflag != 1 {
		t.Fatalf("preflag not reached (preflag=%d): strengthen the input", gc.sf.preflag)
	}
	for s := 11; s < 21; s++ {
		if gc.sf.scf[s] < 0 {
			t.Fatalf("band %d under-amplified after re-expression (scf=%d)", s, gc.sf.scf[s])
		}
	}

	// The re-expression must be a PURE re-expression: preflag=1 plus the
	// reduced scf must produce the exact same per-band amplification
	// (bandExtraQuarters) as preflag=0 with pretabLong added back onto scf,
	// bit-for-bit (design decision 4). This is the "effective amplification
	// unchanged" property the review confirmed holds mathematically; this
	// check exercises it concretely against the loop's actual output.
	counterfactual := gc.sf
	counterfactual.preflag = 0
	for s := 11; s < 21; s++ {
		counterfactual.scf[s] += pretabLong[s]
	}
	for s := 11; s < 21; s++ {
		got := gc.sf.bandExtraQuarters(s, lay)
		want := counterfactual.bandExtraQuarters(s, lay)
		if got != want {
			t.Errorf("band %d: preflag re-expression changed effective amplification: got %d, want %d (pre-re-expression equivalent)", s, got, want)
		}
	}
}

// TestOuterLoopAllocs pins the outer loop to zero heap allocations per call:
// gc and best are caller-preallocated scratch, and every loop-local (extra,
// noise, prevExtra, etc.) is a fixed-size array or scalar that never escapes,
// matching the rest of the package's zero-alloc discipline (alloc_test.go's
// TestEncodeSteadyStateAllocs).
func TestOuterLoopAllocs(t *testing.T) {
	// A moderately loud, easily-satisfied spectrum: the loop converges in a
	// handful of iterations (not the cap), so 20 measured runs stay fast; the
	// zero-alloc property does not depend on how many iterations run.
	var xr [576]float64
	seed := uint64(71)
	for i := range xr {
		xr[i] = (testsignal.LCG(&seed) - 0.5) * 2000
	}
	var xmin [39]float64
	for s := range 22 {
		xmin[s] = 1e6
	}
	lay := &layoutLong[0]
	var gc, best granuleCoding
	qc, memo := new(quantCache), new(codingMemo)
	outerLoop(&xr, &xmin, 1500, lay, &gc, &best, qc, memo, loopPatience) // warmup

	n := testing.AllocsPerRun(20, func() {
		outerLoop(&xr, &xmin, 1500, lay, &gc, &best, qc, memo, loopPatience)
	})
	if n != 0 {
		t.Fatalf("the loop allocates: %v allocs per run, want 0", n)
	}

	// The memo's paths: a granule that revisits scalefactor states and codes
	// one of them again, which the loop reaches only at a longer patience
	// than loopPatience.
	var c memoCase
	for _, seed := range memoRecodeSeeds {
		c = memoCapCase(seed)
		outerLoop(&c.xr, &c.xmin, c.budget, c.lay, &gc, &best, qc, memo, longPatience)
		if memo.codings != memo.n {
			break
		}
	}
	if memo.codings == memo.n {
		t.Fatal("test setup: no cap case codes a memoized state again")
	}
	n = testing.AllocsPerRun(20, func() {
		outerLoop(&c.xr, &c.xmin, c.budget, c.lay, &gc, &best, qc, memo, longPatience)
	})
	if n != 0 {
		t.Fatalf("the loop allocates on the memo paths: %v allocs per run, want 0", n)
	}
}

// TestOuterLoopShortSubblockGain unit-tests escalateSubblockGain (design
// decision 7), the pure step amplifyBatch's subblock_gain rung takes once a
// short granule's batch band sits at its scf cap with scalefacScale already
// 1: raises that band's window subblock_gain by one unit and gives back
// exactly 2 scf units (8/(2*(1+1))) from every scf-bearing band sharing the
// window, floored at 0. Tested directly since reaching this exact state
// through a full outerLoop run, starting from its always-zero initial
// scfState, is not a clean way to pin the arithmetic deterministically.
func TestOuterLoopShortSubblockGain(t *testing.T) {
	lay := &layoutShort[0]
	const w = 10 // sfb 3, window 1 (3*3+1 = 10)
	if lay.win[w] != 1 {
		t.Fatalf("test setup: layoutShort[0].win[%d] = %d, want 1", w, lay.win[w])
	}

	var sf scfState
	sf.scalefacScale = 1
	sf.subblockGain[1] = 3
	for b := range lay.nScf {
		if lay.win[b] != 1 {
			continue
		}
		sf.scf[b] = 5
	}
	sf.scf[w] = 1 // this band floors at 0 after the give-back of 2

	escalateSubblockGain(&sf, lay, w)

	if sf.subblockGain[1] != 4 {
		t.Fatalf("subblockGain[1] = %d, want 4 (raised by one unit)", sf.subblockGain[1])
	}
	for b := range lay.nScf {
		if lay.win[b] != 1 {
			if sf.scf[b] != 0 {
				t.Errorf("band %d (other window): scf = %d, want untouched 0", b, sf.scf[b])
			}
			continue
		}
		want := 3 // 5 - 2
		if b == w {
			want = 0 // 1 - 2, floored at 0
		}
		if sf.scf[b] != want {
			t.Errorf("band %d: scf = %d, want %d (give-back of 2 at scalefacScale 1)", b, sf.scf[b], want)
		}
	}

	// Deterministic: an independent run from the identical starting state
	// reproduces the exact same result.
	var sf2 scfState
	sf2.scalefacScale = 1
	sf2.subblockGain[1] = 3
	for b := range lay.nScf {
		if lay.win[b] != 1 {
			continue
		}
		sf2.scf[b] = 5
	}
	sf2.scf[w] = 1
	escalateSubblockGain(&sf2, lay, w)
	if sf2 != sf {
		t.Fatal("escalateSubblockGain is not deterministic")
	}
}

// TestOuterLoopShortConverges is the masking contract on a synthetic short
// granule with a generous budget and a trivially-satisfiable xmin: the
// generalized outer loop, run over a short bandLayout for the first time,
// must converge to zero violations well under the iteration cap.
func TestOuterLoopShortConverges(t *testing.T) {
	lay := &layoutShort[0]
	var xr [576]float64
	seed := uint64(97)
	for i := range xr {
		xr[i] = (testsignal.LCG(&seed) - 0.5) * 2000
	}

	var xmin [39]float64
	for s := range lay.nBands {
		xmin[s] = 1e12 // generously satisfiable
	}

	var gc, best granuleCoding
	iters := outerLoop(&xr, &xmin, 3500, lay, &gc, &best, new(quantCache), nil, loopPatience)
	if iters >= outerLoopMaxIters {
		t.Fatalf("loop ran to the cap (%d iters)", iters)
	}

	var noise [39]float64
	noiseGranule(&xr, &gc.ix, gc.globalGain, &gc.sf, lay, &noise)
	if _, _, over := maskingMetrics(&noise, &xmin, lay); over != 0 {
		t.Fatalf("masking contract violated on a generously-satisfiable short granule: over=%d", over)
	}
	if gc.part23Length > 3500 {
		t.Fatalf("part23 %d exceeds budget", gc.part23Length)
	}
}

// bandRangeShort returns coding band b's [start, start+width) line range
// under layoutShort[0], a small local helper so
// TestOuterLoopShortSubblockGainIntegrated can place content in specific
// bands by index without hand-computing cumulative widths.
func bandRangeShort(b int) (start, width int) {
	lay := &layoutShort[0]
	for bb := range b {
		start += lay.width[bb]
	}
	return start, lay.width[b]
}

// TestOuterLoopShortSubblockGainIntegrated drives outerLoop through a
// REALISTIC ASYMMETRIC granule where reaching the target genuinely REQUIRES
// subblock_gain, not just a scenario where it happens to fire
// (TestOuterLoopShortSubblockGain unit-tests escalateSubblockGain in
// isolation):
//
//   - band 36 (sfb12, window 0, the widest short band) carries a large,
//     LCG-varied anchor signal that pins minGlobalGain for the whole
//     granule-channel, so amplifying any OTHER band's own scalefactor never
//     moves global_gain.
//   - band 16 (sfb5, window 1) carries a much quieter LCG-varied signal:
//     under the anchor-pinned global_gain, its baseline (scf=0) resolution
//     is coarse, so reaching a tight xmin genuinely requires scalefactor
//     amplification.
//
// The target xmin[16] = 0.001 is chosen to sit BETWEEN two bounds: the
// scf+scalefac_scale-ONLY ceiling (scalefacScale=1, scf[16] pinned at its
// cap 15, subblock_gain forced to 0) measures noise[16] =
// 0.0013373726902515585, ABOVE the target, so no amount of plain
// scalefactor amplification alone can reach it, while the loop's run must
// end below the target with sf.subblockGain[1] nonzero. This proves decision
// 7's mechanism does genuine, necessary work inside the loop, not just when
// escalateSubblockGain is called directly in isolation.
func TestOuterLoopShortSubblockGainIntegrated(t *testing.T) {
	lay := &layoutShort[0]
	const w = 16      // sfb5, window1: the band that needs subblock_gain
	const anchor = 36 // sfb12, window0: pins minGlobalGain, never amplified

	as, aw := bandRangeShort(anchor)
	ws, ww := bandRangeShort(w)
	if lay.win[w] != 1 {
		t.Fatalf("test setup: layoutShort[0].win[%d] = %d, want window 1", w, lay.win[w])
	}

	seed := uint64(31)
	var xr [576]float64
	for i := range aw {
		xr[as+i] = 8000000 + testsignal.LCG(&seed)*1000000
	}
	for i := range ww {
		xr[ws+i] = 50 + testsignal.LCG(&seed)*100
	}

	var xmin [39]float64
	for s := range lay.nBands {
		xmin[s] = 1e18 // every other band trivially satisfiable
	}
	const target = 0.001
	xmin[w] = target

	// Independently computed ceiling: scalefacScale=1, scf[w] at its cap
	// (15, since w < lay.slen1End), subblock_gain forced to 0. This is the
	// best noise[w] achievable WITHOUT ever touching subblock_gain.
	var ceilSf scfState
	ceilSf.scalefacScale = 1
	ceilSf.scf[w] = sfMaxLo
	var ceilGC granuleCoding
	ceilGC.sf = ceilSf
	ceilGG := minGlobalGain(&xr, &ceilGC.sf, lay)
	recode(&xr, ceilGG, lay, &ceilGC)
	ceilGC.globalGain = ceilGG
	var ceilNoise [39]float64
	noiseGranule(&xr, &ceilGC.ix, ceilGC.globalGain, &ceilGC.sf, lay, &ceilNoise)
	if ceilNoise[w] <= target {
		t.Fatalf("test setup: scf+scale-only ceiling noise[w] = %v already satisfies target %v; tighten the scenario so subblock_gain is genuinely required", ceilNoise[w], target)
	}

	// The real, integrated run: the loop must reach past that ceiling by
	// actually using subblock_gain.
	var gc, best granuleCoding
	iters := outerLoop(&xr, &xmin, 8000, lay, &gc, &best, new(quantCache), nil, loopPatience)
	if iters >= outerLoopMaxIters {
		t.Fatalf("loop ran to the cap (%d iters)", iters)
	}

	var noise [39]float64
	noiseGranule(&xr, &gc.ix, gc.globalGain, &gc.sf, lay, &noise)
	if _, _, over := maskingMetrics(&noise, &xmin, lay); over != 0 {
		t.Fatalf("masking contract violated: over=%d (noise[w]=%v, target=%v)", over, noise[w], target)
	}
	if noise[w] >= ceilNoise[w] {
		t.Fatalf("noise[w] = %v did not improve past the no-ssg ceiling %v: subblock_gain did no useful work", noise[w], ceilNoise[w])
	}
	if got := gc.sf.subblockGain[lay.win[w]]; got == 0 {
		t.Fatalf("subblock_gain[window %d] = 0, want > 0: the escalation arm never fired", lay.win[w])
	}

	// Sanity: a looser target on the SAME granule must NOT need
	// subblock_gain at all, confirming the mechanism engages only when
	// genuinely necessary rather than firing unconditionally.
	xminLoose := xmin
	xminLoose[w] = 1.0
	var gcLoose, bestLoose granuleCoding
	outerLoop(&xr, &xminLoose, 8000, lay, &gcLoose, &bestLoose, new(quantCache), nil, loopPatience)
	if gcLoose.sf.subblockGain[lay.win[w]] != 0 {
		t.Fatalf("loose target: subblock_gain[window %d] = %d, want 0 (scf+scale alone should have sufficed)",
			lay.win[w], gcLoose.sf.subblockGain[lay.win[w]])
	}
}

// TestBetterPassOrdering pins betterPass's lexicographic order (excess, then
// ratio, then over) and its strictness: an exact tie on all three is not an
// improvement, so the earliest pass keeps the crown.
func TestBetterPassOrdering(t *testing.T) {
	type pass struct {
		excess, ratio float64
		over          int
	}
	cases := []struct {
		name       string
		cand, best pass
		want       bool
	}{
		{"lower excess wins over a worse ratio and count", pass{1, 9, 9}, pass{2, 1, 1}, true},
		{"higher excess loses despite a better ratio and count", pass{2, 1, 1}, pass{1, 9, 9}, false},
		{"excess tie, lower ratio wins over a worse count", pass{1, 2, 9}, pass{1, 3, 1}, true},
		{"excess tie, higher ratio loses despite a better count", pass{1, 3, 1}, pass{1, 2, 9}, false},
		{"excess and ratio tie, fewer violators wins", pass{1, 2, 3}, pass{1, 2, 4}, true},
		{"excess and ratio tie, more violators loses", pass{1, 2, 4}, pass{1, 2, 3}, false},
		{"full tie is not an improvement", pass{1, 2, 3}, pass{1, 2, 3}, false},
	}
	for _, c := range cases {
		if got := betterPass(c.cand.excess, c.cand.ratio, c.cand.over, c.best.excess, c.best.ratio, c.best.over); got != c.want {
			t.Errorf("%s: betterPass = %v, want %v", c.name, got, c.want)
		}
	}
}

// TestWorstViolators pins the batch selection: n == k takes the k largest noise/xmin ratios with ties to the lowest index,
// and a band is never taken when it is satisfied (noise at or below xmin),
// unfixable, or at or beyond lay.nScf (a band that carries no scalefactor).
func TestWorstViolators(t *testing.T) {
	long := &layoutLong[0]
	short := layoutFor(blockShort, 0)
	if long.nScf >= long.nBands || short.nScf >= short.nBands {
		t.Fatalf("test setup: layouts have no band without a scalefactor (long %d of %d, short %d of %d)", long.nScf, long.nBands, short.nScf, short.nBands)
	}

	type viol struct {
		band  int
		ratio float64 // noise/xmin; 1 is satisfied (noise == xmin)
	}
	cases := []struct {
		name      string
		lay       *bandLayout
		viol      []viol
		unfixable []int
		n         int
		want      []int // taken bands, ascending
	}{
		{"n1 takes the worst ratio", long, []viol{{3, 2}, {7, 40}, {15, 10}}, nil, 1, []int{7}},
		{"n2 takes the two worst", long, []viol{{3, 2}, {7, 40}, {15, 10}}, nil, 2, []int{7, 15}},
		{"n larger than the violators takes all", long, []viol{{3, 2}, {7, 40}, {15, 10}}, nil, 9, []int{3, 7, 15}},
		{"ties go to the lowest index", long, []viol{{4, 5}, {9, 5}, {12, 5}, {20, 5}}, nil, 2, []int{4, 9}},
		{"unfixable bands are skipped", long, []viol{{3, 2}, {7, 40}, {15, 10}}, []int{7}, 2, []int{3, 15}},
		{"satisfied bands are skipped", long, []viol{{3, 1}, {7, 1}, {15, 1.5}}, nil, 3, []int{15}},
		{"no violator takes nothing", long, nil, nil, 4, nil},
		{"the band past the last scalefactor is skipped on a long layout", long, []viol{{long.nScf, 100}, {5, 2}}, nil, 3, []int{5}},
		{"bands 36 to 38 are skipped on a short layout", short, []viol{{36, 100}, {37, 90}, {38, 80}, {35, 2}, {0, 3}}, nil, 5, []int{0, 35}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var noise, xmin [39]float64
			var unfixable [39]bool
			for b := range tc.lay.nBands {
				xmin[b], noise[b] = 10, 10
			}
			for _, v := range tc.viol {
				noise[v.band] = 10 * v.ratio
			}
			for _, b := range tc.unfixable {
				unfixable[b] = true
			}
			// A stale mark from an earlier call must not survive.
			var take [39]bool
			take[1] = true
			got := worstViolators(&noise, &xmin, &unfixable, tc.lay, tc.n, &take)
			var want [39]bool
			for _, b := range tc.want {
				want[b] = true
			}
			if got != len(tc.want) || take != want {
				t.Fatalf("worstViolators returned %d and marked %v, want %d and bands %v", got, bandsOf(&take), len(tc.want), tc.want)
			}
		})
	}
}

// bandsOf lists the marked bands of a take set.
func bandsOf(take *[39]bool) []int {
	var out []int
	for b, ok := range take {
		if ok {
			out = append(out, b)
		}
	}
	return out
}

// exactStepsOracle is exactSteps computed without the quantization cache:
// each step d below the band's cap rebuilds the state, takes its
// amplification from bandExtraQuarters, stops at the first step whose row
// would clip at gg (bandMinGain, not the cache's memo), and measures the
// band's noise with the pure-Go quantizer.
func exactStepsOracle(xr *[576]float64, bandMax float64, b, off, w int, sf *scfState, lay *bandLayout, gg int, xmin float64) int {
	lim := slenCap(b, lay) - sf.scf[b]
	if gg >= 255 {
		return 1
	}
	row := make([]int32, w)
	for d := 1; d < lim; d++ {
		sf2 := *sf
		sf2.scf[b] += d
		e := sf2.bandExtraQuarters(b, lay)
		q := quantGainBase + e - gg
		if bandMinGain(bandMax, e) > gg {
			break
		}
		quantizeBandGo(row, xr[off:off+w], stepQ(q))
		if bandNoise(xr[off:off+w], row, stepQ(-q)) <= xmin {
			return d
		}
	}
	return lim
}

// TestExactSteps requires exactSteps to return the smallest number of
// scalefactor steps d whose noise at the judged gain meets the band's
// threshold, the cap's distance when none below the cap does or a probe would
// clip, and one step at gain 255, on long and short layouts with either
// scalefac_scale, with preflag on bands that carry a pretab value, and with
// subblock_gain.
func TestExactSteps(t *testing.T) {
	qc := new(quantCache)
	var one, mid, toCap, scale1, shortMulti, pretab, subblock int
	for seed := uint64(1); seed <= 60; seed++ {
		c := memoDenseCase(seed)
		lay := c.lay
		qc.reset(&c.xr, lay)
		var bandMax [39]float64
		bandMaxima(&c.xr, lay, &bandMax)
		s := seed*0xD1B54A32D192ED03 + 3
		r := func(n int) int { return int(testsignal.LCG(&s) * float64(n)) }
		for range 8 {
			sf := randomScfState(&s, lay)
			gmin := qc.minGain(&sf, lay)
			if gmin > 254 {
				continue
			}
			gg := gmin + r(255-gmin)
			next := 0
			for b := range lay.nScf {
				off, w := next, lay.width[b]
				next += w
				lim := slenCap(b, lay) - sf.scf[b]
				if lim < 1 {
					continue // exactSteps' precondition: the band is below its cap
				}
				got := exactSteps(qc, b, off, w, &sf, lay, gg, c.xmin[b])
				want := exactStepsOracle(&c.xr, bandMax[b], b, off, w, &sf, lay, gg, c.xmin[b])
				if got != want || got < 1 || got > lim {
					t.Fatalf("seed %d band %d (short=%v scale=%d preflag=%d sbg=%v scf=%d gg=%d): exactSteps = %d, want %d (1 to %d)",
						seed, b, lay.short, sf.scalefacScale, sf.preflag, sf.subblockGain, sf.scf[b], gg, got, want, lim)
				}
				switch got {
				case lim:
					toCap++
				case 1:
					one++
				default:
					mid++
					if sf.scalefacScale == 1 {
						scale1++
					}
				}
				if got > 1 && lay.short {
					shortMulti++
				}
				if !lay.short && sf.preflag == 1 && b < len(pretabLong) && pretabLong[b] > 0 {
					pretab++
				}
				if lay.short && sf.subblockGain[lay.win[b]] > 0 {
					subblock++
				}
			}
		}
	}
	if one == 0 || mid == 0 || toCap == 0 || scale1 == 0 || shortMulti == 0 || pretab == 0 || subblock == 0 {
		t.Fatalf("coverage: d == 1 %d times, 1 < d < cap %d, d == cap %d, scale 1 with 1 < d < cap %d, short with d > 1 %d, preflag on a pretab band %d, nonzero subblock_gain %d: want each at least once",
			one, mid, toCap, scale1, shortMulti, pretab, subblock)
	}
	checkExactStepsEdges(t, qc)
}

// checkExactStepsEdges is TestExactSteps' gain-255 and clip cases.
func checkExactStepsEdges(t *testing.T, qc *quantCache) {
	t.Helper()
	// At gain 255 there is no probe: one step, whatever the threshold.
	c := memoDenseCase(1)
	qc.reset(&c.xr, c.lay)
	var sf scfState
	if got := exactSteps(qc, 0, 0, c.lay.width[0], &sf, c.lay, 255, 0); got != 1 {
		t.Errorf("gain 255: exactSteps = %d, want 1", got)
	}

	// A probe whose row clips at gg never counts as meeting the threshold,
	// even one any finite noise meets: the band goes to its cap.
	lay := &layoutLong[0]
	var bandMax [39]float64
	bandMaxima(&c.xr, lay, &bandMax)
	qc.reset(&c.xr, lay)
	clipped := false
	off := 0
	for b := range lay.nScf {
		w := lay.width[b]
		gg := bandMinGain(bandMax[b], 2) - 1
		if gg >= bandMinGain(bandMax[b], 0) && gg < 255 && slenCap(b, lay) > 1 {
			if got := exactSteps(qc, b, off, w, &sf, lay, gg, 1e300); got != slenCap(b, lay) {
				t.Errorf("band %d at gg %d: exactSteps = %d past a clipping probe, want the cap %d", b, gg, got, slenCap(b, lay))
			}
			// At the step's own minimum gain the row does not clip.
			if got := exactSteps(qc, b, off, w, &sf, lay, gg+1, 1e300); got != 1 {
				t.Errorf("band %d at gg %d: exactSteps = %d at the step's minimum gain, want 1", b, gg+1, got)
			}
			clipped = true
		}
		off += w
	}
	if !clipped {
		t.Fatal("test setup: no band clips one step above a gain its zero state codes at")
	}
}

// TestOuterLoopOpensWithEveryViolator requires the loop's second coded
// state to be the first (all-zero) state with every band over its threshold
// raised by exactSteps at the first pass's gain, then re-expressed with
// preflag where the long layout allows it: the batch opens with every
// violator, each by the steps its own noise needs.
func TestOuterLoopOpensWithEveryViolator(t *testing.T) {
	qc, memo, ref := new(quantCache), new(codingMemo), new(quantCache)
	checked, multi, deep := 0, 0, 0
	for seed := uint64(1); seed <= 200; seed++ {
		c := memoDenseCase(seed)
		lay := c.lay
		var gc, best granuleCoding
		gc.blockType = c.blockType
		outerLoop(&c.xr, &c.xmin, c.budget, lay, &gc, &best, qc, memo, loopPatience)
		if memo.n < 2 {
			continue
		}
		checked++
		ref.reset(&c.xr, lay)
		var sf scfState
		violators := 0
		off := 0
		for b := range lay.nScf {
			w := lay.width[b]
			if memo.noise[0][b] > c.xmin[b] {
				violators++
				d := exactSteps(ref, b, off, w, &scfState{}, lay, int(memo.gain[0]), c.xmin[b])
				sf.scf[b] = d
				if d >= 2 {
					deep++
				}
			}
			off += w
		}
		if violators >= 2 {
			multi++
		}
		if !lay.short && preflagReady(&sf) {
			sf.preflag = 1
			for sfb := 11; sfb < 21; sfb++ {
				sf.scf[sfb] -= pretabLong[sfb]
			}
		}
		if want, _ := packScf(&sf); memo.key[1] != want {
			t.Fatalf("seed %d: the second state differs from the zero state with its %d violators raised by their exact steps", seed, violators)
		}
	}
	if checked < 100 || multi == 0 || deep == 0 {
		t.Fatalf("%d of 200 seeds coded a second state, %d opened with two or more violators, %d bands stepped by two or more: want at least 100, 1 and 1",
			checked, multi, deep)
	}
}

// futileSeeds are memoDenseCase seeds on which keeping a futile pass as
// the best pass changes outerLoop's result, each with the result of the
// loop that never keeps one (global gain, part23Length, iterations) at
// loopPatience. A futile pass trades the coded detail of bands below their
// threshold for less excess in the amplified ones, which betterPass does not
// count against it; kept, it becomes the best pass and the loop continues from
// it instead of stopping. They were found by keeping futile passes and listing
// the seeds whose result then changed; a change to the amplification rule
// needs them found again the same way.
var futileSeeds = []struct {
	seed                uint64
	gain, part23, iters int
}{
	{15, 250, 1310, 3}, // long
	{21, 244, 3561, 3}, // long
	{38, 240, 2560, 3}, // short
	{71, 255, 860, 3},  // long over the short layout
	{205, 246, 617, 3}, // long
}

// TestOuterLoopKeepsNoFutilePass pins the results of the seeds above.
func TestOuterLoopKeepsNoFutilePass(t *testing.T) {
	qc, memo := new(quantCache), new(codingMemo)
	for _, f := range futileSeeds {
		c := memoDenseCase(f.seed)
		var gc, best granuleCoding
		gc.blockType = c.blockType
		iters := outerLoop(&c.xr, &c.xmin, c.budget, c.lay, &gc, &best, qc, memo, loopPatience)
		if gc.globalGain != f.gain || gc.part23Length != f.part23 || iters != f.iters {
			t.Errorf("seed %d: gain %d part23Length %d iters %d, want %d %d %d", f.seed, gc.globalGain, gc.part23Length, iters, f.gain, f.part23, f.iters)
		}
	}
}

// batchSeeds are memoDenseCase seeds whose outerLoop result at a
// patience as long as the loop (global gain, part23Length, iterations)
// changes when the batch does not halve after a futile pass and when it does
// not double after an improving one. At loopPatience no amplification
// follows a futile pass, so only a longer patience reaches the batch sizing;
// these pin it. They were found by removing each rule and keeping the seeds
// whose gain or part23Length then changed under both; seed 11 also changes
// when a band amplified alone is not marked unfixable. A change that moves
// these results needs the seeds found again the same way, with each of the
// three rules removed in turn, not the new results copied in.
var batchSeeds = []struct {
	seed                uint64
	gain, part23, iters int
}{
	{11, 233, 3631, 151}, // long; also pins the alone-unfixable marking
	{20, 239, 3180, 7},   // long
	{139, 250, 2419, 32}, // long
	{152, 242, 3309, 9},  // short
	{183, 255, 2881, 19}, // short
}

// TestOuterLoopBatchSizing pins the results of the seeds above.
func TestOuterLoopBatchSizing(t *testing.T) {
	qc, memo := new(quantCache), new(codingMemo)
	for _, f := range batchSeeds {
		c := memoDenseCase(f.seed)
		var gc, best granuleCoding
		gc.blockType = c.blockType
		iters := outerLoop(&c.xr, &c.xmin, c.budget, c.lay, &gc, &best, qc, memo, longPatience)
		if gc.globalGain != f.gain || gc.part23Length != f.part23 || iters != f.iters {
			t.Errorf("seed %d: gain %d part23Length %d iters %d, want %d %d %d", f.seed, gc.globalGain, gc.part23Length, iters, f.gain, f.part23, f.iters)
		}
	}
}

// TestOuterLoopMemoMatchesRecomputeLongPatience requires outerLoop at
// a patience as long as the loop to return the same coding and iteration
// count with a memo as without one. There the loop amplifies from recalled
// passes, whose gain must be their own coding's, not the gain gc was left at
// by the last coded state.
func TestOuterLoopMemoMatchesRecomputeLongPatience(t *testing.T) {
	memo, qc := new(codingMemo), new(quantCache)
	recalled := 0
	for seed := uint64(1); seed <= 600; seed++ {
		c := memoDenseCase(seed)
		// Iterations 1 to iters-1 each made one codeOrRecall call, so fewer
		// entries than that means a state was recalled.
		if iters := memoMatchesRecompute(t, longPatience, "dense", seed, &c, qc, memo); memo.n < iters-1 {
			recalled++
		}
	}
	if recalled < 190 {
		t.Fatalf("%d of 600 seeds recalled a state, want at least 190: the cases no longer recall a state", recalled)
	}
	t.Logf("%d of 600 seeds recalled a state", recalled)
}

// TestOuterLoopBounds requires every coding outerLoop returns to be a
// legal granule: scalefactors within their slen caps and never negative,
// subblock_gain at most 7 (and 0 on a long layout), part2+part3 within the
// budget and the 12-bit field, at most outerLoopMaxIters iterations, and
// requires patience to be what ends runs early: with a patience as long as
// the loop, no case stops sooner than at loopPatience and at least one
// runs longer.
func TestOuterLoopBounds(t *testing.T) {
	qc := new(quantCache)
	longer := 0
	check := func(name string, seed uint64, c *memoCase) {
		t.Helper()
		var gc, best, gcAll, bestAll granuleCoding
		gc.blockType, gcAll.blockType = c.blockType, c.blockType
		iters := outerLoop(&c.xr, &c.xmin, c.budget, c.lay, &gc, &best, qc, nil, loopPatience)
		itersAll := outerLoop(&c.xr, &c.xmin, c.budget, c.lay, &gcAll, &bestAll, qc, nil, longPatience)
		// The loop variable is outerLoopMaxIters+1 when the cap ends the run.
		if iters < 1 || iters > outerLoopMaxIters+1 {
			t.Fatalf("%s seed %d: %d iterations, want 1 to %d", name, seed, iters, outerLoopMaxIters+1)
		}
		if itersAll < iters {
			t.Fatalf("%s seed %d: %d iterations without a patience stop, %d with it", name, seed, itersAll, iters)
		}
		if itersAll > iters {
			longer++
		}
		for b := range c.lay.nScf {
			if v := gc.sf.scf[b]; v < 0 || v > slenCap(b, c.lay) {
				t.Fatalf("%s seed %d: scf[%d] = %d, outside 0..%d", name, seed, b, v, slenCap(b, c.lay))
			}
		}
		for w, v := range gc.sf.subblockGain {
			if v < 0 || v > 7 || (!c.lay.short && v != 0) {
				t.Fatalf("%s seed %d: subblockGain[%d] = %d on a layout with short=%v", name, seed, w, v, c.lay.short)
			}
		}
		if limit := min(c.budget, maxPart23Length); gc.part23Length > limit {
			t.Fatalf("%s seed %d: part23Length %d over the limit %d", name, seed, gc.part23Length, limit)
		}
	}
	for seed := uint64(1); seed <= 300; seed++ {
		c := memoDenseCase(seed)
		check("dense", seed, &c)
	}
	for _, seed := range memoRecodeSeeds {
		c := memoCapCase(seed)
		check("cap", seed, &c)
	}
	if longer == 0 {
		t.Fatal("no case runs longer without the patience stop: the cases no longer reach it")
	}
}

// TestOuterLoopClimbsToTheSlenCap requires outerLoop to take each
// demanding band of a memoCapCase granule up to its slen cap and then try the
// scalefac_scale switch, which codes a state with scalefac_scale 1. A rung that
// pushed a scalefactor one past its cap would reach a state with no
// scalefac_compress, and the loop would stop there with the switch never
// tried; the result alone would still be a legal coding.
func TestOuterLoopClimbsToTheSlenCap(t *testing.T) {
	var scaleOn scfState
	scaleOn.scalefacScale = 1
	scaleKey, _ := packScf(&scaleOn)

	qc, memo := new(quantCache), new(codingMemo)
	for _, seed := range memoRecodeSeeds {
		c := memoCapCase(seed)
		var gc, best granuleCoding
		outerLoop(&c.xr, &c.xmin, c.budget, c.lay, &gc, &best, qc, memo, loopPatience)
		switched := false
		for i := range memo.n {
			if memo.key[i][2]&scaleKey[2] != 0 {
				switched = true
			}
		}
		if !switched {
			t.Errorf("cap seed %d: no coded state has scalefac_scale 1, the loop stopped before the switch", seed)
		}
	}
}

// shortBandsOfWindow lists the first n coding bands of window w on lay.
func shortBandsOfWindow(lay *bandLayout, w, n int) []int {
	var out []int
	for b := range lay.nScf {
		if int(lay.win[b]) == w && len(out) < n {
			out = append(out, b)
		}
	}
	return out
}

// TestAmplifyBatchShortWindowStep requires a batch with two bands at their cap
// in one short window, with scalefac_scale already 1, to take exactly one
// subblock_gain step for that window, give back two scalefactor units in it
// (8/(2*(scalefacScale+1))) and give neither band a scalefactor step that
// iteration, while a batch band in another window below its cap takes its
// scalefactor step. (The give-back lowers the second capped band below its
// cap, so the step is one per window with or without a guard on the window.) A window already at subblock_gain 7 has no step left, so
// its capped bands become unfixable instead.
func TestAmplifyBatchShortWindowStep(t *testing.T) {
	lay := layoutFor(blockShort, 0)
	w0 := shortBandsOfWindow(lay, 0, 2)
	w1 := shortBandsOfWindow(lay, 1, 1)
	if len(w0) != 2 || len(w1) != 1 {
		t.Fatalf("test setup: window bands %v %v", w0, w1)
	}
	setup := func(ssg0 int) (sf scfState, take [39]bool, noise [39]float64) {
		sf.scalefacScale = 1
		sf.subblockGain[0] = ssg0
		for _, b := range w0 {
			sf.scf[b] = slenCap(b, lay)
			take[b] = true
		}
		sf.scf[w1[0]] = 3
		take[w1[0]] = true
		for b := range noise {
			noise[b] = float64(b + 1)
		}
		return sf, take, noise
	}

	sf, take, noise := setup(0)
	var unfixable, pending [39]bool
	var pendingNoise [39]float64
	if !amplifyBatch(&sf, &take, &noise, &unfixable, &pending, &pendingNoise, lay, nil, 255, &noise) {
		t.Fatal("amplifyBatch did not report its subblock_gain step")
	}
	if sf.subblockGain != [3]int{1, 0, 0} {
		t.Errorf("subblock_gain = %v, want [1 0 0]: one step per window per iteration", sf.subblockGain)
	}
	for _, b := range w0 {
		if want := slenCap(b, lay) - 2; sf.scf[b] != want {
			t.Errorf("band %d: scf = %d, want %d after the give-back and no step of its own", b, sf.scf[b], want)
		}
		if pending[b] || unfixable[b] {
			t.Errorf("band %d: pending=%v unfixable=%v, want neither after a window step", b, pending[b], unfixable[b])
		}
	}
	if b := w1[0]; sf.scf[b] != 4 || !pending[b] || pendingNoise[b] != noise[b] {
		t.Errorf("band %d: scf = %d pending = %v noise = %v, want a step to 4 with its noise recorded", b, sf.scf[b], pending[b], pendingNoise[b])
	}

	sf, take, noise = setup(7)
	unfixable, pending = [39]bool{}, [39]bool{}
	if amplifyBatch(&sf, &take, &noise, &unfixable, &pending, &pendingNoise, lay, nil, 255, &noise) {
		t.Error("amplifyBatch reported a subblock_gain step in a window at 7")
	}
	if sf.subblockGain[0] != 7 {
		t.Errorf("subblock_gain = %d, want it left at 7", sf.subblockGain[0])
	}
	for _, b := range w0 {
		if !unfixable[b] || pending[b] || sf.scf[b] != slenCap(b, lay) {
			t.Errorf("band %d: unfixable=%v pending=%v scf=%d, want it unfixable at its cap", b, unfixable[b], pending[b], sf.scf[b])
		}
	}
}

// TestAmplifyBatchScaleSwitch requires the scalefac_scale switch, taken when a
// batch band sits at its cap with the scale still 0, to halve every scalefactor
// rounding up and to mark for the futility check only the batch bands whose
// scalefactor was odd, the ones the switch amplified.
func TestAmplifyBatchScaleSwitch(t *testing.T) {
	lay := &layoutLong[0]
	var sf scfState
	var take [39]bool
	var noise [39]float64
	sf.scf[0], sf.scf[1], sf.scf[2] = sfMaxLo, 4, 5 // odd cap, even, odd
	take[0], take[1], take[2] = true, true, false
	for b := range noise {
		noise[b] = 2
	}
	var unfixable, pending [39]bool
	var pendingNoise [39]float64
	if amplifyBatch(&sf, &take, &noise, &unfixable, &pending, &pendingNoise, lay, nil, 255, &noise) {
		t.Error("the scale switch reported a subblock_gain step")
	}
	if sf.scalefacScale != 1 || sf.scf[0] != 8 || sf.scf[1] != 2 || sf.scf[2] != 3 {
		t.Errorf("after the switch scale=%d scf=%v, want 1 and [8 2 3 ...]", sf.scalefacScale, sf.scf[:3])
	}
	if !pending[0] || pending[1] || pending[2] {
		t.Errorf("pending = %v %v %v, want only the odd batch band 0", pending[0], pending[1], pending[2])
	}
	if pendingNoise[0] != noise[0] {
		t.Errorf("pendingNoise[0] = %v, want the noise before the switch, %v", pendingNoise[0], noise[0])
	}

	// A band at its cap that is not in the batch does not trigger the switch:
	// the batch band below its cap takes its own scalefactor step instead.
	var sf2 scfState
	var take2 [39]bool
	var pending2, unfixable2 [39]bool
	var pendingNoise2 [39]float64
	sf2.scf[0], sf2.scf[1] = sfMaxLo, 4
	take2[1] = true
	amplifyBatch(&sf2, &take2, &noise, &unfixable2, &pending2, &pendingNoise2, lay, nil, 255, &noise)
	if sf2.scalefacScale != 0 || sf2.scf[0] != sfMaxLo || sf2.scf[1] != 5 || !pending2[1] {
		t.Errorf("capped band outside the batch: scale=%d scf=%v pending[1]=%v, want no switch and band 1 stepped to 5", sf2.scalefacScale, sf2.scf[:2], pending2[1])
	}
}

// TestCheckPending requires a pending band whose noise did not fall to make the
// pass futile, to clear every pending mark, and to mark that band unfixable
// only when the previous batch held one band.
func TestCheckPending(t *testing.T) {
	lay := &layoutLong[0]
	for _, alone := range []bool{true, false} {
		var noise, pendingNoise [39]float64
		var pending, unfixable [39]bool
		pending[3], pending[5] = true, true
		pendingNoise[3], pendingNoise[5] = 10, 10
		noise[3], noise[5] = 9, 10 // band 3 improved, band 5 did not
		if !checkPending(&noise, &pending, &pendingNoise, alone, &unfixable, lay) {
			t.Fatalf("alone=%v: the pass was not reported futile", alone)
		}
		if pending[3] || pending[5] {
			t.Errorf("alone=%v: pending marks left set", alone)
		}
		if unfixable[3] || unfixable[5] != alone {
			t.Errorf("alone=%v: unfixable 3=%v 5=%v, want 3 false and 5 %v", alone, unfixable[3], unfixable[5], alone)
		}
	}
	var noise, pendingNoise [39]float64
	var pending, unfixable [39]bool
	pending[3], pendingNoise[3], noise[3] = true, 10, 9
	if checkPending(&noise, &pending, &pendingNoise, true, &unfixable, lay) {
		t.Error("a pass where every pending band improved was reported futile")
	}
}
