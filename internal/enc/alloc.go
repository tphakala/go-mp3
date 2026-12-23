package enc

import (
	"math"
	"slices"
)

// This file divides a frame's bits between its bands. One factor per frame sets the
// noise of every band of every granule-channel in proportion to the band's target,
// so the bits go where a common noise-to-mask ratio needs them, across bands,
// channels and granules alike, and the reservoir keeps that factor steady from frame
// to frame. The scalefactors come from a closed form of the quantizer's noise, so no
// coding is made to measure noise: codings only count bits, in the search for the
// frame's gains.
//
// The target. Taking the average noise-to-mask ratio as the distortion to minimize is a
// criterion of the literature (Aggarwal et al. 2006, Voran 1997; see PROVENANCE.md). The
// rule here is the project's own. A line costs the same bits in any band, but a
// wide band has more of them to a Bark, so the noise a band is allowed over its
// masking threshold xmin grows with its lines per Bark. Half of the target is that,
// the other half the band's share of a flat spectrum with the frame's energy, both as
// a logarithm:
//
//	log2 n = (log2 xmin + log2 linesPerBark)/2 + (log2 lines + log2 energy)/2 + factor
//
// A short block gets shortLess steps less. It codes an attack, and its noise reaches the
// samples before the attack, where nothing masks it; the thresholds hold for noise that
// sounds together with what masks it. The window an attack falls in gets less again, by what
// the attack rises over attackFrom: up to there the noise is about as loud as what sounds
// before the attack.
//
// The closed form. The power-law quantizer rounds y = (|x| s)^(3/4), s = 2^(q/4), to
// an integer. An error uniform in +-1/2 has the variance 1/12 and dx/dy is
// 4/3 |x|^(1/4) s^(-3/4), so the noise of a band is about
//
//	n = 4/27 s^(-3/2) sum |x|^(1/2)
//
// and the exponent that gives the noise n is q = 8/3 log2(4/27 sum |x|^(1/2) / n).
// The quantizer's exponent q is quantGainBase - global_gain plus the band's
// amplification in quarter-steps (bandExtraQuarters).
//
// Presence. A rule about noise alone lets a band whose lines lie near its
// target fall silent in one granule and return in the next. So a band whose largest
// line reaches a level that follows the running loudness and the factor
// (allocator.presence) asks for at least the exponent that codes that line and a few steps
// more. The gains can still take the band below it: a frame short of bits can use up
// those steps with its common offset, and a granule-channel that fills part_2_3_length
// with its own gain.
const (
	log2Form = -0x1.60964p+01 // log2(4/27)

	// The factor counts facPerLog2 steps to a power of two of noise energy. One
	// step of global_gain changes the noise by s^(-3/2), which is facPerGain steps.
	facPerLog2 = 4
	facPerGain = 1.5
	shortLess  = 8    // 6 dB
	attackFrom = 20   // 15 dB
	attackMost = 16   // 12 dB
	facFloor   = -100 // here more bits buy nothing: recordings reach -80 at 320 kbps mono
	facCeil    = 60
	facShare   = 0.1  // how far one frame moves the running factor to its own
	emptyShare = 0.3  // the same when it wants more bits than the reservoir has: the factor cannot be kept
	facLeak    = 0.05 // how far the factor falls every frame: where it costs no bits it must not stay high

	// A frame that ends more than farSteps gain steps from the running factor is coded at a
	// factor of its own (settle). A common offset moves the noise of all bands alike, but the
	// scalefactors and the presence level would still be those of the running factor, and a
	// presence level too high or too low loses the high bands.
	farSteps = 5

	energyShare = 0.02 // weight of the newest frame in the running mean energy

	// The presence level lies presenceDrop below ten times the running mean
	// magnitude at the factor presenceFac, and moves with the amplitude of the noise
	// the factor allows. At presenceFac a present band gets presenceSteps exponent
	// steps more than its largest line needs, and presenceRate steps more for each
	// step the factor lies below that, down to presenceEnd.
	presenceTen   = 0x1.a934fp+01  // log2(10)
	presenceDrop  = 0x1.1f03bcp+03 // 54 dB as log2 of a magnitude
	presenceFac   = -20
	presenceEnd   = -50
	presenceSteps = 2
	presenceRate  = 0.3

	// Scalefactors may take this part of a frame's target at the factor its search starts from;
	// those of the factors settle moves to are not judged again. Where they would take more
	// (mostly stereo up to 56 kbps and mono at 32, or a frame that has to refill the
	// reservoir), their bits are worth more as lines, above all to tones. Against 0.4, ViSQOL
	// rates stereo music higher from 32 to 48 kbps; PEAQ rates tracks at 48 kHz higher, and
	// those at 44.1 kHz 0.15 grades lower at 48 kbps.
	scaleShare = 0.25

	reservoirTarget = 0.8  // the fill the budget steers to
	reservoirPull   = 0.15 // the part of the distance to it that one frame makes up
	demandShare     = 0.8  // the part of a demand's distance from the mean the budget follows

	// A granule-channel with less than this part of the level around it is masked by what is
	// louder, and what it does not ask for is what an attack needs: reach does not lower the
	// factor for it. The level of a loud frame counts for the ones after it too, times
	// loudFade in each: 24 dB less in about 200 ms.
	quietShare = 0.25
	loudFade   = 0.5

	noExponent = math.MinInt32 // the exponent of a band that is not coded
	maxGain    = 254           // the largest global_gain asked for; the scan alone goes to 255
	gainSilent = 210           // global_gain of a granule-channel without a coded line

	// minThreshold stands in for a threshold of 0, which the psychoacoustic model
	// never returns.
	minThreshold = 0x1p-200
)

// allocator is what the division of the bits keeps between frames, and its scratch.
type allocator struct {
	store  [4]allocGC
	gc     []allocGC // the granule-channels of the frame, indexed g*nch+ch
	level  float64   // the frame's energy per line
	loud   float64   // that of the loudest frame up to it, times loudFade for every frame since
	energy float64   // running mean energy per line
	fac    float64   // running factor
	at     float64   // the factor the frame's bases and scalefactors are for (prepare)
	idle   float64   // a factor that leaves too little of the frame to code (lower)
	offset int       // where the next search looks after 0: gain steps from the running factor (a lowered frame takes them from its own)
	primed bool      // a frame with signal has set energy and fac
}

// allocGC is one granule-channel of the frame being coded.
type allocGC struct {
	ls     loopSpectrum
	xmin   *[39]float64
	gc     *granuleCoding
	less   [3]float64 // steps less noise for each window of a short block, 0 for a long one
	base   int        // the global_gain the frame's factor asks for
	even   int        // the same without scalefactors: for the mean exponent of the coded bands
	active bool       // some band is coded
	heard  bool       // some line is over its band's threshold, and no louder sound around masks it
	fit    codingFit  // what is known about the coding in gc

	over, under keptCoding // at the offsets that enclose the target (allocator.search)

	codings int // how often this frame coded it, for the tests
}

// codingFit says for which gains a coding answers (allocGC.code).
type codingFit struct {
	coded int // the global_gain it is coded at, -1 before the first coding

	// full says that the last coding did not fit part_2_3_length at the gain asked for:
	// no gain from asked up to coded does. It outlives coded, because the next
	// spectrum is likely full too; there it only chooses the way to the coding.
	full  bool
	asked int
}

// keptCoding is a coding to go back to, with what allocGC knows about it.
type keptCoding struct {
	gc  granuleCoding
	fit codingFit
}

// allocate codes the nGC granule-channels of the frame into e.gr from the spectra in
// e.xr, the thresholds in e.xminXr and the attacks in e.attacks; energy is what the
// psychoacoustic model gives for the lines of each. It codes the frame without
// scalefactors when those it starts with would take too much of its bits (scaleShare), and
// when the coding with those it ends with has no line or does not fit. The codings sum to at
// most hi bytes. They aim at lo bytes at least, which the frame spends in any case; what they
// stay below that, for want of lines or room in part_2_3_length or by the slack of the
// search, is padding.
func (e *Encoder) allocate(nGC, area, capBytes, lo, hi int, energy [4]float64) {
	al := &e.alloc
	al.gc = al.store[:nGC]
	al.loud *= loudFade
	signal, sum := false, 0.0
	for i := range nGC {
		g, ch := i/e.nch, i%e.nch
		a := &al.gc[i]
		a.xmin, a.gc, a.codings = &e.xminXr[g][ch], &e.gr[g][ch], 0
		a.ls.reset(&e.xr[g][ch], layoutFor(e.bt[g][ch], e.srIndex))
		a.less = [3]float64{}
		signal = signal || a.ls.top != [40]float32{}
		sum += energy[i]
	}
	if !signal {
		for i := range nGC {
			al.gc[i].silence()
		}
		// Silence says nothing about what follows it. What precedes it can: the factor stays,
		// but one above that of a new stream goes back to it, or hits with silence between
		// them would drive it up.
		al.fac += float64(facShare * min(presenceFac-al.fac, 0))
		return
	}
	al.idle = math.Inf(1)
	al.level = max(sum/float64(576*nGC), 0x1p-100)
	al.loud = max(al.loud, al.level)
	for i := range nGC {
		a := &al.gc[i]
		a.heard = energy[i] >= float64(576*quietShare*al.loud) && a.overThreshold()
	}
	first := !al.primed
	if first {
		al.primed, al.energy, al.fac = true, al.level, presenceFac
	}
	al.energy += float64(energyShare * (al.level - al.energy))

	mean := area * 8
	if first {
		// There is no factor to go on: find the one that codes this frame in its own area. A stream
		// often opens with an attack, and the factor is that of the sound after it, so
		// what a short block gets on top does not count yet.
		al.prepare(al.fac)
		al.reach()
		al.settle(0, mean, mean)
		al.idle = math.Inf(1)
		al.fac = al.at
	}
	for i := range nGC {
		al.gc[i].less = e.shortBlockLess(i/e.nch, i%e.nch)
	}
	al.prepare(al.fac)
	al.reach()
	// aim returns the bits for a frame that takes demand at the factor.
	aim := func(demand int) int {
		fill := float64(e.resv.occ*8) - float64(reservoirTarget*float64(capBytes*8))
		budget := float64(mean) + float64(reservoirPull*fill) + float64(demandShare*float64(min(demand, 4*mean)-mean))
		return min(max(int(budget), lo*8, mean/4), hi*8)
	}
	target, d := aim(al.code(0)), 0.0
	shaped := float64(al.scaleBits()) <= float64(scaleShare*float64(target))
	if shaped {
		d, al.offset = al.settle(al.offset, target, hi*8)
		bits := al.bits()
		shaped = bits > 0 && bits <= hi*8
	}
	if !shaped { // code without scalefactors, which demands less at the same factor
		for i := range nGC {
			a := &al.gc[i]
			a.setScale(&scfState{})
			a.base = a.even
		}
		target = aim(al.code(0))
		d, al.offset = al.search(al.offset, target, hi*8)
		d, al.offset = al.since(d, al.offset)
		if al.bits() == 0 {
			al.codeLoudest(max(target, mean/2), hi*8)
		}
	}
	for i := range nGC {
		if a := &al.gc[i]; a.gc.ri.bits == 0 {
			a.silence()
		}
	}

	// A factor found for this frame alone moves the running one only by its share.
	share := facShare
	if d > 0 && target == hi*8 {
		share = emptyShare
	}
	al.fac = moved(al.fac, d, share)
}

// shortBlockLess returns how many steps less noise than the target each window of
// granule-channel (g, ch) gets: none in a long block.
func (e *Encoder) shortBlockLess(g, ch int) (less [3]float64) {
	if e.bt[g][ch] != blockShort {
		return less
	}
	for w := range less {
		rise := e.attacks[ch][g][w]
		if e.msFrame { // an attack in either channel is in the mid and the side signal
			rise = max(e.attacks[0][g][w], e.attacks[1][g][w])
		}
		less[w] = shortLess
		if rise > 0 {
			less[w] += min(max(float64(facPerLog2*plog2(rise))-attackFrom, 0), attackMost)
		}
	}
	return less
}

// settle codes the frame close to target bits, as search does, and returns its distance from
// the factor in gain steps and where the next frame looks first after 0; this one looks at
// offset. While that is more than farSteps, it moves the factor there and codes the frame
// again, unless the ends of the factor leave less than half of the move, or the factor there
// is known to leave too little to code. It lowers one that codes nothing of the frame. Where
// the presence rule sets the exponents, or a band's lines appear all at once, they do not
// follow the factor: then a move does not halve the offset, and the distance is what it was
// before that move. A frame that stays short of target at a finer gain is as far as it gets:
// one step more takes too many bits at once, and that is no distance from the factor. A move
// that leaves nothing to code is taken back.
func (al *allocator) settle(offset, target, limit int) (distance float64, next int) {
	for al.at > facFloor && !al.anyActive() {
		al.lower(facPerGain * 2 * slack) // nothing is over its threshold, and that can be far
	}
	d, at := al.search(offset, target, limit)
	distance, next = al.since(d, at)
	for math.Abs(d) > farSteps && (d > 0 || near(al.bits(), target)) {
		last, was := math.Abs(d), al.at
		to := moved(was, d, 1)
		if to >= al.idle || math.Abs(to-was) < facPerGain/2*last {
			break
		}
		al.prepare(to)
		if !al.anyActive() {
			al.prepare(was)
			al.search(at, target, limit)
			break
		}
		if d, at = al.search(0, target, limit); math.Abs(d) > last/2 {
			break
		}
		distance, next = al.since(d, at)
	}
	return distance, next
}

// since counts from the running factor what search returned at the frame's own.
func (al *allocator) since(d float64, at int) (distance float64, next int) {
	off := float64((al.at - al.fac) * (1 / facPerGain))
	return d + off, at + int(math.Round(off))
}

// reach lowers the frame's factor until two granule-channels have a band to code, where two
// or more are heard. The bands of loud noise come and go together: at the running factor a
// frame may have next to none by chance, ask for few bits and get them, and lose what the
// frames around it keep.
func (al *allocator) reach() {
	for al.at > facFloor && al.lone() {
		al.lower(facPerGain)
	}
}

// lower takes step off the frame's factor, which leaves too little of the frame to code.
func (al *allocator) lower(step float64) {
	al.idle = al.at
	al.prepare(max(al.at-step, facFloor))
}

// lone reports whether at most one granule-channel has a band to code, though more are heard.
func (al *allocator) lone() bool {
	heard, active := 0, 0
	for i := range al.gc {
		if al.gc[i].heard {
			heard++
		}
		if al.gc[i].active {
			active++
		}
	}
	return active < 2 && heard > 1
}

// overThreshold reports whether a line is over its band's threshold.
func (a *allocGC) overThreshold() bool {
	for b, x := range a.xmin[:a.ls.lay.nScf] {
		if m := float64(a.ls.top[b]); m*m > x {
			return true
		}
	}
	return false
}

// anyActive reports whether any band of the frame is to be coded.
func (al *allocator) anyActive() bool {
	for i := range al.gc {
		if al.gc[i].active {
			return true
		}
	}
	return false
}

// codeLoudest codes the granule-channel with the frame's largest line alone, in a frame
// without scalefactors, as finely as room bits allow, or limit bits when room does not hold
// a line. The spectrum of a click is flat, so the step from no line to all of them can cost
// more than that; then it codes the bands from the bottom up that fit, or the largest line
// where none does.
func (al *allocator) codeLoudest(room, limit int) {
	a, peak := &al.gc[0], float32(0)
	for i := range al.gc {
		if p := slices.Max(al.gc[i].ls.top[:]); p > peak {
			a, peak = &al.gc[i], p
		}
	}
	for _, bits := range [2]int{room, limit} {
		bits = min(bits, maxPart23Length)
		codeFrom(&a.ls, a.ls.firstAdmissibleGain(bits), bits, a.gc)
		if a.gc.ri.bits > 0 || a.gc.globalGain == a.ls.minGain {
			return
		}
	}
	a.gc.globalGain--
	a.ls.quantizeAt(a.gc.globalGain, &a.gc.ix)
	truncate(a.gc, min(limit, maxPart23Length))
	if a.gc.ri.bits > 0 {
		return
	}
	// The one band that codes does not fit: its largest line alone does.
	a.ls.quantizeAt(a.gc.globalGain, &a.gc.ix)
	largest := 0
	for i, x := range a.ls.xr {
		if math.Abs(x) > math.Abs(a.ls.xr[largest]) {
			largest = i
		}
	}
	line := a.gc.ix[largest]
	a.gc.ix = [576]int32{}
	a.gc.ix[largest] = line
	truncate(a.gc, min(limit, maxPart23Length))
}

// moved returns the factor share of d gain steps from fac.
func moved(fac, d, share float64) float64 {
	return min(max(fac+float64(share*facPerGain*d)-facLeak, facFloor), facCeil)
}

// presence returns the magnitude from which on a band's largest line has to be coded,
// and how many exponent steps above the one that just codes it.
func (al *allocator) presence() (level float64, steps int) {
	fac := max(al.at, presenceEnd)
	level = pexp2(float64(0.5*plog2(al.energy)) + presenceTen - presenceDrop + float64((fac-presenceFac)*(0.5/facPerLog2)))
	return level, presenceSteps + max(0, int(math.Floor(float64(presenceRate*(presenceFac-fac)))))
}

// prepare gives every granule-channel the scalefactors that the factor fac asks for, and the
// base gains with and without them.
func (al *allocator) prepare(fac float64) {
	al.at = fac
	level, steps := al.presence()
	// What the closed form's logarithm holds besides the band's own parts.
	shared := log2Form - float64(0.5*plog2(al.level)) - float64(fac*(1.0/facPerLog2))
	for i := range al.gc {
		a := &al.gc[i]
		var q [39]int
		a.exponents(shared, level, steps, &q)
		var sf scfState
		var top int
		top, a.active = scalefactorsFor(&q, a.ls.lay, &sf)
		if !a.active {
			a.silence()
			continue
		}
		a.setScale(&sf)
		a.base = min(max(quantGainBase-top, 0), maxGain)
		a.even = min(max(quantGainBase-meanExponent(&q, a.ls.lay), 0), maxGain)
	}
}

// meanExponent returns the mean of the exponents in q. A granule-channel coded without
// scalefactors at the lowest one instead, as the bands' common base is, would have more noise
// than the factor allows it, and report too small a distance from it: the factor
// stays too low, its scalefactors too dear, and one frame without them follows the other.
func meanExponent(q *[39]int, lay *bandLayout) int {
	sum, n := 0, 0
	for _, v := range q[:lay.nBands] {
		if v != noExponent {
			sum, n = sum+v, n+1
		}
	}
	return sum / n
}

// silence gives the granule-channel the coding of a spectrum without a coded line.
func (a *allocGC) silence() {
	*a.gc = granuleCoding{lay: a.ls.lay, blockType: a.gc.blockType, globalGain: gainSilent}
}

// exponents fills q with the exponent every band needs: the closed form's for its target,
// lower by what its window of a short block gets less, and at least steps above the one that
// just codes its largest line when that line reaches level. A band that would quantize to
// zero gets noExponent. The bands without a scalefactor have no target.
func (a *allocGC) exponents(shared, level float64, steps int, q *[39]int) {
	lay := a.ls.lay
	for b := range lay.nBands {
		q[b] = noExponent
		m := float64(a.ls.top[b])
		if m == 0 {
			continue
		}
		limit := a.ls.qMax[b]
		peak := limit - peakOffset
		if m >= level {
			q[b] = min(peak+steps, limit)
		}
		if b < lay.nScf {
			f := float64(a.ls.roots[b])
			v := shared + float64(0.5*plog2(f*f/max(a.xmin[b], minThreshold))) - lay.halfTarget[b]
			if lay.short {
				v += float64(a.less[lay.win[b]] * (1.0 / facPerLog2))
			}
			if e := int(math.Ceil(float64((8.0 / 3) * v))); e >= peak {
				q[b] = min(max(q[b], e), limit)
			}
		}
	}
}

// peakOffset is how far the exponent that just codes a line lies below the largest one
// that keeps it within maxQuant (loopSpectrum.qMax). A line quantizes to 1 from a scaled
// magnitude of 0.5 on, (1-quantRounding)^(4/3), and 4 log2(fitMax/0.5) is 73.3; qMax is
// rounded down by up to one step.
const peakOffset = 72

// scalefactorsFor writes into sf the scalefactors, scalefac_scale and subblock_gain
// that give each band its exponent in q or a little more, as far as the fields reach,
// and returns the exponent of a band without amplification, and false when no band is
// coded. The coarse scalefac_scale is taken only when the fine one does not reach.
func scalefactorsFor(q *[39]int, lay *bandLayout, sf *scfState) (base int, active bool) {
	*sf = scfState{}
	windowReach := 0
	if lay.short {
		windowReach = 7 * 8 // subblock_gain 7
	}
	// lowest is the base that amplifies no band too much; fine and coarse are the
	// lowest bases from which the fields reach every band.
	lowest, fine, coarse := math.MaxInt, math.MinInt, math.MinInt
	for b := range lay.nBands {
		if q[b] == noExponent {
			continue
		}
		lowest = min(lowest, q[b])
		limit := scfCap(b, lay)
		fine = max(fine, q[b]-2*limit-windowReach)
		coarse = max(coarse, q[b]-4*limit-windowReach)
	}
	if lowest == math.MaxInt {
		return 0, false
	}
	step := 2
	base = max(lowest, fine)
	if fine > max(lowest, coarse) {
		step, base = 4, max(lowest, coarse)
		sf.scalefacScale = 1
	}
	if lay.short {
		for w := range sf.subblockGain {
			sf.subblockGain[w] = windowGain(q, lay, w, base, step)
		}
	}
	for b := range lay.nScf {
		if q[b] == noExponent {
			continue
		}
		d := q[b] - base
		if lay.short {
			d -= 8 * sf.subblockGain[lay.win[b]]
		}
		if d > 0 {
			sf.scf[b] = min((d+step-1)/step, scfCap(b, lay))
		}
	}
	return base, true
}

// windowGain returns the subblock_gain of window w: what every band of the window can
// use, or more where a band's scalefactor, in steps of step, does not reach.
func windowGain(q *[39]int, lay *bandLayout, w, base, step int) int {
	low, high := math.MaxInt, math.MinInt
	for b := w; b < lay.nBands; b += 3 {
		if q[b] != noExponent {
			low, high = min(low, q[b]), max(high, q[b]-scfCap(b, lay)*step)
		}
	}
	if low == math.MaxInt {
		return 0
	}
	return min(7, max((low-base)/8, (high-base+7)/8, 0))
}

// setScale gives the granule-channel the scalefactor state sf.
func (a *allocGC) setScale(sf *scfState) {
	a.gc.sf, a.gc.scfsi = *sf, 0
	a.gc.scfCompress, a.gc.part2Bits, _ = chooseScalefacCompress(sf, 0, a.ls.lay)
	a.ls.setAmp(sf)
	a.fit.coded = -1
}

// code codes the granule-channel at global_gain gg, or at the first larger one whose
// coding fits part_2_3_length, unless gc holds that coding already.
func (a *allocGC) code(gg int) {
	if !a.active {
		return
	}
	gg = max(min(gg, maxGain), a.ls.minGain)
	if f := &a.fit; gg == f.coded || f.full && f.asked <= gg && gg < f.coded {
		return
	}
	room, start := maxPart23Length-a.gc.part2Bits, gg
	if a.fit.full {
		start = max(gg, a.ls.firstAdmissibleGain(room))
	}
	a.codings++
	codeFrom(&a.ls, start, room, a.gc)
	a.fit = codingFit{coded: a.gc.globalGain, full: a.gc.globalGain > gg, asked: gg}
}

// code codes every granule-channel d gain steps above its base and returns the frame's bits.
func (al *allocator) code(d int) int {
	for i := range al.gc {
		al.gc[i].code(al.gc[i].base + d)
	}
	return al.bits()
}

// scaleBits returns what the scalefactors of the active granule-channels cost.
func (al *allocator) scaleBits() (sum int) {
	for i := range al.gc {
		if a := &al.gc[i]; a.active {
			sum += a.gc.part2Bits
		}
	}
	return sum
}

// bits returns the bits of the frame's codings. One without a line needs no scalefactors
// (allocate drops them), so it counts for none, and the sum is 0 only without any line.
func (al *allocator) bits() (sum int) {
	for i := range al.gc {
		sum += al.gc[i].gc.bits()
	}
	return sum
}

// bits returns what the coding adds to the frame.
func (gc *granuleCoding) bits() int {
	if gc.ri.bits == 0 {
		return 0
	}
	return gc.part23Length
}

// slack is how many gain steps the codings may stay from their target.
const slack = 3

// near reports whether bits lie within slack gain steps of target.
func near(bits, target int) bool {
	off := (bits - target) * stepsPerFold
	return off <= slack*bits && off >= -slack*bits
}

// search codes the granule-channels a common number of gain steps above their bases,
// so that the frame comes close to target bits and, where any gain allows it, not
// above limit, which is at least target. It returns the offset that would meet target,
// with a fraction, or the one it ends at when no gain gets closer, and the offset
// for the next search to look at. The codings end at most
// slack gain steps from the target (stepsPerFold) unless the bits jump over it from one gain to
// the next, as those of a tone or of a starved frame do, whose few bands come and go as a
// whole; then only some of them take that step (split). For the same reason a coding may
// point past one that is known to be on the other side of the target; the offset stays short
// of that.
//
// It looks at 0 first, and then at offset if that lies the right way: where the search
// before it ended. The next moves go where the last coding points, or between the two codings that enclose the target; one
// without a line tells little about the bits of finer ones, so then it is a quarter of the
// way. Bits that do not follow the gain (few lines, or scalefactors that cost more than
// the lines) mislead both, so after guided codings a move halves the interval, or doubles
// its reach while the interval is open.
func (al *allocator) search(offset, target, limit int) (distance float64, next int) {
	const (
		farthest  = 24 // the most steps to go at once while guided
		guided    = 4
		unbounded = 1 << 20
	)
	// The frame is over target at lo, where it has over bits, and not at hi, where it has
	// under; the granule-channels keep the codings of both.
	lo, hi, over, under := -unbounded, unbounded, 0, 0
	reach, mute := farthest, false
	for d, n := 0, 1; ; n++ {
		v := al.code(d)
		off := (v - target) * stepsPerFold
		if v <= limit && near(v, target) {
			distance = min(max(float64(d)+float64(off)/float64(v+1), float64(lo+1)), float64(hi-1))
			return distance, int(math.Round(distance))
		}
		if off < 0 && al.finest(d) || off > 0 && hi == unbounded && d > maxGain {
			return float64(d), d // no gain gets closer
		}
		step := min(max(-farthest, off/(v+1)), farthest)
		if off > 0 {
			lo, over = d, v
			step = max(1, step)
		} else {
			hi, under = d, v
			step = min(-1, step)
			mute = v == 0
		}
		al.keep(off > 0)
		if hi-lo == 1 { // the bits jump over the target
			al.split(target, limit)
			if next = hi; hi <= 0 {
				next = lo // of the two the one farther from 0, where every search begins
			}
			return float64(lo) + float64(over-target)/float64(over-under), next
		}
		enclosed := lo != -unbounded && hi != unbounded
		switch {
		case n == 1 && offset*off > 0:
			d = offset
		case n <= guided && enclosed && mute:
			d = lo + (hi-lo)/4
		case n <= guided && enclosed:
			d = lo + (hi-lo)*(over-target)/(over-under)
		case enclosed:
			d = lo + (hi-lo)/2
		case n <= guided:
			d += step
		default:
			reach *= 2
			if off < 0 {
				d -= reach
			} else {
				d += reach
			}
		}
		if enclosed {
			d = min(max(d, lo+1), hi-1)
		}
	}
}

// split ends a search whose bits jump over target between two offsets: of the kept codings it
// takes those over target for as many granule-channels as bring the frame closest to it within
// limit, first for those that have no line in the others, and the ones under target for
// the rest. A frame without a line takes any that fits.
func (al *allocator) split(target, limit int) {
	sum := 0
	for i := range al.gc {
		sum += al.gc[i].under.gc.bits()
	}
	var finer [4]bool
	for _, silent := range [2]bool{true, false} {
		for i := range al.gc {
			over, under := al.gc[i].over.gc.bits(), al.gc[i].under.gc.bits()
			if sum >= target || (under == 0) != silent {
				continue
			}
			if v := sum - under + over; v <= limit && (sum == 0 || v-target < target-sum) {
				sum, finer[i] = v, true
			}
		}
	}
	for i := range al.gc {
		a := &al.gc[i]
		k := &a.under
		if finer[i] {
			k = &a.over
		}
		*a.gc, a.fit = k.gc, k.fit
	}
}

// keep stores the frame's codings, as those over the target of a search or those under it.
func (al *allocator) keep(over bool) {
	for i := range al.gc {
		a := &al.gc[i]
		k := &a.under
		if over {
			k = &a.over
		}
		k.gc, k.fit = *a.gc, a.fit
	}
}

// finest reports whether offset d is as fine as the frame is to be coded: the factor
// is at its floor, or every granule-channel at its smallest gain.
func (al *allocator) finest(d int) bool {
	if al.at+float64(facPerGain*float64(d)) <= facFloor {
		return true
	}
	for i := range al.gc {
		if a := &al.gc[i]; a.active && a.base+d > a.ls.minGain {
			return false
		}
	}
	return true
}
