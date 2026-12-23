package enc

import "testing"

// boundCurve is pairBound of xr at every gain from minGlobalGain up, for the
// state sf, with the gains below it left at 0.
func boundCurve(xr *[576]float64, sf *scfState, lay *bandLayout) (gg0 int, curve [255]int) {
	ls := new(loopSpectrum)
	ls.reset(xr, lay)
	ls.setAmp(sf)
	gg0 = ls.minGain
	for gg := gg0; gg < len(curve); gg++ {
		curve[gg] = pairBound(&ls.y, gainStepLo[gg])
	}
	return gg0, curve
}

// gainCurve is a bound curve to search from lo; real marks those of spectra.
type gainCurve struct {
	name string
	lo   int
	v    [255]int
	real bool
}

// gainCurves returns the bound curves of the sweep spectra on a long and a short
// layout, and curves with cliffs and plateaus the search's estimate cannot
// predict.
func gainCurves() []gainCurve {
	var curves []gainCurve
	spectra, states := bisectSweepSpectra(), bisectSweepSFStates()
	for _, lay := range []*bandLayout{&layoutLong[0], &layoutShort[1]} {
		for i := range spectra {
			for _, j := range []int{0, 3, 5} {
				if gg0, v := boundCurve(&spectra[i].xr, &states[j].sf, lay); gg0 < 255 {
					curves = append(curves, gainCurve{spectra[i].name + "/" + states[j].name, gg0, v, true})
				}
			}
		}
	}
	silent, flat, cliff, ramp := gainCurve{name: "silent"}, gainCurve{name: "flat"}, gainCurve{name: "cliff", lo: 37}, gainCurve{name: "ramp"}
	for gg := range 255 {
		flat.v[gg] = 1000
		if gg < 200 {
			cliff.v[gg] = 1 << 20
		}
		ramp.v[gg] = 254 - gg
	}
	return append(curves, silent, flat, cliff, ramp)
}

// TestFirstWithin runs the gain search from hints on, next to and far from the
// answer and outside the interval, and requires the answer of a linear scan
// every time. On the spectra's curves a search that starts within two gains of
// its answer, as the encoder's usually do, must also stay cheap: a hint that is
// ignored or an estimate that points the wrong way gives the same answer and
// only shows in the number of probes.
func TestFirstWithin(t *testing.T) {
	near, probes := 0, 0
	// search returns the probes firstWithin took on c.
	search := func(c *gainCurve, limit, want, hint int) (n int) {
		t.Helper()
		got := firstWithin(c.lo, hint, limit, func(gg int) int {
			n++
			if gg < c.lo || gg > 254 {
				t.Fatalf("%s: probed %d outside [%d, 254]", c.name, gg, c.lo)
			}
			return c.v[gg]
		})
		if got != want || n > 14 {
			t.Fatalf("%s limit %d hint %d: firstWithin = %d after %d probes, linear scan %d", c.name, limit, hint, got, n, want)
		}
		return n
	}
	for _, c := range gainCurves() {
		for _, at := range []int{c.lo, c.lo + 1, (c.lo + 254) / 2, 200, 253, 254} {
			at = min(max(at, c.lo), 254)
			for _, limit := range []int{c.v[at], c.v[at] - 1, 0, -1} {
				want := c.lo
				for want < 255 && c.v[want] > limit {
					want++
				}
				for _, d := range []int{5, -9, 40, -40, 300, -300} {
					search(&c, limit, want, want+d)
				}
				for d := -2; d <= 2; d++ {
					n := search(&c, limit, want, want+d)
					if c.real && want > c.lo && want < 254 {
						near++
						probes += n
					}
				}
			}
		}
	}
	if near == 0 {
		t.Fatal("no search started near its answer")
	}
	mean := float64(probes) / float64(near)
	t.Logf("%d searches from within 2 gains, %.2f probes each", near, mean)
	if mean > 3.75 {
		t.Errorf("%.2f probes per search that starts within 2 gains of its answer, want at most 3.75", mean)
	}
	if got := firstWithin(255, 100, 1, func(int) int { t.Fatal("probed an empty interval"); return 0 }); got != 255 {
		t.Errorf("empty interval: %d, want 255", got)
	}
}
