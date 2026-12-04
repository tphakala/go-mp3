package enc

// loopfast.go: CoderFast's outer loop. It shares everything with outerLoop
// (loop.go) except how it amplifies: outerLoop raises one scalefactor band per
// iteration, outerLoopFast raises a batch of the worst violators at once and
// sizes the batch from what the previous batch achieved, and it stops once
// fastLoopPatience iterations in a row found no better pass, or
// fastStallPatience once the loop has stalled.
//
// Adjusting every scalefactor band whose noise exceeds its allowed distortion
// and then repeating the rate loop is the distortion control (outer) loop
// Brandenburg describes ("MP3 and AAC Explained", AES 17th International
// Conference, 1999). Sizing the batch by halving it after a futile step and
// doubling it after an improving one, and the patience stop, are this
// project's own.

// fastLoopPatience is how many iterations outerLoopFast runs past its best
// pass before it gives up looking for a better one, until the stall rule
// lowers it; the Encoder passes it as outerLoopFast's patience.
const fastLoopPatience = 16

// fastStallCheck and fastStallPatience are the stall rule: at iteration
// fastStallCheck, a call whose best pass still has at least as many bands over
// their threshold as its first pass stops fastStallPatience iterations after
// its last improvement instead of after patience. Such a call has usually
// stopped converging, and the rule trades the excess it might still remove for
// the codings it would spend. It also stops calls that would have reached no
// band over threshold later, and the escalation then codes those again from
// the start.
const (
	fastStallCheck    = 10
	fastStallPatience = 4
)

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
// toward the lowest band index, as in worstViolator, so the batch for n == 1
// is worstViolator's band.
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
// each short-granule window holding a batch band at its cap and a scalefactor
// step for every other batch band below its cap. A batch band at its cap with
// no rung left becomes unfixable. It marks the bands whose noise the next
// iteration must check in pending (with that noise in pendingNoise), and
// reports whether it took a subblock_gain step.
func amplifyBatch(sf *scfState, take *[39]bool, noise *[39]float64, unfixable, pending *[39]bool, pendingNoise *[39]float64, lay *bandLayout) (ssg bool) {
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
	for b := range lay.nScf {
		switch {
		case !take[b], lay.short && winDone[lay.win[b]]:
		case sf.scf[b] < slenCap(b, lay):
			sf.scf[b]++
			pending[b], pendingNoise[b] = true, noise[b]
		default:
			unfixable[b] = true
		}
	}
	return ssg
}

// outerLoopFast is CoderFast's distortion-control loop for one
// granule-channel. Its inputs, outputs, caller-owned scratch and memo use are
// outerLoop's (see its doc comment); it differs in four rules.
//
// Batch: every iteration amplifies the batch worst fixable violators
// (worstViolators) instead of one. The batch starts at 1, so the loop opens
// exactly as outerLoop does, doubles (up to lay.nScf) after a pass that beats
// the best pass so far, and halves (down to 1) after a futile pass. Starting
// with every violator at once amplifies before the effect on the other bands
// has been measured: the global gain rises, and bands that were below their
// threshold can lose nonzero lines, which betterPass (it counts only noise
// above xmin) does not count against a pass.
//
// Futility: a pass is futile when any band the previous iteration amplified
// did not strictly lower its noise. A futile pass is never kept as the best
// pass, and the loop rolls back to the best pass. A band is marked unfixable
// only when it was amplified alone (batch 1), the case outerLoop's futility
// check handles: inside a larger batch a band that did not improve may only
// have been pushed down by the gain the rest of the batch cost. Keeping a
// futile pass would let betterPass, which counts only noise above xmin, trade
// the coded detail of bands below their threshold for less excess in the
// amplified ones.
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
// best pass, on top of outerLoop's exits. The Encoder passes
// fastLoopPatience; tests pass other values.
//
// Stall: at iteration fastStallCheck, when the best pass so far has at least
// as many bands over their threshold as the first pass (it has made no
// progress on that count), patience drops to fastStallPatience if it was
// larger. The rule reads only this call's own passes and compares integers, so
// the loop stays a pure function of its inputs.
func outerLoopFast(xr *[576]float64, xmin *[39]float64, budgetBits int, lay *bandLayout, gc, best *granuleCoding, qc *quantCache, memo *codingMemo, patience int) (iters int) {
	qc.reset(xr, lay)
	memo.begin(xr, lay)
	var sf scfState
	var unfixable [39]bool

	// prevExtra starts at an unreachable sentinel, as in outerLoop.
	var prevExtra [39]int
	for s := range lay.nBands {
		prevExtra[s] = -1
	}

	bestSet := false
	var bestExcess, bestRatio float64
	var bestOver, bestIter int
	firstOver := -1 // bands over their threshold in the first pass

	// pending marks the bands the previous iteration amplified, pendingNoise
	// their noise just before; this iteration checks them.
	var pending [39]bool
	var pendingNoise [39]float64
	batch := 1
	lastBatch := 0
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
			break // strict progress guard, as in outerLoop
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
		fromMemo := memo.codeOrRecall(xr, huffBudget, lay, gc, qc, &noise)

		futile := checkPending(&noise, &pending, &pendingNoise, lastBatch == 1, &unfixable, lay)

		excess, ratio, over := maskingMetrics(&noise, xmin, lay)
		if iters == 1 {
			firstOver = over
		}
		if iters == fastStallCheck && bestSet && bestOver >= firstOver {
			patience = min(patience, fastStallPatience)
		}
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

		var take [39]bool
		n := worstViolators(&noise, xmin, &unfixable, lay, batch, &take)
		if n == 0 {
			break // every remaining violator is unfixable
		}
		lastBatch = n

		ssgJustApplied = amplifyBatch(&sf, &take, &noise, &unfixable, &pending, &pendingNoise, lay)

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
