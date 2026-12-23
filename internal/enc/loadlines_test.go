package enc

import (
	"math"
	"testing"

	"github.com/tphakala/go-mp3/internal/testsignal"
)

// loadedLines is what loadLines writes, with a mark in what it has to leave alone.
type loadedLines struct {
	sgn, x34   [576]float32
	top, roots [40]float32
}

// loadLinesWith runs f, loadLines or loadLinesGo, on xr under lay.
func loadLinesWith(f func(*[576]float64, *[39]int, int, *[576]float32, *[576]float32, *[40]float32, *[40]float32), xr *[576]float64, lay *bandLayout) (l loadedLines) {
	for i := range l.top {
		l.top[i], l.roots[i] = 12345, 12345
	}
	f(xr, &lay.width, lay.nBands, &l.sgn, &l.x34, &l.top, &l.roots)
	return l
}

// checkLoadLines compares loadLines with loadLinesGo bit for bit, on lines over
// scale powers of two with some zeros of both signs and some below float32's range.
func checkLoadLines(t *testing.T, seed *uint64, lay *bandLayout, scale int) {
	t.Helper()
	var xr [576]float64
	for i := range xr {
		switch xr[i] = math.Ldexp(testsignal.LCGSigned(seed), int(testsignal.LCG(seed)*float64(scale))-scale/2); i % 37 {
		case 5:
			xr[i] = 0
		case 11:
			xr[i] = math.Copysign(0, -1)
		case 17:
			xr[i] = math.Ldexp(xr[i], -140)
		}
	}
	got, want := loadLinesWith(loadLines, &xr, lay), loadLinesWith(loadLinesGo, &xr, lay)
	for i := range xr {
		if math.Float32bits(got.sgn[i]) != math.Float32bits(want.sgn[i]) || math.Float32bits(got.x34[i]) != math.Float32bits(want.x34[i]) {
			t.Fatalf("line %d (%v): %x and %x, reference %x and %x", i, xr[i], got.sgn[i], got.x34[i], want.sgn[i], want.x34[i])
		}
	}
	if got.top != want.top || got.roots != want.roots {
		t.Fatalf("bands: peaks %v and roots %v, reference %v and %v", got.top, got.roots, want.top, want.roots)
	}
}

func TestLoadLinesParity(t *testing.T) {
	seed := uint64(1)
	for _, lay := range prefixCostLayouts {
		for scale := range 60 {
			checkLoadLines(t, &seed, lay, scale)
		}
	}
}

func FuzzLoadLinesParity(f *testing.F) {
	f.Add(uint64(1), uint8(0), uint8(20))
	f.Add(uint64(2), uint8(4), uint8(255))
	f.Fuzz(func(t *testing.T, seed uint64, layout, scale uint8) {
		checkLoadLines(t, &seed, prefixCostLayouts[int(layout)%len(prefixCostLayouts)], int(scale))
	})
}

// TestLoadLinesDefinition checks the reference against what it is to compute, in float64.
func TestLoadLinesDefinition(t *testing.T) {
	seed := uint64(9)
	near := func(got float32, want float64) bool { return math.Abs(float64(got)-want) <= 1e-6*want }
	for _, lay := range prefixCostLayouts {
		xr := probeSpectrum(&seed, 1, 3000)
		l := loadLinesWith(loadLinesGo, &xr, lay)
		i := 0
		for b := range lay.nBands {
			top, roots := 0.0, 0.0
			for end := i + lay.width[b]; i < end; i++ {
				a := math.Abs(xr[i])
				top, roots = max(top, a), roots+math.Sqrt(a)
				if l.sgn[i] != float32(xr[i]) || !near(l.x34[i], math.Pow(a, 0.75)) {
					t.Fatalf("line %d (%v): %v and %v", i, xr[i], l.sgn[i], l.x34[i])
				}
			}
			if !near(l.top[b], top) || !near(l.roots[b], roots) {
				t.Fatalf("band %d of %d: peak %v and roots %v, want %v and %v", b, lay.nBands, l.top[b], l.roots[b], top, roots)
			}
		}
	}
}

// TestLoadLinesLayout requires every build to do nothing without a band and to refuse a
// layout wider than a spectrum.
func TestLoadLinesLayout(t *testing.T) {
	var xr [576]float64
	if panics(func() { loadLinesWith(loadLines, &xr, &bandLayout{}) }) {
		t.Error("a layout without bands panics")
	}
	wide := layoutLong[0]
	wide.width[21] += 2
	if !panics(func() { loadLinesWith(loadLines, &xr, &wide) }) {
		t.Error("a layout of 578 lines was accepted")
	}
	for _, widths := range [][2]int{{3, 5}, {-8, 584}, {math.MaxInt/2 + 1, math.MaxInt/2 + 1}} { // the kernels step by 2 and count down
		odd := bandLayout{nBands: 2}
		copy(odd.width[:], widths[:])
		if !panics(func() { loadLinesWith(loadLines, &xr, &odd) }) {
			t.Errorf("bands of %v lines were accepted", widths)
		}
	}
}
