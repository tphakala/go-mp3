package enc

import (
	"testing"

	"github.com/tphakala/go-mp3/internal/testsignal"
)

// pairCharge is what the pair bound counts for the magnitudes (x, y).
func pairCharge(x, y int32) int {
	return int(pairSmall[min(x, 3)<<2|min(y, 3)]) + lineCost(x) + lineCost(y)
}

// TestPairBoundTables checks over every pair of magnitudes the two properties
// the bound rests on: a pair is charged at most what it can cost in any region
// (its cheapest table among the big values, half of its count1 quad, nothing
// when both lines are zero), and the charge never falls as a magnitude grows.
// TestCount1Premise pins the count1 half.
func TestPairBoundTables(t *testing.T) {
	for x := range int32(maxQuant + 1) {
		for y := range int32(maxQuant + 1) {
			c := pairCharge(x, y)
			limit := gotPairMin(x, y)
			if x <= 1 && y <= 1 {
				limit = min(limit, int(x+y)+2)
			}
			if x|y == 0 {
				limit = 0
			}
			if c > limit*pairBoundUnit {
				t.Fatalf("pair (%d,%d) is charged %d/8 bits, it can cost %d", x, y, c, limit)
			}
			if x > 0 && c < pairCharge(x-1, y) || y > 0 && c < pairCharge(x, y-1) {
				t.Fatalf("the charge falls at pair (%d,%d)", x, y)
			}
		}
	}
}

// checkPairBound compares pairBound with pairBoundGo for a spectrum at every
// gain from minGain up. The kernels' contract starts there.
func checkPairBound(t *testing.T, qc *quantCache, lay *bandLayout) {
	t.Helper()
	for gg := qc.minGain(lay); gg < 255; gg++ {
		if got, want := pairBound(&qc.y, gainStepLo[gg]), pairBoundGo(&qc.y, gainStepLo[gg]); got != want {
			t.Fatalf("gain %d: pairBound = %d, reference %d", gg, got, want)
		}
	}
}

func TestPairBoundParity(t *testing.T) {
	seed := uint64(7)
	qc := new(quantCache)
	for i := range 200 {
		lay := prefixCostLayouts[i%len(prefixCostLayouts)]
		xr := probeSpectrum(&seed, i%4, (float64(testsignal.LCG(&seed)*3)+0.01)*30000)
		sf := randomScfState(&seed, lay)
		qc.reset(&xr, lay)
		qc.setAmp(&sf, lay)
		checkPairBound(t, qc, lay)
	}
}

func FuzzPairBoundParity(f *testing.F) {
	f.Add(uint64(1), uint8(0), 30000.0)
	f.Add(uint64(2), uint8(5), 0.5)
	f.Add(uint64(3), uint8(3), 1e7)
	f.Fuzz(func(t *testing.T, seed uint64, kind uint8, amp float64) {
		if !(amp > 0 && amp < 1e12) {
			return
		}
		lay := prefixCostLayouts[int(kind)%len(prefixCostLayouts)]
		xr := probeSpectrum(&seed, int(kind)%4, amp)
		sf := randomScfState(&seed, lay)
		qc := new(quantCache)
		qc.reset(&xr, lay)
		qc.setAmp(&sf, lay)
		checkPairBound(t, qc, lay)
	})
}
