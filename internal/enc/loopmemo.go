package enc

// codingMemo remembers, for one outer-loop call (outerLoop or outerLoopFast),
// the per-band noise of every scalefactor state the call has coded. An outer
// loop revisits states (every futility rollback returns to the best pass, and
// the steps that follow can retrace earlier ones), and within one call the spectrum, the layout, the
// block type and the bit budget are fixed, so the coding, and with it the
// noise, is a function of the scalefactor state alone: a revisit can take its
// noise from here instead of running the rate loop and the noise measurement
// again.
//
// An entry holds the noise and the global gain the state's coding chose, not
// the coding. An outer loop needs the granuleCoding of a revisited state only
// when that pass becomes its best pass or ends the loop, and then recode codes
// it again.
//
// Lifetime: one outer-loop call, like quantCache. begin runs on entry to each
// outer loop and drops every entry; codeOrRecall panics if the memo is not
// bound to the spectrum and layout it is asked about.
//
// A nil *codingMemo is valid and remembers nothing.
//
// It is about 50 KB and lives by value in the Encoder (allocated once, so the
// steady-state encode stays allocation-free).
type codingMemo struct {
	xr    *[576]float64
	lay   *bandLayout
	n     int // entries in use
	key   [outerLoopMaxIters]scfKey
	noise [outerLoopMaxIters][39]float64

	// gain is the global gain each state's coding chose. outerLoopFast's
	// exact step needs the judged pass's own gain, and after a recall gc still
	// holds the last coded state's.
	gain [outerLoopMaxIters]uint8

	// codings counts the codeGranule calls made through the memo since
	// begin: one per state coded, plus one per recode. Nothing in the encoder
	// reads it; tests compare it with n to see what the memo saved.
	codings int
}

// scfKey is a scalefactor state packed by packScf.
type scfKey [3]uint64

// packScf packs sf into a key that is equal for two states exactly when the
// states are equal: 4 bits per scalefactor (36 of them, 16 to a word), then in
// the last word 4 bits per subblock_gain and one bit each for scalefac_scale
// and preflag. ok is false when a field does not fit its width, in which case
// the caller must not use the key; the outer loops only produce scalefactors
// up to 15 and subblock gains up to 7, so that is a backstop, not an expected path.
func packScf(sf *scfState) (k scfKey, ok bool) {
	over := (uint(sf.scalefacScale) | uint(sf.preflag)) >> 1
	for i, v := range sf.scf {
		over |= uint(v) >> 4
		k[i>>4] |= uint64(v) << (4 * (i & 15))
	}
	for i, v := range sf.subblockGain {
		over |= uint(v) >> 4
		k[2] |= uint64(v) << (16 + 4*i)
	}
	k[2] |= uint64(sf.scalefacScale)<<28 | uint64(sf.preflag)<<29
	return k, over == 0
}

// begin binds the memo to xr and lay and drops every entry.
func (m *codingMemo) begin(xr *[576]float64, lay *bandLayout) {
	if m == nil {
		return
	}
	m.xr, m.lay, m.n, m.codings = xr, lay, 0, 0
}

// check panics if the memo is not bound to xr and lay: noise recorded for
// another spectrum would silently change the output.
func (m *codingMemo) check(xr *[576]float64, lay *bandLayout) {
	if m.xr != xr || m.lay != lay {
		panic("enc: codingMemo used with a spectrum or layout it was not begun for")
	}
}

// codeOrRecall produces the per-band noise of gc.sf's coding for one
// outer-loop iteration, and the global gain of that coding. A state the memo
// holds is recalled: noise and the gain are copied out, gc is left as it was,
// and recalled is true. Any other state is coded into gc with codeGranule,
// measured with quantCache.noiseFor (the cache's per-band noise where it can
// serve it, else noiseGranule) and recorded, and the gain is gc.globalGain. A
// scalefactor state packScf cannot pack is coded and not recorded, and so is
// every state when m is nil.
func (m *codingMemo) codeOrRecall(xr *[576]float64, huffBudget int, lay *bandLayout, gc *granuleCoding, qc *quantCache, noise *[39]float64) (gain int, recalled bool) {
	var key scfKey
	keyOK := false
	if m != nil {
		m.check(xr, lay)
		if key, keyOK = packScf(&gc.sf); keyOK {
			if g, ok := m.get(&key, noise); ok {
				return g, true
			}
		}
		m.codings++
	}
	codeGranule(xr, huffBudget, lay, gc, qc)
	qc.noiseFor(xr, gc, lay, noise)
	if keyOK {
		m.put(&key, noise, gc.globalGain)
	}
	return gc.globalGain, false
}

// get looks up k and, when the memo holds it, copies its per-band noise into
// noise and returns its gain.
func (m *codingMemo) get(k *scfKey, noise *[39]float64) (gain int, ok bool) {
	for i := range m.n {
		if m.key[i] == *k {
			*noise = m.noise[i]
			return int(m.gain[i]), true
		}
	}
	return 0, false
}

// put records noise and gain for k. The table has one slot per outer-loop iteration and
// each outer loop makes at most one put per iteration, so none of its puts finds the
// table full (it can be full after the last one). The guard keeps put safe for
// any other caller; a dropped entry only costs a later hit.
func (m *codingMemo) put(k *scfKey, noise *[39]float64, gain int) {
	if m.n == len(m.key) {
		return
	}
	m.key[m.n], m.noise[m.n], m.gain[m.n] = *k, *noise, uint8(gain)
	m.n++
}

// recode codes gc.sf into gc for an iteration whose noise codeOrRecall
// recalled. It is the codeGranule call the iteration that first coded the
// state made, with the same spectrum, budget and scalefactor state, so it
// yields the same coding.
func (m *codingMemo) recode(xr *[576]float64, huffBudget int, lay *bandLayout, gc *granuleCoding, qc *quantCache) {
	m.codings++
	codeGranule(xr, huffBudget, lay, gc, qc)
}
