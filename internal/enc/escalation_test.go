package enc

import (
	"fmt"
	"testing"

	"github.com/tphakala/go-mp3/internal/testsignal"
)

// The two escProgram programs, named constants rather than repeated string
// literals.
const (
	escProgMultiTone = "multitone"
	escProgLCGNoise  = "lcgnoise"
)

// escProgram builds nch channels of nFrames*1152 samples: "multitone"
// (buildMultiTone's project-wide convention, phase-offset per channel so
// stereo is decorrelated, peak 0.9) and "lcgnoise" (broadband stored-LCG
// noise, amplitude 0.9, a different per-channel seed so stereo channels are
// independent, not a duplicate). Both are golden-input-discipline clean:
// MultiTone's math.Sin is confined to internal/testsignal (never the
// production encode path, per that package's own doc comment), and LCG is
// pure integer/stored recurrence.
func escProgram(name string, sr, nch, nFrames int) [][]float64 {
	n := nFrames * 1152
	out := make([][]float64, nch)
	switch name {
	case escProgMultiTone:
		for ch := range nch {
			phase := 0.0
			if ch == 1 {
				phase = 0.37
			}
			out[ch] = testsignal.MultiTone(sr, n, phase, 0.9)
		}
	case escProgLCGNoise:
		for ch := range nch {
			seed := uint64(sr)<<32 | uint64(ch)<<8 | 1
			buf := make([]float64, n)
			for i := range n {
				buf[i] = testsignal.LCGSigned(&seed) * 0.9
			}
			out[ch] = buf
		}
	default:
		panic("escProgram: unknown program " + name)
	}
	return out
}

// codingMetrics measures gc's coding of xr against xmin with noiseGranule,
// independently of the quantization cache, and reduces it to betterPass's
// operands.
func codingMetrics(xr *[576]float64, xmin *[39]float64, gc *granuleCoding, lay *bandLayout) (excess, ratio float64, over int) {
	var noise [39]float64
	noiseGranule(xr, &gc.ix, gc.globalGain, &gc.sf, lay, &noise)
	return maskingMetrics(&noise, xmin, lay)
}

// escPolicy is a Stage 1 budget rule TestEscalationKeepsBestCoding builds:
// every granule-channel's budget from the frame's granule-channel count, flat
// share and spend ceiling in bits.
type escPolicy struct {
	name   string
	budget func(nGC, flatShare, hiBits int) int
}

// TestEscalationKeepsBestCoding checks escalateForMasking's HARD
// no-regression tier on real frame state. After every coded frame from the
// second on it requires:
//
//   - the escalation's cached metrics of each granule-channel to be exactly
//     those of the coding the frame kept, so codeFrame seeded the cache from
//     Stage 1's coding and every attempt kept or rolled back to it;
//   - for two Stage 1 budget policies built by the test (every
//     granule-channel at half the flat share, and every granule-channel at an
//     equal share of the frame's spend ceiling), the escalation never to leave
//     a granule-channel's coding worse than its Stage 1 coding, or worse than
//     any coding its last attempt tried (betterPass, measured with
//     noiseGranule).
//
// The checks run after EncodeFrame returns, so after the reservoir's
// commitFrame: the post-commit occupancy is a valid one to escalate from, and
// gr[1].scfsi still holds the frame's scfsi mask, which neither the outer loop
// nor the escalation reads. The Encoder is snapshotted before and restored
// after each policy, so the policies do not disturb the stream. Each case
// must attempt at least one escalation, or the check would be empty.
func TestEscalationKeepsBestCoding(t *testing.T) {
	cases := []struct {
		sr, kbps, nch int
		prog          string
	}{
		{48000, 128, 2, escProgMultiTone},
		{44100, 64, 2, escProgLCGNoise},
		{32000, 32, 1, escProgLCGNoise},
	}
	policies := []escPolicy{
		{"halfFlat", func(_, flatShare, _ int) int { return flatShare / 2 }},
		{"equalHi", func(nGC, _, hiBits int) int { return hiBits / nGC }},
	}
	for _, c := range cases {
		t.Run(fmt.Sprintf("%d_%d_%d_%s", c.sr, c.kbps, c.nch, c.prog), func(t *testing.T) {
			e := mustEncoder(t, Config{SampleRate: c.sr, Channels: c.nch, BitrateKbps: c.kbps})
			const nFrames = 16
			input := escProgram(c.prog, c.sr, c.nch, nFrames)
			escalated := false
			samples := make([][]float32, c.nch)
			for ch := range c.nch {
				samples[ch] = make([]float32, 1152)
			}
			for f := range nFrames {
				for ch := range c.nch {
					for i := range 1152 {
						samples[ch][i] = float32(input[ch][f*1152+i])
					}
				}
				if _, err := e.EncodeFrame(nil, samples); err != nil {
					t.Fatal(err)
				}
				if f == 0 {
					continue // the first call only fills the lookahead
				}
				checkEscCacheMatchesKept(t, e, f-1)
				for _, p := range policies {
					escalated = checkEscPolicy(t, e, p, f-1) || escalated
				}
			}
			if !escalated {
				t.Fatal("no attempt was replayed: the case no longer reaches the escalation, or it no longer records its budgets")
			}
		})
	}
}

// checkEscCacheMatchesKept fails unless the escalation's cached metrics of
// every granule-channel of frame are those of the coding e kept.
func checkEscCacheMatchesKept(t *testing.T, e *Encoder, frame int) {
	t.Helper()
	for i := range 2 * e.nch {
		g, ch := i/e.nch, i%e.nch
		ke, kr, ko := codingMetrics(&e.xr[g][ch], &e.xminXr[g][ch], &e.gr[g][ch], e.layFor(i))
		if ke != e.esc.bestExcess[i] || kr != e.esc.bestRatio[i] || ko != e.esc.bestOver[i] {
			t.Errorf("frame %d gc %d: cached metrics (%g,%g,%d) are not the kept coding's (%g,%g,%d)",
				frame, i, e.esc.bestExcess[i], e.esc.bestRatio[i], e.esc.bestOver[i], ke, kr, ko)
		}
	}
}

// checkEscPolicy codes e's current frame state at policy p's Stage 1 budgets,
// seeds the escalation's metrics as codeFrame does, runs the escalation and
// fails when it left a granule-channel worse than its Stage 1 coding or than a
// coding of its last attempt. An earlier attempt on the same granule-channel is
// not checked: the escalation records only the last budget pair. It restores e
// before returning and reports whether it replayed an attempt.
func checkEscPolicy(t *testing.T, e *Encoder, p escPolicy, frame int) (replayed bool) {
	t.Helper()
	snap := *e
	defer func() { *e = snap }()

	const padding = 0
	nGC := 2 * e.nch
	area := mainAreaBytes(e.bitrateIndex, e.srIndex, padding, e.nch)
	capBytes := resCapBytes(e.bitrateIndex, e.srIndex, e.nch)
	_, hi := e.resv.spendBounds(area, capBytes)
	flatShare := granuleBudgetBits(e.bitrateIndex, e.srIndex, padding, e.nch)

	var stage1E, stage1R [4]float64
	var stage1O [4]int
	for i := range nGC {
		g, ch := i/e.nch, i%e.nch
		lay := e.layFor(i)
		gc := &e.gr[g][ch]
		e.runOuterLoop(&e.xr[g][ch], &e.xminXr[g][ch], min(maxPart23Length, p.budget(nGC, flatShare, hi*8)), lay, gc)
		// Seed the cache's metrics as codeFrame does.
		var noise [39]float64
		e.qc.noiseFor(&e.xr[g][ch], gc, lay, &noise)
		e.esc.bestExcess[i], e.esc.bestRatio[i], e.esc.bestOver[i] = maskingMetrics(&noise, &e.xminXr[g][ch], lay)
		stage1E[i], stage1R[i], stage1O[i] = codingMetrics(&e.xr[g][ch], &e.xminXr[g][ch], gc, lay)
	}
	e.escalateForMasking(nGC, padding, area, capBytes)
	for i := range nGC {
		g, ch := i/e.nch, i%e.nch
		lay := e.layFor(i)
		fe, fr, fo := codingMetrics(&e.xr[g][ch], &e.xminXr[g][ch], &e.gr[g][ch], lay)
		if betterPass(stage1E[i], stage1R[i], stage1O[i], fe, fr, fo) {
			t.Errorf("frame %d policy %s gc %d: kept coding (%g,%g,%d) is worse than Stage 1's (%g,%g,%d)",
				frame, p.name, i, fe, fr, fo, stage1E[i], stage1R[i], stage1O[i])
		}
		// The outer loop is a pure function of its inputs, so coding the budgets
		// of the granule-channel's last attempt again gives what it tried.
		if e.esc.triedHi[i] < 0 {
			continue // never attempted
		}
		replayed = true
		for _, budget := range []int{e.esc.triedHi[i], e.esc.triedLo[i]} {
			tried := granuleCoding{blockType: e.gr[g][ch].blockType}
			e.runOuterLoop(&e.xr[g][ch], &e.xminXr[g][ch], budget, lay, &tried)
			if te, tr, to := codingMetrics(&e.xr[g][ch], &e.xminXr[g][ch], &tried, lay); betterPass(te, tr, to, fe, fr, fo) {
				t.Errorf("frame %d policy %s gc %d: the coding tried at budget %d is better than the kept one", frame, p.name, i, budget)
			}
		}
	}
	return replayed
}

// TestEscalationCallCap requires a frame's escalation to make at most
// maskEscalationMaxCalls+1 escTryBudget calls (the cap is checked before each
// attempt and an attempt makes at most two calls), and requires this loop-bound noise input to reach the cap, so a cap that
// stopped applying would fail. It reads e.esc.calls after each frame: every
// non-drain call after the first codes exactly one frame and leaves its final
// count.
func TestEscalationCallCap(t *testing.T) {
	const frames = 12
	e := mustEncoder(t, Config{SampleRate: 44100, Channels: 2, BitrateKbps: 128})
	seed := uint64(1)
	dst := make([]byte, 0, 4096)
	maxCalls := 0
	for n := range frames {
		var err error
		if dst, err = e.EncodeFrame(dst[:0], planarSamples(&seed, 2, 0.7)); err != nil {
			t.Fatalf("EncodeFrame %d: %v", n, err)
		}
		if n >= 1 {
			maxCalls = max(maxCalls, e.esc.calls)
		}
	}
	if maxCalls < maskEscalationMaxCalls || maxCalls > maskEscalationMaxCalls+1 {
		t.Errorf("at most %d escTryBudget calls in a frame, want %d or %d (cap reached, none past cap+1)",
			maxCalls, maskEscalationMaxCalls, maskEscalationMaxCalls+1)
	}
}
