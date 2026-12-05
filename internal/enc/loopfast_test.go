package enc

import (
	"testing"

	"github.com/tphakala/go-mp3/internal/testsignal"
)

// The coders' test names, as the public coders are named by the tools.
const (
	nameExhaustive = "exhaustive"
	nameFast       = "fast"
)

// outerLoopFunc is the signature the rate-control loops share once
// outerLoopFast's patience is bound, so a test can run the same case through
// any of them.
type outerLoopFunc func(xr *[576]float64, xmin *[39]float64, budgetBits int, lay *bandLayout, gc, best *granuleCoding, qc *quantCache, memo *codingMemo) int

// testLoops are the outer loops, named as the coders that run them. long is
// the same loop for tests of the memo paths that fastLoopPatience never
// reaches: outerLoop itself, and outerLoopFast at fastLongPatience.
var testLoops = []struct {
	name      string
	run, long outerLoopFunc
}{
	{nameExhaustive, outerLoop, outerLoop},
	{nameFast, func(xr *[576]float64, xmin *[39]float64, budgetBits int, lay *bandLayout, gc, best *granuleCoding, qc *quantCache, memo *codingMemo) int {
		return outerLoopFast(xr, xmin, budgetBits, lay, gc, best, qc, memo, fastLoopPatience)
	}, fastLongPatience},
}

// fastLongPatience runs outerLoopFast with a patience as long as the loop. At
// fastLoopPatience no amplification follows a rollback, so the steps taken from
// a recalled pass and the recode of an accepted recalled pass need a longer
// patience to be reached.
func fastLongPatience(xr *[576]float64, xmin *[39]float64, budgetBits int, lay *bandLayout, gc, best *granuleCoding, qc *quantCache, memo *codingMemo) int {
	return outerLoopFast(xr, xmin, budgetBits, lay, gc, best, qc, memo, outerLoopMaxIters)
}

// testCoders are the rate-control coders as internal coder kinds, named as the
// public coders, for tests that must hold under each of them.
var testCoders = []struct {
	name string
	kind CoderKind
}{
	{nameExhaustive, CoderExhaustive},
	{nameFast, CoderFast},
}

// TestWorstViolators pins the batch selection: n == 1 is worstViolator's band,
// n == k takes the k largest noise/xmin ratios with ties to the lowest index,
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
			if tc.n == 1 && len(tc.want) == 1 {
				var sf scfState
				if w := worstViolator(&noise, &xmin, &unfixable, &sf, tc.lay); w != tc.want[0] {
					t.Fatalf("worstViolator picks %d, want %d: the n == 1 batch must be its band", w, tc.want[0])
				}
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

// TestOuterLoopFastOpensWithEveryViolator requires the loop's second coded
// state to be the first (all-zero) state with every band over its threshold
// raised by exactSteps at the first pass's gain, then re-expressed with
// preflag where the long layout allows it: the batch opens with every
// violator, each by the steps its own noise needs.
func TestOuterLoopFastOpensWithEveryViolator(t *testing.T) {
	qc, memo, ref := new(quantCache), new(codingMemo), new(quantCache)
	checked, multi, deep := 0, 0, 0
	for seed := uint64(1); seed <= 200; seed++ {
		c := memoDenseCase(seed)
		lay := c.lay
		var gc, best granuleCoding
		gc.blockType = c.blockType
		outerLoopFast(&c.xr, &c.xmin, c.budget, lay, &gc, &best, qc, memo, fastLoopPatience)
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

// fastFutileSeeds are memoDenseCase seeds on which keeping a futile pass as
// the best pass changes outerLoopFast's result, each with the result of the
// loop that never keeps one (global gain, part23Length, iterations) at
// fastLoopPatience. A futile pass trades the coded detail of bands below their
// threshold for less excess in the amplified ones, which betterPass does not
// count against it; kept, it becomes the best pass and the loop continues from
// it instead of stopping. They were found by keeping futile passes and listing
// the seeds whose result then changed; a change to the amplification rule
// needs them found again the same way.
var fastFutileSeeds = []struct {
	seed                uint64
	gain, part23, iters int
}{
	{15, 250, 1310, 3}, // long
	{21, 244, 3561, 3}, // long
	{38, 240, 2560, 3}, // short
	{71, 255, 860, 3},  // long over the short layout
	{205, 246, 617, 3}, // long
}

// TestOuterLoopFastKeepsNoFutilePass pins the results of the seeds above.
func TestOuterLoopFastKeepsNoFutilePass(t *testing.T) {
	qc, memo := new(quantCache), new(codingMemo)
	for _, f := range fastFutileSeeds {
		c := memoDenseCase(f.seed)
		var gc, best granuleCoding
		gc.blockType = c.blockType
		iters := outerLoopFast(&c.xr, &c.xmin, c.budget, c.lay, &gc, &best, qc, memo, fastLoopPatience)
		if gc.globalGain != f.gain || gc.part23Length != f.part23 || iters != f.iters {
			t.Errorf("seed %d: gain %d part23Length %d iters %d, want %d %d %d", f.seed, gc.globalGain, gc.part23Length, iters, f.gain, f.part23, f.iters)
		}
	}
}

// fastBatchSeeds are memoDenseCase seeds whose outerLoopFast result at a
// patience as long as the loop (global gain, part23Length, iterations)
// changes when the batch does not halve after a futile pass and when it does
// not double after an improving one. At fastLoopPatience no amplification
// follows a futile pass, so only a longer patience reaches the batch sizing;
// these pin it. They were found by removing each rule and keeping the seeds
// whose gain or part23Length then changed under both; seed 11 also changes
// when a band amplified alone is not marked unfixable. A change that moves
// these results needs the seeds found again the same way, with each of the
// three rules removed in turn, not the new results copied in.
var fastBatchSeeds = []struct {
	seed                uint64
	gain, part23, iters int
}{
	{11, 233, 3631, 151}, // long; also pins the alone-unfixable marking
	{20, 239, 3180, 7},   // long
	{139, 250, 2419, 32}, // long
	{152, 242, 3309, 9},  // short
	{183, 255, 2881, 19}, // short
}

// TestOuterLoopFastBatchSizing pins the results of the seeds above.
func TestOuterLoopFastBatchSizing(t *testing.T) {
	qc, memo := new(quantCache), new(codingMemo)
	for _, f := range fastBatchSeeds {
		c := memoDenseCase(f.seed)
		var gc, best granuleCoding
		gc.blockType = c.blockType
		iters := fastLongPatience(&c.xr, &c.xmin, c.budget, c.lay, &gc, &best, qc, memo)
		if gc.globalGain != f.gain || gc.part23Length != f.part23 || iters != f.iters {
			t.Errorf("seed %d: gain %d part23Length %d iters %d, want %d %d %d", f.seed, gc.globalGain, gc.part23Length, iters, f.gain, f.part23, f.iters)
		}
	}
}

// TestOuterLoopFastMemoMatchesRecomputeLongPatience requires outerLoopFast at
// a patience as long as the loop to return the same coding and iteration
// count with a memo as without one. There the loop amplifies from recalled
// passes, whose gain must be their own coding's, not the gain gc was left at
// by the last coded state.
func TestOuterLoopFastMemoMatchesRecomputeLongPatience(t *testing.T) {
	memo, qc := new(codingMemo), new(quantCache)
	recalled := 0
	for seed := uint64(1); seed <= 600; seed++ {
		c := memoDenseCase(seed)
		// Iterations 1 to iters-1 each made one codeOrRecall call, so fewer
		// entries than that means a state was recalled.
		if iters := memoMatchesRecompute(t, fastLongPatience, "dense", seed, &c, qc, memo); memo.n < iters-1 {
			recalled++
		}
	}
	if recalled < 190 {
		t.Fatalf("%d of 600 seeds recalled a state, want at least 190: the cases no longer recall a state", recalled)
	}
	t.Logf("%d of 600 seeds recalled a state", recalled)
}

// TestOuterLoopFastBounds requires every coding outerLoopFast returns to be a
// legal granule: scalefactors within their slen caps and never negative,
// subblock_gain at most 7 (and 0 on a long layout), part2+part3 within the
// budget and the 12-bit field, at most outerLoopMaxIters iterations, and
// requires patience to be what ends runs early: with a patience as long as
// the loop, no case stops sooner than at fastLoopPatience and at least one
// runs longer.
func TestOuterLoopFastBounds(t *testing.T) {
	qc := new(quantCache)
	longer := 0
	check := func(name string, seed uint64, c *memoCase) {
		t.Helper()
		var gc, best, gcAll, bestAll granuleCoding
		gc.blockType, gcAll.blockType = c.blockType, c.blockType
		iters := outerLoopFast(&c.xr, &c.xmin, c.budget, c.lay, &gc, &best, qc, nil, fastLoopPatience)
		itersAll := outerLoopFast(&c.xr, &c.xmin, c.budget, c.lay, &gcAll, &bestAll, qc, nil, outerLoopMaxIters)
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

// TestOuterLoopFastClimbsToTheSlenCap requires outerLoopFast to take each
// demanding band of a memoCapCase granule up to its slen cap and then try the
// scalefac_scale switch, which codes a state with scalefac_scale 1. A rung that
// pushed a scalefactor one past its cap would reach a state with no
// scalefac_compress, and the loop would stop there with the switch never
// tried; the result alone would still be a legal coding.
func TestOuterLoopFastClimbsToTheSlenCap(t *testing.T) {
	var scaleOn scfState
	scaleOn.scalefacScale = 1
	scaleKey, _ := packScf(&scaleOn)

	qc, memo := new(quantCache), new(codingMemo)
	for _, seed := range memoRecodeSeeds {
		c := memoCapCase(seed)
		var gc, best granuleCoding
		outerLoopFast(&c.xr, &c.xmin, c.budget, c.lay, &gc, &best, qc, memo, fastLoopPatience)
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

// TestEscalationCapPerCoder requires CoderFast's frames to make at most three
// escTryBudget calls (the documented consequence of fastEscalationMaxCalls: the
// cap is checked before each attempt and an attempt makes at most two calls),
// requires it to reach two on loop-bound noise, and requires CoderExhaustive to
// go past three on the same input within maskEscalationMaxCalls+1, so a cap
// that did not follow the coder would fail one of them. The value of
// fastEscalationMaxCalls itself is pinned by the CoderFast goldens.
// It reads e.esc.calls after each frame like TestEscalationCallSurvey: every
// non-drain call after the first codes exactly one frame and leaves its final
// count.
func TestEscalationCapPerCoder(t *testing.T) {
	const frames = 12
	maxCalls := map[CoderKind]int{}
	for _, c := range testCoders {
		e, err := New(Config{SampleRate: 44100, Channels: 2, BitrateKbps: 128, Coder: c.kind})
		if err != nil {
			t.Fatalf("%s: New: %v", c.name, err)
		}
		seed := uint64(1)
		dst := make([]byte, 0, 4096)
		for n := range frames {
			if dst, err = e.EncodeFrame(dst[:0], planarSamples(&seed, 2, 0.7)); err != nil {
				t.Fatalf("%s: EncodeFrame %d: %v", c.name, n, err)
			}
			if n >= 1 {
				maxCalls[c.kind] = max(maxCalls[c.kind], e.esc.calls)
			}
		}
	}
	if got := maxCalls[CoderFast]; got < 2 || got > 3 {
		t.Errorf("fast: at most %d escTryBudget calls in a frame, want 2 or 3 (cap reached, none past cap+1)", got)
	}
	if got := maxCalls[CoderExhaustive]; got <= 3 || got > maskEscalationMaxCalls+1 {
		t.Errorf("exhaustive: at most %d escTryBudget calls in a frame, want 4 to %d", got, maskEscalationMaxCalls+1)
	}
	t.Logf("max escTryBudget calls per frame: exhaustive %d, fast %d", maxCalls[CoderExhaustive], maxCalls[CoderFast])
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
