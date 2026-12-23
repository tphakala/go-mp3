package enc

import (
	"slices"
	"testing"

	"github.com/tphakala/go-mp3/internal/testsignal"
)

func outerRun(t *testing.T, xr *[576]float64, xmin *[39]float64, budget int) (gc *granuleCoding, iters int) {
	t.Helper()
	var g, best granuleCoding
	iters = outerLoop(xr, xmin, budget, &layoutLong[0], &g, &best, new(loopSpectrum))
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
	// without violating would indict the fixableViolators selection.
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

func TestOuterLoopPreflagReexpression(t *testing.T) {
	// An anchor band (0) pins minGlobalGain and gives bands 11..20 genuine
	// slack (the construction TestOuterLoopAmplifiesViolator verifies), so the
	// loop can drive all ten of them past their own pretabLong threshold. Seed
	// 18 with a demand of 0.03 of the scf=0 noise reaches preflag in 4
	// iterations; it was the only input of 4800 scanned (seeds 1..200,
	// amplitudes 1000, 300 and 3000, with and without the anchor, demands 0.1,
	// 0.03, 0.01 and 0.003) that reaches preflag. A change to the
	// amplification rule needs it found again the same way.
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
	// A case that climbs to the slen caps, takes the scalefac_scale switch and
	// climbs again (TestOuterLoopClimbsToTheSlenCap).
	c := capCase(capSeeds[0])
	var gc, best granuleCoding
	ls := new(loopSpectrum)
	n := testing.AllocsPerRun(20, func() {
		outerLoop(&c.xr, &c.xmin, c.budget, c.lay, &gc, &best, ls)
	})
	if n != 0 {
		t.Fatalf("the loop allocates: %v allocs per run, want 0", n)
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
	iters := outerLoop(&xr, &xmin, 3500, lay, &gc, &best, new(loopSpectrum))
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

	// The float64 conversions keep the products from fusing into the sums on
	// arm64, so every architecture codes the same input.
	seed := uint64(31)
	var xr [576]float64
	for i := range aw {
		xr[as+i] = 8000000 + float64(testsignal.LCG(&seed)*1000000)
	}
	for i := range ww {
		xr[ws+i] = 50 + float64(testsignal.LCG(&seed)*100)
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
	iters := outerLoop(&xr, &xmin, 8000, lay, &gc, &best, new(loopSpectrum))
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
	outerLoop(&xr, &xminLoose, 8000, lay, &gcLoose, &bestLoose, new(loopSpectrum))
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

// TestFixableViolators requires every band whose noise exceeds xmin to be
// marked, and no band that is satisfied (noise at or below xmin), unfixable, or
// at or beyond lay.nScf (a band that carries no scalefactor).
func TestFixableViolators(t *testing.T) {
	long := &layoutLong[0]
	short := layoutFor(blockShort, 0)
	if long.nScf >= long.nBands || short.nScf >= short.nBands {
		t.Fatalf("test setup: layouts have no band without a scalefactor (long %d of %d, short %d of %d)", long.nScf, long.nBands, short.nScf, short.nBands)
	}

	cases := []struct {
		name      string
		lay       *bandLayout
		viol      []int // bands with noise above xmin; every other band has noise == xmin
		unfixable []int
		want      []int // taken bands, ascending
	}{
		{"every violator but the unfixable one, none past the last long scalefactor", long, []int{3, 7, 15, long.nScf}, []int{7}, []int{3, 15}},
		{"none past the last short scalefactor", short, []int{0, 35, 36, 37, 38}, nil, []int{0, 35}},
		{"only unfixable violators", long, []int{4}, []int{4}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var noise, xmin [39]float64
			var unfixable [39]bool
			for b := range tc.lay.nBands {
				xmin[b], noise[b] = 10, 10
			}
			for _, b := range tc.viol {
				noise[b] = 20
			}
			for _, b := range tc.unfixable {
				unfixable[b] = true
			}
			// A stale mark from an earlier call must not survive.
			var take [39]bool
			take[1] = true
			found := fixableViolators(&noise, &xmin, &unfixable, tc.lay, &take)
			if got := bandsOf(&take); found != (len(tc.want) > 0) || !slices.Equal(got, tc.want) {
				t.Fatalf("fixableViolators returned %v and marked %v, want bands %v", found, got, tc.want)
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

// loopCase is one deterministic outerLoop input. Its builders convert every
// product that feeds a sum, so the inputs are the same bits on every
// architecture and a seed's frozen result holds on all of them.
type loopCase struct {
	xr        [576]float64
	xmin      [39]float64
	budget    int
	lay       *bandLayout
	blockType int
}

// run codes c with outerLoop on the caller's loopSpectrum.
func (c *loopCase) run(ls *loopSpectrum) (gc granuleCoding, iters int) {
	var best granuleCoding
	gc.blockType = c.blockType
	iters = outerLoop(&c.xr, &c.xmin, c.budget, c.lay, &gc, &best, ls)
	return gc, iters
}

// denseCase builds a broadband granule with a spectral tilt and per-band
// thresholds that halve the band energy int((smr+jitter)/3) times (about 3 dB
// each; smr is 5 to 40 dB per case, jitter within 7.5 dB per band, so a
// threshold is 0 to about 45 dB below the band energy, never above it), on a
// long layout, a short layout, or a long-typed granule over a short layout (39
// coding bands), at a budget anywhere from starved to generous. Most of these
// runs amplify many bands and end at a futile pass.
func denseCase(seed uint64) (c loopCase) {
	s := seed*0x9E3779B97F4A7C15 + 1
	r := func() float64 { return testsignal.LCG(&s) }
	layoutBT := blockLong
	switch k := r(); {
	case k < 0.25:
		c.blockType, layoutBT = blockShort, blockShort
	case k < 0.35:
		layoutBT = blockShort // blockLong over the short layout: nBands 39
	}
	c.lay = layoutFor(layoutBT, int(r()*3))
	amp := 100 * (1 + float64(400*r()*r()))
	tilt := r() * 3
	for i := range c.xr {
		c.xr[i] = testsignal.LCGSigned(&s) * amp / (1 + tilt*float64(i)/576)
	}
	smr := 5 + float64(35*r())
	off := 0
	for b := range c.lay.nBands {
		e := 0.0
		for i := off; i < off+c.lay.width[b]; i++ {
			e += float64(c.xr[i] * c.xr[i])
		}
		off += c.lay.width[b]
		c.xmin[b] = e
		for range int((smr + float64(15*(r()-0.5))) / 3) {
			c.xmin[b] /= 2
		}
	}
	c.budget = 300 + int(r()*3800)
	return c
}

// looseXmin is the threshold of a loopCase band with no demand on it.
const looseXmin = 1e30

// capCase builds a long granule whose only demanding bands are a few upper
// ones (scalefactor cap 7) with thresholds no amplification reaches. They
// climb to the cap together, so the loop takes the scalefac_scale switch.
func capCase(seed uint64) (c loopCase) {
	s := seed*0x9E3779B97F4A7C15 + 7
	r := func() float64 { return testsignal.LCG(&s) }
	c.lay = &layoutLong[int(r()*3)]
	amp := 20 * (1 + float64(20*r()))
	c.xr = flatSpectrum(&s, amp)
	for b := range c.xmin {
		c.xmin[b] = looseXmin
	}
	for range 3 + int(r()*5) {
		c.xmin[11+int(r()*10)] = 1e-3 * (1 + float64(1000*r()))
	}
	c.budget = 1500 + int(r()*2600)
	return c
}

// windowCase builds a short granule whose loudest band is window 0's band
// without a scalefactor (36), which pins the gain, and whose window 1 has a
// threshold of 0 in every scalefactor band. No other band has a demand on it.
func windowCase(seed uint64) (c loopCase) {
	s := seed*0x9E3779B97F4A7C15 + 11
	r := func() float64 { return testsignal.LCG(&s) }
	c.lay, c.blockType, c.budget = layoutFor(blockShort, int(r()*3)), blockShort, 2000+int(r()*2000)
	amp, off := 1+float64(500*r()), 0
	for b := range c.lay.nBands {
		w := c.lay.width[b]
		c.xmin[b] = looseXmin
		for i := off; i < off+w; i++ {
			switch {
			case b == 36:
				c.xr[i] = 4e6 * (1 + r())
			case b < 36 && c.lay.win[b] == 1:
				c.xr[i] = testsignal.LCGSigned(&s) * amp
				c.xmin[b] = 0
			}
		}
		off += w
	}
	return c
}

// TestOuterLoopStepsWholeWindow requires the loop to go on after a
// subblock_gain step in a window whose every scalefactor band is demanded.
// There the give-back cancels the step in all of those bands, so only the
// window's band without a scalefactor changes its amplification: a progress
// guard that compared the scalefactor bands alone would end the loop before
// the pass after the step.
func TestOuterLoopStepsWholeWindow(t *testing.T) {
	ls := new(loopSpectrum)
	for _, seed := range []uint64{177, 185, 268} {
		c := windowCase(seed)
		gc, _ := c.run(ls)
		if gc.sf.subblockGain[1] == 0 {
			t.Errorf("seed %d: subblock_gain = %v, want window 1 raised: the loop ended at its first step", seed, gc.sf.subblockGain)
		}
	}
}

// exactStepsOracle is exactSteps computed without the loopSpectrum:
// each step d below the band's cap rebuilds the state, takes its
// amplification from bandExtraQuarters, stops at the first step whose row
// would clip at gg (bandMinGain, not loopSpectrum.qMax), and measures the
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
	ls := new(loopSpectrum)
	var one, mid, toCap, scale1, shortMulti, pretab, subblock int
	for seed := uint64(1); seed <= 60; seed++ {
		c := denseCase(seed)
		lay := c.lay
		ls.reset(&c.xr, lay)
		var bandMax [39]float64
		bandMaxima(&c.xr, lay, &bandMax)
		s := seed*0xD1B54A32D192ED03 + 3
		r := func(n int) int { return int(testsignal.LCG(&s) * float64(n)) }
		for range 8 {
			sf := randomScfState(&s, lay)
			ls.setAmp(&sf)
			gmin := ls.minGain()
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
				got := exactSteps(ls, b, off, w, &sf, lay, gg, c.xmin[b])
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
	checkExactStepsEdges(t, ls)
}

// checkExactStepsEdges is TestExactSteps' gain-255 and clip cases.
func checkExactStepsEdges(t *testing.T, ls *loopSpectrum) {
	t.Helper()
	// At gain 255 there is no probe: one step, whatever the threshold.
	c := denseCase(1)
	ls.reset(&c.xr, c.lay)
	var sf scfState
	if got := exactSteps(ls, 0, 0, c.lay.width[0], &sf, c.lay, 255, 0); got != 1 {
		t.Errorf("gain 255: exactSteps = %d, want 1", got)
	}

	// A probe whose row clips at gg never counts as meeting the threshold,
	// even one any finite noise meets: the band goes to its cap.
	lay := &layoutLong[0]
	var bandMax [39]float64
	bandMaxima(&c.xr, lay, &bandMax)
	ls.reset(&c.xr, lay)
	clipped := false
	off := 0
	for b := range lay.nScf {
		w := lay.width[b]
		gg := bandMinGain(bandMax[b], 2) - 1
		if gg >= bandMinGain(bandMax[b], 0) && gg < 255 && slenCap(b, lay) > 1 {
			if got := exactSteps(ls, b, off, w, &sf, lay, gg, 1e300); got != slenCap(b, lay) {
				t.Errorf("band %d at gg %d: exactSteps = %d past a clipping probe, want the cap %d", b, gg, got, slenCap(b, lay))
			}
			// At the step's own minimum gain the row does not clip.
			if got := exactSteps(ls, b, off, w, &sf, lay, gg+1, 1e300); got != 1 {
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

// passOf codes state sf of case c outside outerLoop and returns its global gain
// and its per-band noise, measured with noiseGranule.
func passOf(t *testing.T, c *loopCase, sf *scfState, ls *loopSpectrum) (gain int, noise [39]float64) {
	t.Helper()
	gc := granuleCoding{sf: *sf, blockType: c.blockType}
	idx, part2, ok := chooseScalefacCompress(&gc.sf, 0, c.lay)
	if !ok || part2 >= c.budget {
		t.Fatalf("test setup: the state does not fit (part2 %d of budget %d)", part2, c.budget)
	}
	gc.scfCompress, gc.part2Bits = idx, part2
	codeGranule(&c.xr, min(c.budget, maxPart23Length)-part2, c.lay, &gc, ls)
	noiseGranule(&c.xr, &gc.ix, gc.globalGain, &gc.sf, c.lay, &noise)
	return gc.globalGain, noise
}

// TestOuterLoopSecondPass pins the loop's first amplification and its futility
// rule against a second pass worked out here: the all-zero state with every
// band over its threshold raised by exactSteps at the first pass's gain. When
// that pass meets every threshold the loop must return exactly that state after
// two iterations. When it is futile (a raised band's noise did not fall) the
// loop must end there and return the first pass, however much less excess the
// second one has: a futile pass trades the coded detail of bands below their
// threshold for it, which betterPass does not count.
func TestOuterLoopSecondPass(t *testing.T) {
	ls, ref := new(loopSpectrum), new(loopSpectrum)
	met, multi, deep, futile, kept := 0, 0, 0, 0, 0
	for seed := uint64(1); seed <= 2000; seed++ {
		c := denseCase(seed)
		lay := c.lay
		ref.reset(&c.xr, lay)
		var zero, sf scfState
		gain, noise0 := passOf(t, &c, &zero, ref)
		violators, steps, off := 0, 0, 0
		for b := range lay.nScf {
			if noise0[b] > c.xmin[b] {
				violators++
				sf.scf[b] = exactSteps(ref, b, off, lay.width[b], &zero, lay, gain, c.xmin[b])
				steps = max(steps, sf.scf[b])
			}
			off += lay.width[b]
		}
		raised := sf
		if violators == 0 || (!lay.short && preflagReady(&sf)) {
			continue // TestOuterLoopPreflagReexpression covers preflag
		}
		if _, part2, ok := chooseScalefacCompress(&sf, 0, lay); !ok || part2 >= c.budget {
			continue
		}
		gain1, noise1 := passOf(t, &c, &sf, ref)
		isFutile := false
		for b := range lay.nScf {
			isFutile = isFutile || (raised.scf[b] > 0 && !(noise1[b] < noise0[b]))
		}
		e0, r0, o0 := maskingMetrics(&noise0, &c.xmin, lay)
		e1, r1, o1 := maskingMetrics(&noise1, &c.xmin, lay)

		var want scfState
		wantGain := gain
		switch {
		case isFutile:
			futile++
			if betterPass(e1, r1, o1, e0, r0, o0) {
				kept++
			}
		case o1 == 0:
			want, wantGain = sf, gain1
			met++
			if violators >= 2 {
				multi++
			}
			if steps >= 2 {
				deep++
			}
		default:
			continue // the loop goes on from here
		}
		gc, iters := c.run(ls)
		if iters != 2 || gc.sf != want || gc.globalGain != wantGain {
			t.Fatalf("seed %d (futile %v, %d violators): %d iterations, gain %d and state %+v, want 2, %d and %+v", seed, isFutile, violators, iters, gc.globalGain, gc.sf, wantGain, want)
		}
	}
	t.Logf("met %d (two or more violators %d, steps of two or more %d), futile %d (better by betterPass %d)", met, multi, deep, futile, kept)
	if multi == 0 || deep == 0 || kept == 0 {
		t.Fatal("the cases no longer reach every rule under test")
	}
}

// TestOuterLoopBounds requires every coding outerLoop returns to be a
// legal granule: scalefactors within their slen caps and never negative,
// subblock_gain at most 7 (and 0 on a long layout), part2+part3 within the
// budget and the 12-bit field, and at most outerLoopMaxIters iterations.
func TestOuterLoopBounds(t *testing.T) {
	ls := new(loopSpectrum)
	check := func(name string, seed uint64, c *loopCase) {
		t.Helper()
		gc, iters := c.run(ls)
		// The loop variable is outerLoopMaxIters+1 when the cap ends the run.
		if iters < 1 || iters > outerLoopMaxIters+1 {
			t.Fatalf("%s seed %d: %d iterations, want 1 to %d", name, seed, iters, outerLoopMaxIters+1)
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
		c := denseCase(seed)
		check("dense", seed, &c)
	}
	for _, seed := range capSeeds {
		c := capCase(seed)
		check("cap", seed, &c)
	}
}

// patienceSeeds are denseCase seeds whose run ends at the patience stop, each
// with outerLoop's result (global gain, part23Length, iterations). At a
// patience of 1 each ends one iteration sooner, and at 3 each goes on to a
// better pass. They were found by running the loop at 1, 2 and 3 over seeds 1
// to 5000; a change to the amplification rule needs them found again the same
// way.
var patienceSeeds = []struct {
	seed                uint64
	gain, part23, iters int
}{
	{516, 233, 3774, 3},  // long
	{707, 243, 1082, 3},  // short
	{2081, 223, 4065, 4}, // long, best pass 2
}

// TestOuterLoopPatienceStop pins the results of the seeds above.
func TestOuterLoopPatienceStop(t *testing.T) {
	ls := new(loopSpectrum)
	for _, f := range patienceSeeds {
		c := denseCase(f.seed)
		gc, iters := c.run(ls)
		if gc.globalGain != f.gain || gc.part23Length != f.part23 || iters != f.iters {
			t.Errorf("seed %d: gain %d part23Length %d iters %d, want %d %d %d", f.seed, gc.globalGain, gc.part23Length, iters, f.gain, f.part23, f.iters)
		}
	}
}

// TestOuterLoopReturnsBestPass requires outerLoop to return its best pass when
// it ends on a worse one because no violator is fixable any more or because the
// progress guard found nothing amplified, and to take nothing from the
// best-pass buffer when no pass was coded. The Encoder shares that buffer
// between granule-channels, so it then holds another one's coding.
func TestOuterLoopReturnsBestPass(t *testing.T) {
	ls := new(loopSpectrum)
	// Each seed was found by returning the last pass at that exit instead of
	// the best one and listing the seeds whose result then changed; a change to
	// the amplification rule needs them found again the same way.
	for _, tc := range []struct {
		name                string
		c                   loopCase
		gain, part23, iters int
	}{
		{"no fixable band left", denseCase(765), 255, 2519, 2},
		{"progress guard", capCase(47), 229, 4011, 6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gc, iters := tc.c.run(ls)
			if gc.globalGain != tc.gain || gc.part23Length != tc.part23 || iters != tc.iters {
				t.Errorf("gain %d part23Length %d iters %d, want %d %d %d", gc.globalGain, gc.part23Length, iters, tc.gain, tc.part23, tc.iters)
			}
		})
	}
	t.Run("budget 0", func(t *testing.T) {
		c := denseCase(1)
		best, _ := c.run(ls)
		if best.part23Length == 0 {
			t.Fatal("test setup: the other coding is empty")
		}
		gc := granuleCoding{blockType: c.blockType}
		iters := outerLoop(&c.xr, &c.xmin, 0, c.lay, &gc, &best, ls)
		if iters != 1 || gc.part23Length != 0 || gc.ix != [576]int32{} {
			t.Errorf("%d iterations and part23Length %d, want 1 and no coding", iters, gc.part23Length)
		}
	})
}

// capSeeds are capCase seeds whose best pass is the last state the loop can
// reach: every demanding band at its slen cap with scalefac_scale 1.
var capSeeds = []uint64{1, 2, 3, 4, 6}

// TestOuterLoopClimbsToTheSlenCap requires outerLoop to take each demanding
// band of a capCase granule to its slen cap, take the scalefac_scale switch and
// climb to the cap again. A step one past the cap would reach a state with no
// scalefac_compress, and the loop would stop there with the switch never taken;
// its result would still be a legal coding. No amplification is left at the
// second cap, so the progress guard must then end the loop before it codes the
// same state again: one coding fewer than iterations. Without the guard the
// result and the iteration count stay the same and only that coding is wasted.
func TestOuterLoopClimbsToTheSlenCap(t *testing.T) {
	ls := new(loopSpectrum)
	for _, seed := range capSeeds {
		c := capCase(seed)
		gc, iters := c.run(ls)
		want := scfState{scalefacScale: 1}
		for b := range c.lay.nScf {
			if c.xmin[b] < looseXmin {
				want.scf[b] = sfMaxHi // capCase demands upper bands only
			}
		}
		if gc.sf != want {
			t.Errorf("cap seed %d: final state %+v, want %+v", seed, gc.sf, want)
		}
		if ls.coded != iters-1 {
			t.Errorf("cap seed %d: %d codings in %d iterations, want one fewer: the progress guard did not end the loop", seed, ls.coded, iters)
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
// cap, so the step is one per window with or without a guard on the window.)
// A window already at subblock_gain 7 has no step left, so its capped bands
// become unfixable instead.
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
	amplifyBatch(&sf, &take, &noise, &unfixable, &pending, &pendingNoise, lay, nil, 255, &noise)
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
	amplifyBatch(&sf, &take, &noise, &unfixable, &pending, &pendingNoise, lay, nil, 255, &noise)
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
	amplifyBatch(&sf, &take, &noise, &unfixable, &pending, &pendingNoise, lay, nil, 255, &noise)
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
// pass futile, and every pending mark to be cleared.
func TestCheckPending(t *testing.T) {
	lay := &layoutLong[0]
	for _, tc := range []struct {
		noise5 float64 // band 5's noise after the step; 10 before it
		want   bool
	}{{10, true}, {9, false}} {
		var noise, pendingNoise [39]float64
		var pending [39]bool
		pending[3], pending[5] = true, true
		pendingNoise[3], pendingNoise[5] = 10, 10
		noise[3], noise[5] = 9, tc.noise5
		if got := checkPending(&noise, &pending, &pendingNoise, lay); got != tc.want {
			t.Errorf("band 5 noise 10 to %v: futile = %v, want %v", tc.noise5, got, tc.want)
		}
		if pending != ([39]bool{}) {
			t.Errorf("band 5 noise 10 to %v: pending marks left set", tc.noise5)
		}
	}
}
