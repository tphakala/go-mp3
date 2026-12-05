package enc

import (
	"fmt"
	"math"
	"math/bits"
	"slices"
	"testing"

	"github.com/tphakala/go-mp3/internal/testsignal"
)

// band0Fills counts the band-0 entries qc has filled since its last reset.
func band0Fills(qc *quantCache) int {
	n := 0
	for _, w := range qc.valid[0] {
		n += bits.OnesCount64(w)
	}
	return n
}

// TestExactScanFillsOnlyFromBoundStart pins that the production exact scan
// starts at the bound, not at minGlobalGain: the output is identical either
// way, so the oracle tests cannot tell. Without pruning the scan fills one
// band-0 cache entry per gain from minGlobalGain to the fitting gain; with it,
// only the bisection probes and the few steps after the start do. The scan
// start is computed on a cache of its own: a firstAdmissibleGain search that
// runs past its lower end leaves its answer as the hint for the next search,
// and the cold-start fill count only means something on a cache that has none.
func TestExactScanFillsOnlyFromBoundStart(t *testing.T) {
	const minGap = 40 // gains skipped; well above the ~8 probes plus the steps after the start
	lay := &layoutLong[0]
	qualified := 0
	for _, s := range bisectSweepSpectra() {
		for _, budget := range bisectBudgets {
			xr := s.xr
			var sf scfState
			probe := new(quantCache)
			probe.reset(&xr, lay)
			gg0 := minGlobalGain(&xr, &sf, lay)
			start := exactScanStart(probe, &xr, &sf, lay, budget)
			if start-gg0 < minGap || start >= 255 {
				continue
			}
			qc := new(quantCache)
			qc.reset(&xr, lay)

			var got, want granuleCoding
			codeGranule(&xr, budget, lay, &got, qc)
			codeGranuleLinear(&xr, budget, lay, &want)
			if got != want {
				t.Fatalf("%s budget %d: gain %d, oracle %d", s.name, budget, got.globalGain, want.globalGain)
			}

			if filled := band0Fills(qc); filled >= start-gg0 {
				t.Errorf("%s budget %d: %d band-0 entries filled for a scan start %d above minGlobalGain %d: the scan did not start at the bound",
					s.name, budget, filled, start, gg0)
			}
			qualified++
		}
	}
	if qualified == 0 {
		t.Fatal("no sweep case has a scan start at least 40 gains above minGlobalGain")
	}
}

// TestOuterLoopResetsCacheOnEntry runs outerLoop on one cache and one xr
// address with different contents, as the Encoder does every frame, and
// requires every result to equal the linear oracle's coding of that spectrum:
// a cache that outerLoop did not invalidate would serve an earlier spectrum's
// bands or its band maxima, and the oracle (unlike a run on a fresh cache)
// does not share a cache's bug. The spectra are quiet apart from one loud line
// in band 2 whose magnitude changes by orders of magnitude from one to the
// next, so that band alone sets minGlobalGain for most of them and a stale band
// maximum (too high or too low) moves the coded gain. The noise thresholds are
// so loose that outerLoop stops after coding the zero scalefactor state once,
// which is the state the oracle codes.
func TestOuterLoopResetsCacheOnEntry(t *testing.T) {
	const budget = 4000
	lay := &layoutLong[0]
	var xmin [39]float64
	for s := range 22 {
		xmin[s] = 1e30
	}
	var xr [576]float64
	qc := new(quantCache)
	for i, loud := range []float64{3e5, 3e7, 3e3, 3e7, 0} {
		s := uint64(71 + i)
		for j := range xr {
			xr[j] = (testsignal.LCG(&s) - 0.5) * 40
		}
		xr[lay.width[0]+lay.width[1]] = loud
		var gc, best, want granuleCoding
		if iters := outerLoop(&xr, &xmin, budget, lay, &gc, &best, qc, nil, loopPatience); iters != 1 {
			t.Fatalf("spectrum %d: outerLoop ran %d iterations, the test needs the zero scalefactor state alone", i, iters)
		}
		codeGranuleLinear(&xr, budget, lay, &want)
		if gc.globalGain != want.globalGain || gc.ix != want.ix {
			t.Fatalf("spectrum %d (loud line %g): outerLoop on a reused cache gave gain %d, the linear oracle %d (minGlobalGain %d)",
				i, loud, gc.globalGain, want.globalGain, minGlobalGain(&xr, &want.sf, lay))
		}
	}
}

// TestQuantCacheCheckPanics requires codeGranule to refuse a cache that was
// reset for another spectrum or layout instead of reading its entries, and
// codingMemo.codeOrRecall to refuse a memo begun for another spectrum or
// layout.
func TestQuantCacheCheckPanics(t *testing.T) {
	var a, b [576]float64
	for i := range a {
		a[i] = float64(i%17) * 100
		b[i] = a[i]
	}
	lay := &layoutLong[0]
	panics := func(f func()) (p bool) {
		defer func() { p = recover() != nil }()
		f()
		return false
	}
	qc := new(quantCache)
	qc.reset(&a, lay)
	var gc granuleCoding
	if panics(func() { codeGranule(&a, 3000, lay, &gc, qc) }) {
		t.Fatal("codeGranule panicked on the spectrum and layout the cache was reset for")
	}
	if !panics(func() { codeGranule(&b, 3000, lay, &gc, qc) }) {
		t.Error("codeGranule accepted a cache reset for a different spectrum")
	}
	if !panics(func() { codeGranule(&a, 3000, &layoutLong[1], &gc, qc) }) {
		t.Error("codeGranule accepted a cache reset for a different layout")
	}

	memo := new(codingMemo)
	memo.begin(&a, lay)
	var noise [39]float64
	if panics(func() { memo.codeOrRecall(&a, 3000, lay, &gc, qc, &noise) }) {
		t.Fatal("codeOrRecall panicked on the spectrum and layout the memo was begun for")
	}
	if !panics(func() { memo.codeOrRecall(&b, 3000, lay, &gc, qc, &noise) }) {
		t.Error("codeOrRecall accepted a memo begun for a different spectrum")
	}
	if !panics(func() { memo.codeOrRecall(&a, 3000, &layoutLong[1], &gc, qc, &noise) }) {
		t.Error("codeOrRecall accepted a memo begun for a different layout")
	}
}

// warmStartCall is one firstAdmissibleGain search: a scalefactor state and an
// effective budget.
type warmStartCall struct {
	sf     scfState
	budget int
}

// warmStartCalls returns searches over xr and lay whose answers span the
// gains: for each state, budgets equal to the bound at minGlobalGain, one
// above it, a third and two thirds of the way up, and 254 (each admits its
// target gain, clamped to 254, and every later one), one less than the bound at
// 254 (which admits nothing and leaves the 255 sentinel), and zero. ref is a
// cache reset for xr and lay that is never searched.
func warmStartCalls(ref *quantCache, xr *[576]float64, lay *bandLayout, sfs []scfState) []warmStartCall {
	const unbounded = 1 << 30
	var calls []warmStartCall
	for i := range sfs {
		sf := sfs[i]
		q0 := bandExponentBase(&sf, lay)
		gg0 := minGlobalGain(xr, &sf, lay)
		for _, target := range []int{gg0, gg0 + 1, gg0 + (254-gg0)/3, gg0 + 2*(254-gg0)/3, 254} {
			target = min(max(target, gg0), 254)
			calls = append(calls, warmStartCall{sf, ref.boundAt(target, &q0, lay, unbounded)})
		}
		if b := ref.boundAt(254, &q0, lay, unbounded); b > 0 {
			calls = append(calls, warmStartCall{sf, b - 1})
		}
		calls = append(calls, warmStartCall{sf, 0})
	}
	return calls
}

// TestFirstAdmissibleGainWarmStart runs one cache through sequences of
// (scalefactor state, budget) searches whose answers go up, down, stay equal,
// land on the search's own lower end, on 254 and on the 255 sentinel, and
// requires each answer to equal the first gain at or above the lower end whose
// bound fits, found by a linear scan on a cache that is never searched (so no
// hint can steer it). The carried-over hint decides only which gains a search
// probes first; a gallop that stops a step early or late, or a hint outside
// the search interval, changes the answer here.
func TestFirstAdmissibleGainWarmStart(t *testing.T) {
	// scan is the oracle: the first gg in [gg0, 254] whose bound fits, else 255.
	scan := func(ref *quantCache, gg0, budget int, q0 *[39]int, lay *bandLayout) int {
		for gg := gg0; gg < 255; gg++ {
			if ref.boundAt(gg, q0, lay, budget) <= budget {
				return gg
			}
		}
		return 255
	}

	// The zero state, a gradient with a doubled step, and subblock gain.
	all := bisectSweepSFStates()
	sfs := []scfState{all[0].sf, all[3].sf, all[5].sf}

	var sawUp, sawDown, sawSame, sawGG0, saw254, saw255 bool
	for _, lay := range []*bandLayout{&layoutLong[0], &layoutShort[1]} {
		for _, s := range bisectSweepSpectra() {
			xr := s.xr
			ref := new(quantCache)
			ref.reset(&xr, lay)
			calls := warmStartCalls(ref, &xr, lay, sfs)

			// Three passes over the same calls on one cache: as built,
			// reversed, and shuffled.
			order := make([]int, len(calls))
			for i := range order {
				order[i] = i
			}
			reversed := slices.Clone(order)
			slices.Reverse(reversed)
			shuffled := slices.Clone(order)
			seed := uint64(len(calls)) + 5
			for i := len(shuffled) - 1; i > 0; i-- {
				j := int(testsignal.LCG(&seed) * float64(i+1))
				shuffled[i], shuffled[j] = shuffled[j], shuffled[i]
			}

			qc := new(quantCache)
			prev := -1
			for pass, idx := range [][]int{order, reversed, shuffled} {
				for n, ci := range idx {
					c := calls[ci]
					if n%7 == 0 {
						// outerLoop resets the cache on entry; the hint stays.
						qc.reset(&xr, lay)
					}
					q0 := bandExponentBase(&c.sf, lay)
					gg0 := minGlobalGain(&xr, &c.sf, lay)
					got := qc.firstAdmissibleGain(gg0, c.budget, &q0, lay)
					if want := scan(ref, gg0, c.budget, &q0, lay); got != want {
						t.Fatalf("%s short=%v pass %d call %d (budget %d, gg0 %d): firstAdmissibleGain = %d, linear scan = %d",
							s.name, lay.short, pass, n, c.budget, gg0, got, want)
					}
					sawUp = sawUp || prev >= 0 && got > prev
					sawDown = sawDown || prev >= 0 && got < prev
					sawSame = sawSame || got == prev
					sawGG0 = sawGG0 || got == gg0 && gg0 < 254
					saw254 = saw254 || got == 254
					saw255 = saw255 || got == 255
					prev = got
				}
			}
		}
	}
	for name, saw := range map[string]bool{
		"an answer above the previous one": sawUp, "an answer below the previous one": sawDown,
		"an answer equal to the previous one": sawSame, "an answer at the lower end gg0": sawGG0,
		"the answer 254": saw254, "the 255 sentinel": saw255,
	} {
		if !saw {
			t.Errorf("no call produced %s", name)
		}
	}
}

// TestFirstAdmissibleGainProbeCounts counts the band-0 cache entries a search
// fills, which is the number of distinct gains it probes. The answer is the
// same with any hint, so only these counts show whether the hint is stored,
// kept across reset, guarded and galloped from.
//
//   - A search on a cache with no earlier answer probes no more than a plain
//     bisection of [gg0+1, 255] after the gg0 probe: the initial hint must not
//     send it galloping from a gain outside that interval.
//   - The same search repeated after reset (which keeps the hint) probes only
//     gg0, the previous answer and one gain below it. That is fewer than the
//     cold search whenever [gg0+1, 255] holds 8 or more gains, since a plain
//     bisection of 8 or more candidates needs at least 3 probes; on a narrower
//     interval the two counts can tie on correct code, so they are not compared.
//   - With the hint d gains below or above the answer, the search probes gg0,
//     the hint, k+1 gallop probes whose strides double (1, 2, 4, ...) and k
//     bisection probes over the 2^k gains the last stride stepped over: 3+2k
//     gains, where k is the smallest value with 2^(k+1)-1 >= d below the
//     answer and 2^(k+1)-1 > d above it. This is checked for every d up to
//     maxD, in the cases where a gallop that far stays inside [gg0+1, 254].
//   - A search answered at gg0 leaves the hint as it was, and a hint at the
//     255 sentinel or at or below gg0 is ignored: the search then probes
//     exactly what the cold search did. A hint at gg0+1 is not ignored.
func TestFirstAdmissibleGainProbeCounts(t *testing.T) {
	const maxD = 32 // largest hint distance checked; strides up to 32 in both directions
	lay := &layoutLong[0]
	var sf scfState
	q0 := bandExponentBase(&sf, lay)
	checked, galloped := 0, 0
	for _, s := range bisectSweepSpectra() {
		for _, budget := range bisectBudgets {
			xr := s.xr
			qc := new(quantCache)
			qc.reset(&xr, lay)
			gg0 := minGlobalGain(&xr, &sf, lay)
			eff := min(budget, maxPart23Length)
			got := qc.firstAdmissibleGain(gg0, eff, &q0, lay)
			if got == gg0 || got == 255 {
				continue // answered by the gg0 probe alone, or the sentinel, which a hint never steers to
			}
			cold := band0Fills(qc)
			if limit := 1 + bits.Len(uint(255-gg0)); cold > limit {
				t.Errorf("%s budget %d: %d band-0 entries filled by a cold search over [%d, 255], a plain bisection needs at most %d",
					s.name, budget, cold, gg0+1, limit)
			}

			hs := &hintSearch{
				t: t, label: fmt.Sprintf("%s budget %d", s.name, budget),
				qc: qc, xr: &xr, lay: lay, q0: &q0, gg0: gg0, eff: eff, got: got, cold: cold,
			}
			if n := hs.warm("hint at the answer"); n > 3 || 255-gg0 >= 8 && n >= cold {
				t.Errorf("%s: %d band-0 entries filled by a search that repeats the previous answer after reset, want at most 3, and fewer than the cold search's %d when [%d, 255] holds 8 or more gains",
					hs.label, n, cold, gg0+1)
			}
			checked++

			if got-gg0 < maxD+2 || got+maxD >= 255 {
				continue // a gallop of maxD from a hint would leave [gg0+1, 254]
			}
			galloped++
			hs.checkAnsweredAtGG0()
			hs.checkGallop(maxD)
			hs.checkIgnoredHints()
		}
	}
	if checked == 0 {
		t.Fatal("no sweep case needed a search past gg0")
	}
	if galloped == 0 {
		t.Fatalf("no sweep case left room for a gallop of %d gains on both sides of its answer", maxD)
	}
}

// hintSearch is one sweep case of TestFirstAdmissibleGainProbeCounts: a cache
// bound to xr, searched with the budget eff after a cold search that answered
// got and filled cold band-0 entries.
type hintSearch struct {
	t        *testing.T
	label    string // sweep spectrum and budget, for messages
	qc       *quantCache
	xr       *[576]float64
	lay      *bandLayout
	q0       *[39]int
	gg0, eff int
	got      int
	cold     int
}

// warm repeats the search after reset, which keeps qc.hint, and returns the
// band-0 entries it filled.
func (h *hintSearch) warm(what string) int {
	h.t.Helper()
	h.qc.reset(h.xr, h.lay)
	if again := h.qc.firstAdmissibleGain(h.gg0, h.eff, h.q0, h.lay); again != h.got {
		h.t.Fatalf("%s, %s: the search answered %d, the cold search %d", h.label, what, again, h.got)
	}
	return band0Fills(h.qc)
}

// checkAnsweredAtGG0 checks that a search answered at gg0 does not replace the
// hint: the next search still starts at got and probes gg0, got and got-1.
func (h *hintSearch) checkAnsweredAtGG0() {
	h.t.Helper()
	h.qc.reset(h.xr, h.lay)
	if g := h.qc.firstAdmissibleGain(h.gg0, math.MaxInt, h.q0, h.lay); g != h.gg0 {
		h.t.Fatalf("%s: an unlimited budget answered %d, want gg0 %d", h.label, g, h.gg0)
	}
	if n := h.warm("after a search answered at gg0"); n != 3 {
		h.t.Errorf("%s: %d band-0 entries filled after a search answered at gg0, want 3: that search replaced the hint",
			h.label, n)
	}
}

// checkGallop checks the doubling gallop for every hint 1 to maxD gains below
// and above the answer.
func (h *hintSearch) checkGallop(maxD int) {
	h.t.Helper()
	for d := 1; d <= maxD; d++ {
		for _, c := range []struct {
			side string
			hint int
			k    int
		}{
			{"below", h.got - d, bits.Len(uint(d)) - 1},
			{"above", h.got + d, bits.Len(uint(d+1)) - 1},
		} {
			h.qc.hint = c.hint
			if n, want := h.warm("hint "+c.side), 3+2*c.k; n != want {
				h.t.Errorf("%s: hint %d gains %s the answer %d filled %d band-0 entries, a doubling gallop fills %d",
					h.label, d, c.side, h.got, n, want)
			}
		}
	}
}

// checkIgnoredHints checks the hints the search must not gallop from (the 255
// sentinel, and the answers of a granule whose interval started lower), and
// the hint at gg0+1, the first gain of the interval, which it must.
func (h *hintSearch) checkIgnoredHints() {
	h.t.Helper()
	h.qc.hint = 255
	if n := h.warm("hint at the sentinel"); n != h.cold {
		h.t.Errorf("%s: a hint at the 255 sentinel filled %d band-0 entries, the cold search %d: the sentinel must not be galloped from",
			h.label, n, h.cold)
	}
	for _, hint := range []int{h.gg0 / 2, h.gg0 - 1, h.gg0} {
		h.qc.hint = hint
		if n := h.warm("hint at or below gg0"); n != h.cold {
			h.t.Errorf("%s: a hint of %d below the interval [%d, 255] filled %d band-0 entries, the cold search %d: a hint below gg0+1 must not be galloped from",
				h.label, hint, h.gg0+1, n, h.cold)
		}
	}
	// The closed form needs the last stride to end inside [gg0+1, 254].
	if d := h.got - (h.gg0 + 1); d >= 1 {
		k := bits.Len(uint(d)) - 1
		if h.gg0+1<<(k+1) < 255 {
			h.qc.hint = h.gg0 + 1
			if n, want := h.warm("hint at gg0+1"), 3+2*k; n != want {
				h.t.Errorf("%s: hint %d, the first gain of [%d, 255], filled %d band-0 entries, a doubling gallop fills %d",
					h.label, h.gg0+1, h.gg0+1, n, want)
			}
		}
	}
}

// TestNoiseOfMatchesNoiseGranule requires quantCache.noiseOf to return, for
// every coding codeGranule makes below global_gain 255, exactly the 39 floats
// noiseGranule measures on it (compared bit for bit), and to decline at 255,
// where the truncation fallback may have zeroed lines the cache rows still
// hold. One cache is reused across all the spectra of a layout with a reset
// and the same xr address between them, so a noise entry that survives reset or
// is keyed by band alone (not by band and exponent) serves a wrong value. After
// each reset a coding of the previous spectrum is still in gc: noiseOf must
// decline it until this cache has coded something.
func TestNoiseOfMatchesNoiseGranule(t *testing.T) {
	truncated := 0
	for _, blk := range bisectBlockTypes {
		lay := layoutFor(blk.bt, 1)
		qc := new(quantCache)
		var xr [576]float64
		var gc granuleCoding
		var noise, want [39]float64
		for _, s := range bisectSweepSpectra() {
			xr = s.xr
			qc.reset(&xr, lay)
			if qc.noiseOf(&gc, lay, &noise) {
				t.Fatalf("%s/%s: noiseOf accepted a coding of another spectrum on a cache that has coded nothing since reset", blk.name, s.name)
			}
			for _, st := range bisectSweepSFStates() {
				for _, budget := range bisectBudgets {
					gc = granuleCoding{blockType: blk.bt, sf: st.sf}
					codeGranule(&xr, budget, lay, &gc, qc)
					if gc.globalGain >= 255 {
						if qc.noiseOf(&gc, lay, &noise) {
							t.Fatalf("%s/%s/%s budget %d: noiseOf accepted a coding at global_gain %d", blk.name, s.name, st.name, budget, gc.globalGain)
						}
						var full [576]int32
						quantizeGranule(&xr, gc.globalGain, &gc.sf, lay, &full)
						if gc.ix != full {
							truncated++
						}
						continue
					}
					if !qc.noiseOf(&gc, lay, &noise) {
						t.Fatalf("%s/%s/%s budget %d: noiseOf declined a coding at global_gain %d", blk.name, s.name, st.name, budget, gc.globalGain)
					}
					noiseGranule(&xr, &gc.ix, gc.globalGain, &gc.sf, lay, &want)
					for b := range lay.nBands {
						if math.Float64bits(noise[b]) != math.Float64bits(want[b]) {
							t.Fatalf("%s/%s/%s budget %d gg %d band %d: noiseOf %v, noiseGranule %v", blk.name, s.name, st.name, budget, gc.globalGain, b, noise[b], want[b])
						}
					}
				}
			}
		}
	}
	if truncated == 0 {
		t.Fatal("no case reached global_gain 255 with its lines truncated; the guard at 255 is not exercised")
	}
}
