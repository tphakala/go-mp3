package enc

// loop.go: the distortion-control outer loop for one granule-channel,
// wrapping codeGranule (the inner global_gain rate loop). codeFrame
// (encoder.go) runs it through Encoder.runOuterLoop once per granule-channel
// with the psymodel's calibrated thresholds, and AppendFrameShortPin
// (frame.go) runs it directly; loop_test.go also exercises it as a pure
// function. Each iteration raises every fixable violating band, each below its
// slen cap by the scalefactor steps its quantization noise at the judged
// pass's global gain needs (a batch band at its cap takes the scalefac_scale
// switch, which is the whole iteration, or a subblock_gain step, which is all
// its short window gets, or is given up), and the loop ends at a futile pass
// or once loopPatience iterations in a row found no better pass.
//
// Adjusting every scalefactor band whose noise exceeds its allowed distortion
// and then repeating the rate loop is the distortion control (outer) loop
// Brandenburg describes ("MP3 and AAC Explained", AES 17th International
// Conference, 1999). The exact step, the futility rule and the patience stop
// are this project's own.

// outerLoopMaxIters bounds one outerLoop call (design decision 6). The
// futility rule, the patience stop, the progress guard and the unfixable set
// end real runs far earlier.
const outerLoopMaxIters = 150

// loopPatience is how many iterations outerLoop runs past its best pass
// before it gives up looking for a better one. A futile pass ends the loop at
// once.
const loopPatience = 2

// preflagReady reports whether every band 11..20 already carries a scf at
// least pretabLong[sfb]: the precondition for the pure preflag
// re-expression (design decision 4), where subtracting pretabLong[sfb]
// from scf[sfb] must never go negative.
func preflagReady(sf *scfState) bool {
	for sfb := 11; sfb < 21; sfb++ {
		if sf.scf[sfb] < pretabLong[sfb] {
			return false
		}
	}
	return true
}

// betterPass reports whether a candidate pass (excess, ratio, over) is a
// STRICT improvement over the current best pass, ordered by smallest
// total excess noise energy, then smallest max-band violation ratio, then
// fewest violating bands (design decision 5). Strict improvement only, so
// among exact ties on all three the earliest pass keeps the crown.
func betterPass(excess, ratio float64, over int, bestExcess, bestRatio float64, bestOver int) bool {
	if excess != bestExcess {
		return excess < bestExcess
	}
	if ratio != bestRatio {
		return ratio < bestRatio
	}
	return over < bestOver
}

// maskingMetrics reduces a granule-channel's per-band noise (already
// computed against xmin, e.g. via noiseGranule) to the three
// candidate-pass quantities betterPass orders by: excess (total
// noise-over-xmin energy summed across violating bands), ratio (the
// worst single-band noise/xmin ratio), and over (the violating-band
// count). The outer loop measures every pass with it, and codeFrame's
// masking-driven budget escalation (Task 3 Step 3) uses it to compare codings
// produced at different budget grants with the exact ordering outerLoop
// trusts within one budget.
func maskingMetrics(noise, xmin *[39]float64, lay *bandLayout) (excess, ratio float64, over int) {
	for sfb := range lay.nBands {
		if noise[sfb] <= xmin[sfb] {
			continue
		}
		over++
		excess += noise[sfb] - xmin[sfb]
		if r := noise[sfb] / xmin[sfb]; r > ratio {
			ratio = r
		}
	}
	return excess, ratio, over
}

// escalateSubblockGain performs one step of the short-granule subblock_gain
// re-expression (design decision 7): raise band w's window by one
// subblock_gain unit (8 quarter-steps, ISO's dequant formula) and give back
// the equivalent scf units from every scf-bearing band in the SAME window,
// so the window's total effective amplification is unchanged except for
// the extra headroom the new ssg step buys band w. The give-back is
// exactly 8/(2*(scalefacScale+1)) scf units per band (2 units at
// scalefacScale 1, 4 at scalefacScale 0), floored at 0 (a band already
// below the give-back keeps whatever headroom it has, it does not go
// negative). amplifyBatch takes it for a short window holding a batch band
// at its slen cap; it is unit-tested directly, without needing a full
// outerLoop run to reach this exact state.
func escalateSubblockGain(sf *scfState, lay *bandLayout, w int) {
	win := lay.win[w]
	sf.subblockGain[win]++
	giveBack := 8 / (2 * (sf.scalefacScale + 1))
	for b := range lay.nScf {
		if lay.win[b] != win {
			continue
		}
		if sf.scf[b] -= giveBack; sf.scf[b] < 0 {
			sf.scf[b] = 0
		}
	}
}

// slenCap returns the largest scalefactor band b can carry: sfMaxLo in the
// slen1 bands, sfMaxHi above them.
func slenCap(b int, lay *bandLayout) int {
	if b >= lay.slen1End {
		return sfMaxHi
	}
	return sfMaxLo
}

// fixableViolators marks in take every scalefactor-bearing band whose noise
// exceeds xmin and that is not marked unfixable, and reports whether there is
// one.
func fixableViolators(noise, xmin *[39]float64, unfixable *[39]bool, lay *bandLayout, take *[39]bool) bool {
	*take = [39]bool{}
	found := false
	for b := range lay.nScf {
		if !unfixable[b] && noise[b] > xmin[b] {
			take[b], found = true, true
		}
	}
	return found
}

// checkPending reports whether the previous iteration's amplification was
// futile: some band marked in pending did not strictly lower its noise below
// pendingNoise. It clears pending.
func checkPending(noise *[39]float64, pending *[39]bool, pendingNoise *[39]float64, lay *bandLayout) (futile bool) {
	for b := range lay.nScf {
		if !pending[b] {
			continue
		}
		pending[b] = false
		if !(noise[b] < pendingNoise[b]) {
			futile = true
		}
	}
	return futile
}

// amplifyBatch applies one iteration's amplification to sf for the bands in
// take, whose noise is noise: the scalefac_scale switch when a batch band sits
// at its slen cap with the scale still 0, otherwise a subblock_gain step for
// each short-granule window holding a batch band at its cap and, for every
// other batch band below its cap, the scalefactor steps exactSteps finds at
// gg, the judged pass's global gain, against the band's xmin (one step at gain
// 255, where qc is not read). A batch band at its cap with no rung left
// becomes unfixable. It marks the bands whose noise the next iteration must
// check in pending (with that noise in pendingNoise), and reports whether it
// took a subblock_gain step.
func amplifyBatch(sf *scfState, take *[39]bool, noise *[39]float64, unfixable, pending *[39]bool, pendingNoise *[39]float64, lay *bandLayout, qc *quantCache, gg int, xmin *[39]float64) (ssg bool) {
	switchScale := false
	if sf.scalefacScale == 0 {
		for b := range lay.nScf {
			if take[b] && sf.scf[b] >= slenCap(b, lay) {
				switchScale = true
				break
			}
		}
	}
	if switchScale {
		odd := sf.scf
		sf.scalefacScale = 1
		for s := range lay.nScf {
			sf.scf[s] = (sf.scf[s] + 1) >> 1
		}
		for b := range lay.nScf {
			if take[b] && odd[b]&1 == 1 {
				pending[b], pendingNoise[b] = true, noise[b]
			}
		}
		return false
	}

	var winDone [3]bool
	if lay.short {
		for b := range lay.nScf {
			if !take[b] || sf.scf[b] < slenCap(b, lay) {
				continue
			}
			if w := lay.win[b]; !winDone[w] && sf.subblockGain[w] < 7 {
				escalateSubblockGain(sf, lay, b)
				winDone[w] = true
				ssg = true
			}
		}
	}
	next := 0
	for b := range lay.nScf {
		off, w := next, lay.width[b]
		next += w
		switch {
		case !take[b], lay.short && winDone[lay.win[b]]:
		case sf.scf[b] < slenCap(b, lay):
			sf.scf[b] += exactSteps(qc, b, off, w, sf, lay, gg, xmin[b])
			pending[b], pendingNoise[b] = true, noise[b]
		default:
			unfixable[b] = true
		}
	}
	return ssg
}

// exactSteps returns how many scalefactor steps d to raise band b (lines
// [off, off+w)) by, for a state sf with the band below its slen cap: the
// smallest d >= 1 whose quantization noise at gg, the global gain of the pass
// just judged, is at most xmin, read and filled through qc (bandNoiseAt). The
// step d = cap - scf[b] is never probed: the band reaches its cap whether or
// not it meets xmin there, so the result is that distance when no smaller step
// meets it.
//
// A probe whose row would clip at gg (gg below the band's minimum gain at that
// amplification, minGainHit or fillMinGain) ends the search at the cap: such a row
// measures clipping error, not quantization noise, codeGranule never codes it
// (it starts at minGain), and every larger step clips too, since the minimum
// gain never falls as the amplification rises. At gain 255 there is nothing to
// probe and the band takes one step.
//
// The raised bands cost bits, so the next pass usually codes at a higher gain
// than gg and a band can still miss its threshold; the next iteration
// continues from there.
func exactSteps(qc *quantCache, b, off, w int, sf *scfState, lay *bandLayout, gg int, xmin float64) int {
	if gg >= 255 {
		return 1
	}
	lim := slenCap(b, lay) - sf.scf[b]
	step := 2 * (sf.scalefacScale + 1)
	e := sf.bandExtraQuarters(b, lay)
	for d := 1; d < lim; d++ {
		ed := e + d*step
		g, ok := qc.minGainHit(b, ed)
		if !ok {
			g = qc.fillMinGain(b, ed)
		}
		if g > gg {
			break
		}
		if qc.bandNoiseAt(b, off, w, quantGainBase+ed-gg-qMin) <= xmin {
			return d
		}
	}
	return lim
}

// outerLoop runs the distortion-control loop for one granule-channel:
// repeatedly it (a) picks scalefac_compress for the current scalefactor state
// and runs the inner rate loop (codeGranule) within budget-part2, (b) measures
// per-band noise against xmin, (c) ends at the best pass if the previous
// iteration's amplification did not lower the noise of every band it raised,
// (d) keeps the best pass seen so far (betterPass), and (e) amplifies every
// fixable violator, re-expressing with preflag once all upper bands cover
// pretab. It follows five rules.
//
// Batch: every iteration amplifies all the bands that carry a scalefactor,
// have noise above their threshold and are not marked unfixable
// (fixableViolators).
//
// Exact step: a batch band below its slen cap rises by the smallest number of
// scalefactor steps whose cached quantization noise, at the global gain of
// the pass just judged, meets its threshold, or to its cap when none does
// (exactSteps).
//
// Futility: a pass is futile when any band the previous iteration amplified
// did not strictly lower its noise. A band can anchor minGlobalGain: raising
// it raises the minimum global gain by the same amount, so its own noise
// cannot fall while every other band's can only worsen. A futile pass ends
// the loop at the best pass and is never kept itself. Keeping it would let
// betterPass, which counts only noise above xmin, trade the coded detail of
// bands below their threshold for less excess in the amplified ones.
//
// Rungs: when a batch band sits at its slen cap and scalefac_scale is still
// 0, the iteration does only the scalefac_scale switch (ceil halving of every
// scalefactor), and checks for futility only the batch bands with an odd
// scalefactor, whose amplification the switch raised. On a short granule, a
// window holding a batch band at its cap gets one subblock_gain step
// (escalateSubblockGain) and nothing else that iteration; a batch band at its
// cap with no rung left becomes unfixable.
//
// Patience: the loop stops once loopPatience iterations in a row found no new
// best pass. The check runs before the amplification, so nothing is amplified
// for a pass that would not be coded.
//
// The loop also exits on zero violations, no fixable band, the iteration
// cap, part2 starving the budget, or the strict progress guard: when the
// effective per-band amplification (bandExtraQuarters over the coding bands
// 0..nBands-1) is unchanged from the previous iteration, it breaks. The next
// pass would code the same state again and then find no fixable violator, so
// the guard only saves that coding.
//
// gc is caller-owned working state that every pass overwrites; on return it
// holds the best pass, if one was coded. best is caller-owned scratch (the
// Encoder preallocates a single reusable buffer) that the loop never allocates
// into, only copies gc's value in and back out of. qc is the quantization
// cache: outerLoop resets it for xr and lay on entry and shares it across its
// iterations (xr never changes inside a call, and the cache is keyed by band
// and quantizer exponent, so scalefactor changes between iterations reuse what
// they can).
// The returned iteration count feeds tests and diagnostics.
func outerLoop(xr *[576]float64, xmin *[39]float64, budgetBits int, lay *bandLayout, gc, best *granuleCoding, qc *quantCache) (iters int) {
	qc.reset(xr, lay)
	var sf scfState
	var unfixable [39]bool

	// prevExtra starts at an unreachable sentinel (bandExtraQuarters never
	// returns negative) so the first iteration's progress-guard check never
	// trips: extra != prevExtra unconditionally on iteration 1.
	var prevExtra [39]int
	for s := range lay.nBands {
		prevExtra[s] = -1
	}

	bestSet := false
	var bestExcess, bestRatio float64
	var bestOver, bestIter int

	// pending marks the bands the previous iteration amplified, pendingNoise
	// their noise just before; this iteration checks them.
	var pending [39]bool
	var pendingNoise [39]float64
	// ssgJustApplied exempts the iteration after a subblock_gain step from the
	// progress guard: escalateSubblockGain leaves every band's
	// bandExtraQuarters unchanged by construction, so without the exemption
	// the guard would end the loop before the freed headroom is spent.
	ssgJustApplied := false

	for iters = 1; iters <= outerLoopMaxIters; iters++ {
		var extra [39]int
		for s := range lay.nBands {
			extra[s] = sf.bandExtraQuarters(s, lay)
		}
		if extra == prevExtra && !ssgJustApplied {
			break // strict progress guard: the last iteration changed nothing
		}
		prevExtra = extra

		gc.sf = sf
		idx, part2, ok := chooseScalefacCompress(&gc.sf, 0, lay)
		if !ok || part2 >= budgetBits {
			break
		}
		gc.scfCompress, gc.part2Bits = idx, part2
		codeGranule(xr, min(budgetBits, maxPart23Length)-part2, lay, gc, qc)
		var noise [39]float64
		qc.noiseFor(xr, gc, lay, &noise)

		if checkPending(&noise, &pending, &pendingNoise, lay) {
			break // futile: the best pass stands
		}

		excess, ratio, over := maskingMetrics(&noise, xmin, lay)
		if !bestSet || betterPass(excess, ratio, over, bestExcess, bestRatio, bestOver) {
			*best = *gc
			bestSet, bestIter = true, iters
			bestExcess, bestRatio, bestOver = excess, ratio, over
		}
		// A pass with over == 0 was just accepted: its excess is 0 and every
		// earlier pass had over >= 1, or it is the first pass.
		if over == 0 {
			return iters // gc holds the winning (best) pass
		}

		if iters+1-bestIter > loopPatience { // the next pass is not worth coding
			break
		}
		var take [39]bool
		if !fixableViolators(&noise, xmin, &unfixable, lay, &take) {
			break // every remaining violator is unfixable
		}
		ssgJustApplied = amplifyBatch(&sf, &take, &noise, &unfixable, &pending, &pendingNoise, lay, qc, gc.globalGain, xmin)

		if !lay.short && sf.preflag == 0 && preflagReady(&sf) {
			sf.preflag = 1
			for sfb := 11; sfb < 21; sfb++ {
				sf.scf[sfb] -= pretabLong[sfb]
			}
		}
	}

	if bestSet {
		*gc = *best
	}
	return iters
}
