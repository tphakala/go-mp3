package enc

import "testing"

func TestMainAreaBytes(t *testing.T) {
	// Hand-computed: 128kbps 44.1kHz stereo unpadded: frameLength 417,
	// header 4, side 32: area 381. Mono 32kbps 48kHz: frameLength 96,
	// side 17: area 75.
	if got := mainAreaBytes(9, 0, 0, 2); got != 381 {
		t.Errorf("area(128k,44.1,st) = %d, want 381", got)
	}
	if got := mainAreaBytes(1, 1, 0, 1); got != 75 {
		t.Errorf("area(32k,48,mono) = %d, want 75", got)
	}
	if got := mainAreaBytes(9, 0, 1, 2); got != 382 {
		t.Errorf("padded area = %d, want 382", got)
	}
}

func TestResCapBytes(t *testing.T) {
	// High rates: the 511 field limit binds. 128k/44.1 stereo area 381:
	// 7*381 > 511 -> 511. Lowest: 32k/48 stereo area 60: 7*60 = 420.
	if got := resCapBytes(9, 0, 2); got != 511 {
		t.Errorf("cap(128k) = %d, want 511", got)
	}
	if got := resCapBytes(1, 1, 2); got != 420 {
		t.Errorf("cap(32k,48,st) = %d, want 420", got)
	}
	// The cap is always expressible and positive across the whole grid.
	for bi := 1; bi <= 14; bi++ {
		for sri := range 3 {
			for _, nch := range []int{1, 2} {
				c := resCapBytes(bi, sri, nch)
				if c <= 0 || c > resHardCapBytes {
					t.Fatalf("cap(%d,%d,%d) = %d out of range", bi, sri, nch, c)
				}
			}
		}
	}
}

func TestSpendBoundsInvariants(t *testing.T) {
	// For every rate and every legal occupancy: lo <= hi, hi == occ+area
	// EXACTLY (the Huffman field capacity is decoupled from the physical
	// spend range; folding it into hi made lo > hi reachable at high
	// bitrates, the agy critical finding), and spending inside [lo, hi]
	// keeps the next occupancy in [0, cap].
	for bi := 1; bi <= 14; bi++ {
		for sri := range 3 {
			for _, nch := range []int{1, 2} {
				area := mainAreaBytes(bi, sri, 0, nch)
				cap := resCapBytes(bi, sri, nch) //nolint:gocritic,predeclared // cap names the reservoir cap under test, matching the interface's own terminology; the builtin isn't used in this scope
				for occ := 0; occ <= cap; occ++ {
					r := reservoir{occ: occ}
					lo, hi := r.spendBounds(area, cap)
					if lo > hi {
						t.Fatalf("bi=%d sri=%d nch=%d occ=%d: lo %d > hi %d", bi, sri, nch, occ, lo, hi)
					}
					if hi != occ+area {
						t.Fatalf("hi = %d, want exactly occ+area = %d", hi, occ+area)
					}
					for _, spend := range []int{lo, (lo + hi) / 2, hi} {
						rr := reservoir{occ: occ}
						rr.commitFrame(area, spend)
						if rr.occ < 0 || rr.occ > cap {
							t.Fatalf("occ %d after spend %d (from %d, area %d, cap %d)",
								rr.occ, spend, occ, area, cap)
						}
					}
				}
			}
		}
	}
}
