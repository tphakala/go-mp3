package enc

// loop.go: the distortion-control outer loop for one granule-channel,
// wrapping codeGranule (the inner global_gain rate loop). codeFrame
// (encoder.go) runs it through Encoder.runOuterLoop once per granule-channel
// with the psymodel's calibrated thresholds, and AppendFrameShortPin
// (frame.go) runs it directly; loop_test.go also exercises it as a pure
// function. Each iteration raises a batch of the worst violating bands, each
// below its slen cap by the scalefactor steps its quantization noise at the
// judged pass's global gain needs (a batch band at its cap takes the
// scalefac_scale switch, which is the whole iteration, or a subblock_gain
// step, which is all its short window gets, or is given up), sizes the batch
// from what the previous batch achieved, and stops once patience iterations
// in a row found no better pass.
//
// Adjusting every scalefactor band whose noise exceeds its allowed distortion
// and then repeating the rate loop is the distortion control (outer) loop
// Brandenburg describes ("MP3 and AAC Explained", AES 17th International
// Conference, 1999). Sizing the batch by halving it after a futile step and
// doubling it after an improving one, the exact step, and the patience stop
// are this project's own.

// outerLoopMaxIters bounds one outerLoop call (design decision 6). The
// patience stop, the progress guard and the unfixable set end real runs far
// earlier; the coding memo's arrays are sized by it (loopmemo.go).
const outerLoopMaxIters = 150

// loopPatience is how many iterations outerLoop runs past its best pass
// before it gives up looking for a better one; the Encoder passes it as
// outerLoop's patience. At 2 no amplification follows a futile pass: the
// loop stops at the latest on the second iteration past its best pass, which
// is the rollback revisit when the futile pass came right after the best one,
// so a futile pass ends the loop at its best pass.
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

// worstViolators marks in take the n fixable scalefactor-bearing bands with
// the largest noise/xmin ratio among the bands whose noise exceeds xmin, and
// returns how many it marked (fewer than n when fewer violate). Ties break
// toward the lowest band index.
func worstViolators(noise, xmin *[39]float64, unfixable *[39]bool, lay *bandLayout, n int, take *[39]bool) int {
	*take = [39]bool{}
	got := 0
	for got < n {
		best := -1
		bestRatio := 0.0
		for b := range lay.nScf {
			if take[b] || unfixable[b] || noise[b] <= xmin[b] {
				continue
			}
			if ratio := noise[b] / xmin[b]; ratio > bestRatio {
				bestRatio = ratio
				best = b
			}
		}
		if best < 0 {
			break
		}
		take[best] = true
		got++
	}
	return got
}

// checkPending reports whether the previous iteration's amplification was
// futile: some band marked in pending did not strictly lower its noise below
// pendingNoise. It clears pending. A futile band is marked unfixable only when
// alone is set, that is when the previous batch held one band.
func checkPending(noise *[39]float64, pending *[39]bool, pendingNoise *[39]float64, alone bool, unfixable *[39]bool, lay *bandLayout) (futile bool) {
	for b := range lay.nScf {
		if !pending[b] {
			continue
		}
		pending[b] = false
		if !(noise[b] < pendingNoise[b]) {
			futile = true
			if alone {
				unfixable[b] = true
			}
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
// per-band noise against xmin (a state this call has already coded recalls
// its noise from the memo instead), (c) checks whether the previous
// iteration's amplification lowered the noise of the bands it raised, (d)
// keeps the best pass seen so far (betterPass), and (e) amplifies a batch of
// the worst fixable violators, re-expressing with preflag once all upper
// bands cover pretab. It follows five rules.
//
// Batch: every iteration amplifies the batch worst fixable violators
// (worstViolators). The batch starts at lay.nScf, so the first amplification
// takes every fixable violator, doubles (up to lay.nScf) after a pass that
// beats the best pass so far, and halves (down to 1) after a futile pass.
//
// Exact step: a batch band below its slen cap rises by the smallest number of
// scalefactor steps whose cached quantization noise, at the global gain of
// the pass just judged, meets its threshold, or to its cap when none does
// (exactSteps). That gain comes from codeOrRecall, so a pass recalled from the
// memo steps from its own coding's gain, not from the gain gc was left at.
//
// Futility: a pass is futile when any band the previous iteration amplified
// did not strictly lower its noise. A band can anchor minGlobalGain: raising
// it raises the minimum global gain by the same amount, so its own noise
// cannot fall while every other band's can only worsen. A futile pass is
// therefore never kept as the best pass, and the loop rolls back to the best
// pass. A band is marked unfixable only when it was amplified alone (batch
// 1), where its failure to improve is its own: inside a larger batch a band
// that did not improve may only have been pushed down by the gain the rest of
// the batch cost. Keeping a futile pass would let betterPass, which counts
// only noise above xmin, trade the coded detail of bands below their
// threshold for less excess in the amplified ones.
//
// Rungs: when a batch band sits at its slen cap and scalefac_scale is still
// 0, the iteration does only the scalefac_scale switch (ceil halving of every
// scalefactor), and checks for futility only the batch bands with an odd
// scalefactor, whose amplification the switch raised. On a short granule, a
// window holding a batch band at its cap gets one subblock_gain step
// (escalateSubblockGain) and nothing else that iteration; a batch band at its
// cap with no rung left becomes unfixable.
//
// Patience: the loop stops once patience iterations in a row found no new
// best pass, and does not amplify for a pass that check would stop before
// coding it. The Encoder passes loopPatience (2). At that value no
// amplification follows a futile pass, so every amplification takes every
// fixable violator, and the batch halving and the marking of a band amplified
// alone as unfixable only act at the longer patience values tests pass.
//
// The loop also exits on zero violations, no fixable band, the iteration
// cap, part2 starving the budget, or the strict progress guard: when the
// effective per-band amplification (bandExtraQuarters over the coding bands
// 0..nBands-1) is unchanged from the previous iteration, it breaks rather than
// measure identical noise again.
//
// gc is caller-owned working state: every pass sets its sf, scfCompress and
// part2Bits; a pass the memo does not serve also overwrites its coding, and a
// served pass leaves it stale until that pass is accepted or ends the loop and
// is coded again. best is caller-owned scratch (the Encoder preallocates a
// single reusable buffer) that the loop never allocates into, only copies gc's
// value in and back out of. qc is the quantization cache: outerLoop resets it
// for xr and lay on entry and shares it across its iterations (xr never
// changes inside a call, and the cache is keyed by band and quantizer
// exponent, so scalefactor changes between iterations reuse what they can).
// memo is the coding memo: outerLoop begins it on entry, records the noise of
// every scalefactor state it codes, and takes the noise of a state it reaches
// again from there instead of coding and measuring it a second time (it codes
// that state again only when the pass is accepted or ends the loop); nil
// disables it, with the same result. The returned iteration count feeds tests
// and diagnostics, and counts an iteration served from the memo like any
// other.
func outerLoop(xr *[576]float64, xmin *[39]float64, budgetBits int, lay *bandLayout, gc, best *granuleCoding, qc *quantCache, memo *codingMemo, patience int) (iters int) {
	qc.reset(xr, lay)
	memo.begin(xr, lay)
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
	batch := lay.nScf
	lastBatch := 0
	// ssgJustApplied exempts the iteration after a subblock_gain step from the
	// progress guard: escalateSubblockGain leaves every band's
	// bandExtraQuarters unchanged by construction, so without the exemption
	// the guard would end the loop before the freed headroom is spent.
	ssgJustApplied := false

	for iters = 1; iters <= outerLoopMaxIters; iters++ {
		if bestSet && iters-bestIter > patience {
			break
		}
		var extra [39]int
		for s := range lay.nBands {
			extra[s] = sf.bandExtraQuarters(s, lay)
		}
		if extra == prevExtra && !ssgJustApplied {
			break // strict progress guard: the last iteration changed nothing
		}
		ssgJustApplied = false
		prevExtra = extra

		gc.sf = sf
		idx, part2, ok := chooseScalefacCompress(&gc.sf, 0, lay)
		if !ok || part2 >= budgetBits {
			break
		}
		huffBudget := min(budgetBits, maxPart23Length) - part2
		gc.scfCompress, gc.part2Bits = idx, part2

		var noise [39]float64
		gain, fromMemo := memo.codeOrRecall(xr, huffBudget, lay, gc, qc, &noise)

		futile := checkPending(&noise, &pending, &pendingNoise, lastBatch == 1, &unfixable, lay)

		excess, ratio, over := maskingMetrics(&noise, xmin, lay)
		accept := !futile && (!bestSet || betterPass(excess, ratio, over, bestExcess, bestRatio, bestOver))
		if fromMemo && (accept || over == 0) {
			memo.recode(xr, huffBudget, lay, gc, qc)
		}
		improved := false
		if accept {
			*best = *gc
			improved = bestSet
			bestSet = true
			bestIter = iters
			bestExcess, bestRatio, bestOver = excess, ratio, over
		}
		// A futile pass never reaches this return: a band is pending only when
		// worstViolators took it with noise above xmin (amplifyBatch registers
		// only batch bands, at the noise it was taken at), a futile check means
		// that noise did not fall, and xmin is fixed for the call, so the band
		// is still over its threshold and over >= 1. A pass with over == 0
		// therefore was accepted: its excess is 0, below that of any best pass
		// (which has over >= 1, or the loop would have returned), or it is the
		// first pass.
		if over == 0 {
			return iters // gc holds the winning (best) pass
		}

		if futile {
			batch = max(1, lastBatch/2)
			if sf != best.sf {
				sf = best.sf
				continue
			}
		} else if improved {
			batch = min(lay.nScf, 2*batch)
		}

		// The pass this amplification leads to would be stopped by the
		// patience check before it is coded, so stop before amplifying.
		if iters+1-bestIter > patience {
			break
		}
		var take [39]bool
		n := worstViolators(&noise, xmin, &unfixable, lay, batch, &take)
		if n == 0 {
			break // every remaining violator is unfixable
		}
		lastBatch = n

		ssgJustApplied = amplifyBatch(&sf, &take, &noise, &unfixable, &pending, &pendingNoise, lay, qc, gain, xmin)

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
