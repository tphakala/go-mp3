package enc

import (
	"math"
	"testing"
)

// blockTypeForLegal is the ISO 2.4.1.7 window-compatibility grammar
// blockTypeFor must never violate: the legal successor set for each block
// type (Global Constraints / decision 10): 0->{0,1}, 1->{2}, 2->{2,3},
// 3->{0,1}.
var blockTypeForLegal = map[int]map[int]bool{
	blockLong:  {blockLong: true, blockStart: true},
	blockStart: {blockShort: true},
	blockShort: {blockShort: true, blockStop: true},
	blockStop:  {blockLong: true, blockStart: true},
}

// TestBlockTypeFor exhaustively covers all 16 (prev, want, wantNext) cells
// of blockTypeFor's total function against decision 10's formula
// (including the prev==blockShort bridge case: 2->1 is illegal, so a
// granule with no attack of its own but an attacking successor extends
// the short run instead of jumping straight to start; and the stream-start
// guard: a want granule whose prev is long or stop opens the run with a
// start block, since 0->2 and 3->2 are illegal), and separately asserts
// start -> stop (1 -> 3) is never emitted for ANY want/wantNext pair.
func TestBlockTypeFor(t *testing.T) {
	blockTypes := []int{blockLong, blockStart, blockShort, blockStop}

	for _, prev := range blockTypes {
		for _, want := range []bool{false, true} {
			for _, wantNext := range []bool{false, true} {
				got := blockTypeFor(prev, want, wantNext)

				var wantType int
				switch {
				case prev == blockStart:
					wantType = blockShort
				case want:
					// blockShort is a legal successor only of start or short;
					// from long or stop, opening the short run needs a start
					// block first (the illegal 0->2 / 3->2 guard).
					if prev == blockShort {
						wantType = blockShort
					} else {
						wantType = blockStart
					}
				case prev == blockShort:
					if wantNext {
						wantType = blockShort
					} else {
						wantType = blockStop
					}
				case wantNext:
					wantType = blockStart
				default:
					wantType = blockLong
				}

				if got != wantType {
					t.Errorf("blockTypeFor(prev=%d, want=%v, wantNext=%v) = %d, want %d",
						prev, want, wantNext, got, wantType)
				}
			}
		}
	}

	// Decision 10: start -> stop (1 -> 3) is never emitted, for any
	// want/wantNext combination.
	for _, want := range []bool{false, true} {
		for _, wantNext := range []bool{false, true} {
			if got := blockTypeFor(blockStart, want, wantNext); got == blockStop {
				t.Errorf("blockTypeFor(blockStart, want=%v, wantNext=%v) = blockStop, want != blockStop (1->3 must be unreachable)",
					want, wantNext)
			}
		}
	}

	// Spot-check the legal-successor-set grammar on the reachable subset,
	// including the bridge case (short with no attack of its own, but an
	// attacking successor: must stay short, not jump to start).
	cases := []struct {
		prev           int
		want, wantNext bool
	}{
		{blockLong, false, false},  // -> long
		{blockLong, false, true},   // -> start
		{blockLong, true, false},   // -> start (stream-start onset: 0->2 is illegal, open with start)
		{blockLong, true, true},    // -> start
		{blockStop, true, false},   // -> start (onset right after a stop: 3->2 is illegal, open with start)
		{blockStart, false, false}, // -> short (start's only legal successor, even with no attack this granule)
		{blockStart, true, false},  // -> short (the only reachable successor of start)
		{blockStart, true, true},   // -> short
		{blockShort, true, false},  // -> short
		{blockShort, false, false}, // -> stop
		{blockShort, false, true},  // -> short (bridge: 2->1 would be illegal)
		{blockStop, false, false},  // -> long
		{blockStop, false, true},   // -> start
	}
	for _, c := range cases {
		got := blockTypeFor(c.prev, c.want, c.wantNext)
		if !blockTypeForLegal[c.prev][got] {
			t.Errorf("blockTypeFor(prev=%d, want=%v, wantNext=%v) = %d, not in legal successor set %v",
				c.prev, c.want, c.wantNext, got, blockTypeForLegal[c.prev])
		}
	}
}

// TestBlockTypeForGrammarSimulation is the inductive proof from
// blockTypeFor's doc comment, checked by exhaustive simulation instead of
// trusted by hand: chain blockTypeFor over long synthetic want-sequences
// (every combination of attack density a simple LCG-driven bit stream can
// produce, run many times with different seeds) and require every
// EMITTED transition to land in blockTypeForLegal, for the self-consistent
// chain a real Encoder actually builds (each granule's prev is the
// previous granule's own decided type, and want(g+1) is fed back in as
// THIS granule's wantNext exactly once).
func TestBlockTypeForGrammarSimulation(t *testing.T) {
	next := func(seed *uint64) bool {
		// A small xorshift, not testsignal.LCG: this test needs a raw bit
		// stream (attack or not), not a float amplitude.
		*seed ^= *seed << 13
		*seed ^= *seed >> 7
		*seed ^= *seed << 17
		return *seed&1 == 1
	}

	for _, seed0 := range []uint64{1, 2, 3, 12345, 0xC0FFEE, 0xA5A5A5A5} {
		seed := seed0
		const n = 2000
		wants := make([]bool, n)
		for i := range wants {
			wants[i] = next(&seed)
		}

		// prev starts at blockLong, the implicit initial window state the
		// decoder assumes before the first granule (zero overlap, same as
		// after a long block) and the value Encoder.blockPrev's zero value
		// carries. The FIRST transition is enforced too: a want at step 0
		// must NOT jump straight to short (0->2 is illegal), it opens the run
		// with a start block. The encoder never judges its first granule, so
		// only the tests of blockTypeFor reach that case.
		prev := blockLong
		for i := range n - 1 {
			got := blockTypeFor(prev, wants[i], wants[i+1])
			if !blockTypeForLegal[prev][got] {
				t.Fatalf("seed=%d step=%d: blockTypeFor(prev=%d, want=%v, wantNext=%v) = %d, illegal successor of %d",
					seed0, i, prev, wants[i], wants[i+1], got, prev)
			}
			prev = got
		}
	}
}

// stepGranule returns a 576-sample granule that is silent for the first n
// samples and at amplitude amp for the rest: the basic "step" attack shape.
func stepGranule(n int, amp float32) []float32 {
	g := make([]float32, 576)
	for i := n; i < 576; i++ {
		g[i] = amp
	}
	return g
}

// constGranule returns a 576-sample granule at a constant amplitude
// (alternating sign so its energy is nonzero without needing libm): the
// "steady tone" shape attackDetect must never fire on once its own energy
// has stabilized.
func constGranule(amp float32) []float32 {
	g := make([]float32, 576)
	for i := range g {
		v := amp
		if i%2 == 1 {
			v = -amp
		}
		g[i] = v
	}
	return g
}

// windows returns the short windows rise has attacks in, bit w for window w.
func windows(rise attackRise) (set int) {
	for w, r := range rise {
		if r > 0 {
			set |= 1 << w
		}
	}
	return set
}

// TestAttackDetect exercises attackDetect's step/click/tone/silence shapes
// and its carry semantics across a granule boundary (design decision 9).
func TestAttackDetect(t *testing.T) {
	t.Run("silence never attacks", func(t *testing.T) {
		g := make([]float32, 576)
		rise, last := attackDetect(g, 0)
		if rise.any() {
			t.Errorf("silence: attacks %v, want none", rise)
		}
		if last != 0 {
			t.Errorf("silence: lastE = %v, want 0", last)
		}
	})

	t.Run("steady tone never attacks after warm-up", func(t *testing.T) {
		g := constGranule(0.5)
		// Warm up the carry with an identical granule's own last sub-block
		// energy, mirroring a steady stream where every granule looks like
		// its predecessor.
		_, prev := attackDetect(g, 0)
		if rise, _ := attackDetect(g, prev); rise.any() {
			t.Errorf("steady tone: attacks %v after warm-up, want none", rise)
		}
	})

	t.Run("step at granule start fires on the first sub-block", func(t *testing.T) {
		// The whole granule jumps from silence to amp=0.5: every sub-block
		// has the same nonzero energy, but the carry-in (prevE) is silence
		// (0), so the first sub-block's ratio test fires unconditionally.
		g := constGranule(0.5)
		if rise, _ := attackDetect(g, 0); windows(rise) != 0b001 {
			t.Errorf("step from silence: attacks %v, want one in the first window", rise)
		}
	})

	t.Run("step mid-granule fires on the later sub-block", func(t *testing.T) {
		// Silent for the first 192 samples (sub-block 0), then loud for the
		// rest: sub-block 0 stays at the carried-in energy (also silence,
		// so no attack there), sub-block 1 jumps far above sub-block 0's
		// near-zero energy.
		g := stepGranule(192, 0.7)
		if rise, _ := attackDetect(g, 0); windows(rise) != 0b010 {
			t.Errorf("step mid-granule: attacks %v, want one in the second window", rise)
		}
	})

	t.Run("click confined to one sub-block fires", func(t *testing.T) {
		// A short, loud click inside sub-block 2 only; sub-blocks 0 and 1
		// stay silent, carried in from silence.
		g := make([]float32, 576)
		for i := 400; i < 420; i++ {
			g[i] = 0.9
		}
		if rise, _ := attackDetect(g, 0); windows(rise) != 0b100 {
			t.Errorf("click: attacks %v, want one in the third window", rise)
		}
	})

	t.Run("below the floor never attacks regardless of ratio", func(t *testing.T) {
		// A tiny nonzero signal whose energy sits below attackFloorE: even
		// though it is "infinitely" above a zero carry in ratio terms, the
		// absolute floor must suppress it.
		g := make([]float32, 576)
		for i := range g {
			g[i] = 1e-4 // 192 * (1e-4)^2 = 1.92e-6, far below attackFloorE=1e-3
		}
		if rise, _ := attackDetect(g, 0); rise.any() {
			t.Errorf("sub-floor signal: attacks %v, want none (below attackFloorE)", rise)
		}
	})

	t.Run("carry propagates across the granule boundary", func(t *testing.T) {
		// Granule 1 is loud throughout (steady, so its own internal ratios
		// never fire once past sub-block 0). Granule 2 is silent. Granule
		// 2's own sub-block 0 energy (0) compared against granule 1's
		// carried-in last sub-block energy (loud) is a DROP, not a rise,
		// so it must not fire either: attackDetect only tests rises.
		loud := constGranule(0.6)
		_, carry1 := attackDetect(loud, 0)
		silent := make([]float32, 576)
		rise, carry2 := attackDetect(silent, carry1)
		if rise.any() {
			t.Errorf("loud-to-silent transition: attacks %v, want none (a drop is not an attack)", rise)
		}
		if carry2 != 0 {
			t.Errorf("carry after silent granule = %v, want 0", carry2)
		}

		// Now the reverse: silence then loud, using the real carried value.
		if rise, _ := attackDetect(loud, carry2); windows(rise) != 0b001 {
			t.Errorf("silent-to-loud transition (using real carry): attacks %v, want one in the first window", rise)
		}
	})
	t.Run("sub-blocks are samples 0..191, 192..383 and 384..575", func(t *testing.T) {
		// One sample of energy 0.25, and no energy to compare the first
		// sub-block with: only a rise from an empty sub-block to a later one
		// attacks, and only the last sub-block is carried.
		for _, tc := range []struct {
			at      int
			windows int
			lastE   float64
		}{
			{191, 0, 0}, {192, 0b010, 0}, {383, 0b010, 0}, {384, 0b100, 0.25}, {575, 0b100, 0.25},
		} {
			g := make([]float32, 576)
			g[tc.at] = 0.5
			if rise, lastE := attackDetect(g, attackNoPrior); windows(rise) != tc.windows || lastE != tc.lastE {
				t.Errorf("sample %d: attacks %v, lastE = %v, want windows %03b, %v", tc.at, rise, lastE, tc.windows, tc.lastE)
			}
		}
		// Sample 0 belongs to the first sub-block: after silence it attacks.
		g := make([]float32, 576)
		g[0] = 0.5
		if rise, _ := attackDetect(g, 0); windows(rise) != 0b001 {
			t.Errorf("sample 0 after silence: attacks %v, want one in the first window", rise)
		}
	})
	t.Run("the rise is the energy ratio to the sub-block before", func(t *testing.T) {
		// Sub-blocks at amplitudes 0.01, 0.1 and 0.2 after one at 0.02: a fall, a
		// hundredfold rise and a fourfold one, which is below attackRatio.
		g := make([]float32, 576)
		for i := range g {
			g[i] = []float32{0.01, 0.1, 0.2}[i/192]
		}
		rise, _ := attackDetect(g, 192*0.02*0.02)
		if rise[0] != 0 || math.Abs(rise[1]-100) > 0.01 || rise[2] != 0 {
			t.Errorf("rise = %v, want 0, 100, 0", rise)
		}
	})
}
