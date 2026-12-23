package enc

import (
	"math"
	"slices"
	"testing"

	"github.com/tphakala/go-mp3/internal/testsignal"
)

// TestQuantLinesExact requires the float32 rule to give quantizeBandGo's result
// on every line it does not report, for lines within 2^-41 to 2^-15 of every
// kind of rounding boundary, at every gain and amplification, through the three
// tables the encoder scales with. It also bounds how often ordinary lines are
// reported: reporting everything would be right and slow.
func TestQuantLinesExact(t *testing.T) {
	seed := uint64(0x9E3779B97F4A7C15)
	r := func(n int) int { return int(testsignal.LCG(&seed) * float64(n)) }
	offsets := []float64{0x1p-52, 0x1p-41, 0x1p-33, 0x1p-29, 0x1p-26}
	reported, lines := 0, 0
	check := func(x float64, gg, extra int) (unsure bool) {
		t.Helper()
		q := quantGainBase - gg + extra
		src := [2]float64{x}
		sgn := [2]float32{float32(x)}
		var x34, y [2]float32
		absPow34(x34[:], sgn[:])
		scaleLines(y[:], x34[:], ampStep[extra])
		var want, got [2]int32
		quantizeBandGo(want[:], src[:], stepQ(q))
		unsure = quantizeLinesGo(got[:], y[:], sgn[:], expStepHi[quantGainBase-gg-qMin])
		if !unsure && got != want {
			t.Fatalf("x=%v gg=%d extra=%d: %d, float64 rule %d", x, gg, extra, got[0], want[0])
		}
		if u := quantizeLinesGo(got[:], x34[:], sgn[:], expStepHi[q-qMin]); !u && got != want {
			t.Fatalf("x=%v q=%d: %d through expStepHi, float64 rule %d", x, q, got[0], want[0])
		}
		if b := boundMag(float32(y[0] * gainStepLo[gg])); b > abs32(want[0]) && want[0] != maxQuant && want[0] != -maxQuant {
			t.Fatalf("x=%v gg=%d extra=%d: bound magnitude %d above %d", x, gg, extra, b, want[0])
		}
		return unsure
	}
	for range 400_000 {
		gg, extra := r(256), r(maxExtraQuarters+1)
		q := quantGainBase - gg + extra
		m := 1 + r(20)
		if r(2) == 0 {
			m = 1 + r(maxQuant+2)
		}
		x := boundaryLine(m, q, 0)
		x *= 1 + float64(float64(r(4001)-2000)*offsets[r(len(offsets))])
		if r(2) == 0 {
			x = -x
		}
		check(x, gg, extra)

		// A line anywhere within the first few hundred steps.
		v := float64(testsignal.LCG(&seed)) * float64(int(1)<<r(9))
		if check(v/stepQ(q), gg, extra) {
			reported++
		}
		lines++
	}
	if limit := lines / 1000; reported > limit {
		t.Errorf("%d of %d ordinary lines reported, want at most %d", reported, lines, limit)
	}
	for _, x := range []float64{0, math.Copysign(0, -1), 5e-324, 1e-300, 0x1p-149, 0x1p-126, 0x1p-90, 0x1p-84, 0x1p-83, -0x1p-82} {
		for gg := range 256 {
			check(x, gg, 0)
			check(x, gg, maxExtraQuarters)
		}
	}
}

// quantLinesInput draws scaled lines around the magnitudes the step 1 maps to
// themselves, from silent to clipping, with some exactly on a boundary.
func quantLinesInput(seed *uint64) (y, sgn [576]float32) {
	scale := math.Ldexp(1, int(testsignal.LCG(seed)*18)-3)
	for i := range y {
		v := testsignal.LCG(seed) * scale
		if i%7 == 3 {
			v = math.Floor(v) + (1 - quantRounding)
		}
		if i%31 == 5 {
			v = 0
		}
		y[i], sgn[i] = float32(v), float32(testsignal.LCG(seed)-0.5)
		if i%13 == 2 {
			sgn[i] = 0 // only the sign bit counts, so the line stays positive
		}
	}
	return y, sgn
}

// checkQuantLines compares quantizeLines with quantizeLinesGo on n lines from
// off, and requires the lines after them to stay as they were.
func checkQuantLines(t *testing.T, y, sgn *[576]float32, off, n int, step float32) {
	t.Helper()
	const mark = -77777
	var got, want [576]int32
	for i := range got {
		got[i], want[i] = mark, mark
	}
	end := off + n
	gu := quantizeLines(got[off:end], y[off:], sgn[off:], step)
	wu := quantizeLinesGo(want[off:end], y[off:], sgn[off:], step)
	if gu != wu {
		t.Fatalf("off %d n %d step %v: unsure %v, reference %v", off, n, step, gu, wu)
	}
	if got != want {
		for i := range got {
			if got[i] != want[i] {
				t.Fatalf("off %d n %d step %v line %d (y=%v): %d, reference %d", off, n, step, i, y[i], got[i], want[i])
			}
		}
	}
}

func TestQuantLinesParity(t *testing.T) {
	seed := uint64(1)
	for n := 1; n <= 576; n++ {
		y, sgn := quantLinesInput(&seed)
		checkQuantLines(t, &y, &sgn, int(testsignal.LCG(&seed)*float64(577-n)), n, 1)
		checkQuantLines(t, &y, &sgn, 0, n, expStepHi[int(testsignal.LCG(&seed)*qSpan)])
	}
}

// TestLinesBounds requires a panic, on every build, for an input shorter than the
// output, whose array goes on after it.
func TestLinesBounds(t *testing.T) {
	lines := func(n int) []float32 { return make([]float32, n, 8) }
	for _, n := range []int{5, 6} { // quantizeLinesGo takes the odd length
		for _, tc := range []struct {
			name string
			call func(short int)
		}{
			{"quantizeLines, y", func(short int) { quantizeLines(make([]int32, n), lines(n-short), lines(n), 1) }},
			{"quantizeLines, sgn", func(short int) { quantizeLines(make([]int32, n), lines(n), lines(n-short), 1) }},
			{"absPow34", func(short int) { absPow34(lines(n), lines(n-short)) }},
			{"scaleLines", func(short int) { scaleLines(lines(n), lines(n-short), 1) }},
		} {
			if panics(func() { tc.call(0) }) {
				t.Errorf("%s: %d lines refused", tc.name, n)
			}
			if !panics(func() { tc.call(1) }) {
				t.Errorf("%s: %d lines from %d", tc.name, n, n-1)
			}
		}
	}
}

func FuzzQuantLinesParity(f *testing.F) {
	f.Add(uint64(1), uint16(575), uint16(0), math.Float32bits(1))
	f.Add(uint64(2), uint16(3), uint16(9), math.Float32bits(0.37))
	f.Add(uint64(3), uint16(157), uint16(418), math.Float32bits(900))
	f.Fuzz(func(t *testing.T, seed uint64, n, off uint16, bits uint32) {
		step := math.Float32frombits(bits &^ (1 << 31))
		if !(step <= 0x1p62) {
			return
		}
		size := 1 + int(n)%576
		y, sgn := quantLinesInput(&seed)
		checkQuantLines(t, &y, &sgn, int(off)%(577-size), size, step)
	})
}

// TestMaxExponent requires maxExponent to be the last exponent whose band
// quantizes within maxQuant, for magnitudes around every step of the scale.
func TestMaxExponent(t *testing.T) {
	fits := func(m float64, q int) bool {
		v := m * stepQ(q)
		return math.Sqrt(v*math.Sqrt(v))+quantRounding <= maxQuant
	}
	check := func(m float64) {
		t.Helper()
		q := maxExponent(m)
		if q < qMin-1 || q >= qMin+qSpan || q >= qMin && !fits(m, q) || q < qMin+qSpan-1 && fits(m, q+1) {
			t.Fatalf("maxExponent(%v) = %d", m, q)
		}
	}
	for q := qMin - 2; q < qMin+qSpan+2; q++ {
		m := fitMax / stepQ(q)
		for _, v := range []float64{m, math.Nextafter(m, 0), math.Nextafter(m, math.Inf(1)), m * 1.1} {
			check(v)
		}
	}
	for _, m := range []float64{0, 5e-324, 1e-30, 1e300, math.MaxFloat64, math.Inf(1)} {
		check(m)
	}
}

// boundaryLine returns the magnitude that quantizes to m-1 or m at exponent q
// depending on the last bits, moved by ulps of them.
func boundaryLine(m, q, ulps int) float64 {
	x := math.Pow(float64(m)-quantRounding, 4.0/3) / stepQ(q)
	return math.Float64frombits(uint64(int64(math.Float64bits(x)) + int64(ulps)))
}

// TestReportedLinesAreRedone plants lines float32 cannot decide, within a few
// float64 steps of a rounding boundary, and requires every user of
// quantizeLines to return what quantizeBandGo gives. The oracle tests meet such
// lines only by chance.
func TestReportedLinesAreRedone(t *testing.T) {
	seed := uint64(23)
	r := func(n int) int { return int(testsignal.LCG(&seed) * float64(n)) }
	ls := new(loopSpectrum)
	reported := 0
	for trial := range 400 {
		lay := prefixCostLayouts[trial%len(prefixCostLayouts)]
		sf := randomScfState(&seed, lay)
		gg := 120 + r(100)
		var xr [576]float64
		off := 0
		for b := range lay.nBands {
			// One boundary line, the band's largest, among lines well below it.
			q := quantGainBase - gg + sf.bandExtraQuarters(b, lay)
			m := 2 + r(300)
			peak := boundaryLine(m, q, r(9)-4)
			for i := range lay.width[b] {
				xr[off+i] = peak * float64(testsignal.LCG(&seed)*0.9)
			}
			xr[off+r(lay.width[b])] = -peak
			off += lay.width[b]
		}
		ls.reset(&xr, lay)
		ls.setAmp(&sf)
		var got, want [576]int32
		if quantizeLines(got[:], ls.y[:], ls.sgn[:], expStepHi[quantGainBase-gg-qMin]) {
			reported++
		}
		ls.quantizeAt(gg, &got)
		quantizeGranuleGo(&xr, gg, &sf, lay, &want)
		if got != want {
			t.Fatalf("trial %d gain %d: quantizeAt differs from quantizeBandGo", trial, gg)
		}
		off = 0
		for b := range lay.nBands {
			w := lay.width[b]
			q := quantGainBase - gg + sf.bandExtraQuarters(b, lay)
			if n, exact := ls.bandNoiseAt(b, off, w, q-qMin), bandNoise(xr[off:off+w], want[off:off+w], stepQ(-q)); n != exact {
				t.Fatalf("trial %d gain %d band %d: bandNoiseAt = %v, want %v", trial, gg, b, n, exact)
			}
			off += w
		}
		ls.pairs.load(&got)
		part := ls.pairs.scan.partition()
		ls.bandClasses(gg, part)
		if !slices.Equal(ls.pairs.class[:lay.nBands], loadPairs(&got, part, lay).class[:lay.nBands]) {
			t.Fatalf("trial %d gain %d: bandClasses differs from the lines' classes", trial, gg)
		}
	}
	if reported < 300 {
		t.Fatalf("only %d of 400 spectra held a line float32 could not decide", reported)
	}
}

// TestLoopSpectrumReset requires a reset between two spectra coded under
// the same scalefactors to scale the second one too, and to keep the hint of
// the last gain search.
func TestLoopSpectrumReset(t *testing.T) {
	seed := uint64(3)
	lay := &layoutLong[0]
	sf := quantizeMaxScf(lay)
	a, b := probeSpectrum(&seed, 0, 3000), probeSpectrum(&seed, 1, 3000)
	used, fresh := new(loopSpectrum), new(loopSpectrum)
	used.reset(&a, lay)
	used.setAmp(&sf)
	hint := used.firstAdmissibleGain(2000)
	used.reset(&b, lay)
	if hint == 0 || used.hint != hint {
		t.Errorf("hint %d after reset, the search before it answered %d", used.hint, hint)
	}
	used.setAmp(&sf)
	fresh.reset(&b, lay)
	fresh.setAmp(&sf)
	if used.y != fresh.y {
		t.Fatal("the second spectrum's lines are not scaled")
	}
}
