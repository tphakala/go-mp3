package enc

import (
	"math"
	"testing"

	"github.com/tphakala/go-mp3/internal/testsignal"
)

// TestOuterLoopResetsSpectrumOnEntry runs outerLoop on one loopSpectrum and one xr
// address with different contents, as the Encoder does every frame, and
// requires every result to equal the linear oracle's coding of that spectrum:
// a loopSpectrum that outerLoop did not invalidate would serve an earlier spectrum's
// bands or its band maxima, and the oracle (unlike a run on a fresh loopSpectrum)
// does not share a loopSpectrum's bug. The spectra are quiet apart from one loud line
// in band 2 whose magnitude changes by orders of magnitude from one to the
// next, so that band alone sets minGlobalGain for most of them and a stale band
// maximum (too high or too low) moves the coded gain. The noise thresholds are
// so loose that outerLoop stops after coding the zero scalefactor state once,
// which is the state the oracle codes.
func TestOuterLoopResetsSpectrumOnEntry(t *testing.T) {
	const budget = 4000
	lay := &layoutLong[0]
	var xmin [39]float64
	for s := range 22 {
		xmin[s] = 1e30
	}
	var xr [576]float64
	ls := new(loopSpectrum)
	for i, loud := range []float64{3e5, 3e7, 3e3, 3e7, 0} {
		s := uint64(71 + i)
		for j := range xr {
			xr[j] = (testsignal.LCG(&s) - 0.5) * 40
		}
		xr[lay.width[0]+lay.width[1]] = loud
		var gc, best, want granuleCoding
		if iters := outerLoop(&xr, &xmin, budget, lay, &gc, &best, ls); iters != 1 {
			t.Fatalf("spectrum %d: outerLoop ran %d iterations, the test needs the zero scalefactor state alone", i, iters)
		}
		codeGranuleLinear(&xr, budget, lay, &want)
		if gc.globalGain != want.globalGain || gc.ix != want.ix {
			t.Fatalf("spectrum %d (loud line %g): outerLoop on a reused loopSpectrum gave gain %d, the linear oracle %d (minGlobalGain %d)",
				i, loud, gc.globalGain, want.globalGain, minGlobalGain(&xr, &want.sf, lay))
		}
	}
}

// TestLoopSpectrumCheckPanics requires codeGranule to refuse a loopSpectrum that was
// reset for another spectrum or layout instead of reading its entries.
func TestLoopSpectrumCheckPanics(t *testing.T) {
	var a, b [576]float64
	for i := range a {
		a[i] = float64(i%17) * 100
		b[i] = a[i]
	}
	lay := &layoutLong[0]
	panics := func(f func()) (p bool) {
		defer func() { p = recover() != nil }()
		f()
		return false
	}
	ls := new(loopSpectrum)
	ls.reset(&a, lay)
	var gc granuleCoding
	if panics(func() { codeGranule(&a, 3000, lay, &gc, ls) }) {
		t.Fatal("codeGranule panicked on the spectrum and layout the loopSpectrum was reset for")
	}
	if !panics(func() { codeGranule(&b, 3000, lay, &gc, ls) }) {
		t.Error("codeGranule accepted a loopSpectrum reset for a different spectrum")
	}
	if !panics(func() { codeGranule(&a, 3000, &layoutLong[1], &gc, ls) }) {
		t.Error("codeGranule accepted a loopSpectrum reset for a different layout")
	}
}

// boundCurve is pairBound of xr at every gain from minGlobalGain up, for the
// state sf, with the gains below it left at 0.
func boundCurve(xr *[576]float64, sf *scfState, lay *bandLayout) (gg0 int, curve [255]int) {
	ls := new(loopSpectrum)
	ls.reset(xr, lay)
	ls.setAmp(sf)
	gg0 = ls.minGain()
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

// TestNoiseOfMatchesNoiseGranule requires loopSpectrum.noiseOf to return, for
// every coding codeGranule makes below global_gain 255, exactly the 39 floats
// noiseGranule measures on it (compared bit for bit), and to decline at 255,
// where the truncation fallback may have zeroed lines. One loopSpectrum is reused
// across all the spectra of a layout with a reset and the same xr address
// between them, so a noise entry that survives reset or is keyed by band alone
// (not by band and exponent) serves a wrong value. After each reset a coding of
// the previous spectrum is still in gc: noiseOf must decline it until this loopSpectrum
// has coded something.
func TestNoiseOfMatchesNoiseGranule(t *testing.T) {
	truncated := 0
	for _, blk := range bisectBlockTypes {
		lay := layoutFor(blk.bt, 1)
		ls := new(loopSpectrum)
		var xr [576]float64
		var gc granuleCoding
		var noise, want [39]float64
		for _, s := range bisectSweepSpectra() {
			xr = s.xr
			ls.reset(&xr, lay)
			if ls.noiseOf(&gc, lay, &noise) {
				t.Fatalf("%s/%s: noiseOf accepted a coding of another spectrum on a loopSpectrum that has coded nothing since reset", blk.name, s.name)
			}
			for _, st := range bisectSweepSFStates() {
				for _, budget := range bisectBudgets {
					gc = granuleCoding{blockType: blk.bt, sf: st.sf}
					codeGranule(&xr, budget, lay, &gc, ls)
					if gc.globalGain >= 255 {
						if ls.noiseOf(&gc, lay, &noise) {
							t.Fatalf("%s/%s/%s budget %d: noiseOf accepted a coding at global_gain %d", blk.name, s.name, st.name, budget, gc.globalGain)
						}
						var full [576]int32
						quantizeGranuleGo(&xr, gc.globalGain, &gc.sf, lay, &full)
						if gc.ix != full {
							truncated++
						}
						continue
					}
					if !ls.noiseOf(&gc, lay, &noise) {
						t.Fatalf("%s/%s/%s budget %d: noiseOf declined a coding at global_gain %d", blk.name, s.name, st.name, budget, gc.globalGain)
					}
					noiseGranule(&xr, &gc.ix, gc.globalGain, &gc.sf, lay, &want)
					for b := range lay.nBands {
						if math.Float64bits(noise[b]) != math.Float64bits(want[b]) {
							t.Fatalf("%s/%s/%s budget %d gg %d band %d: noiseOf %v, noiseGranule %v", blk.name, s.name, st.name, budget, gc.globalGain, b, noise[b], want[b])
						}
					}
				}
			}
		}
	}
	if truncated == 0 {
		t.Fatal("no case reached global_gain 255 with its lines truncated; the guard at 255 is not exercised")
	}
}
