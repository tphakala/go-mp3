package enc

import (
	"math"
	"slices"
	"testing"

	"github.com/tphakala/go-mp3/internal/testsignal"
)

// Test-side copies of the generator's defining formulas (libm allowed in
// tests). Constants mirror the generator config; see the plan's
// verify-against-annex checklist.
const (
	tstAthClampDB = 70.0
	tstAnchorDB   = 96.0
	tstSpreadCut  = -100.0
)

func tstBark(f float64) float64 {
	return 13*math.Atan(0.00076*f) + 3.5*math.Atan((f/7500)*(f/7500))
}

func tstAthDB(f float64) float64 {
	k := f / 1000
	a := 3.64*math.Pow(k, -0.8) - 6.5*math.Exp(-0.6*(k-3.3)*(k-3.3)) + 1e-3*k*k*k*k
	return math.Min(a, tstAthClampDB)
}

func tstSprdDB(dz float64) float64 {
	tmpx := 0.0
	if dz >= 0.5 && dz <= 2.5 {
		t := dz - 0.5
		tmpx = 8 * math.Min(t*t-2*t, 0)
	}
	tmpy := 15.811389 + 7.5*(dz+0.474) - 17.5*math.Sqrt(1+(dz+0.474)*(dz+0.474))
	return tmpx + tmpy
}

func tstFLine(i, sr int) float64 {
	x := float64(i)
	if i == 0 {
		x = 0.5 // half-bin floor: keeps the ATH pole at DC finite
	}
	return x * float64(sr) / 1024
}

var tstSampleRates = [3]int{44100, 48000, 32000}

// TestPsyPartitionStructure validates the committed partition geometry
// STRUCTURALLY (contiguity, coverage, the 1/3-Bark rule) instead of
// re-deriving the boundary walk, so a 1-ulp libm difference on another
// architecture cannot flip a boundary comparison and fail the test; the
// frozen checksums are the bit authority.
func TestPsyPartitionStructure(t *testing.T) { //nolint:dupl // structurally identical to TestPsyShortPartitionStructure by design (same construction discipline, decision 8); the long table's dimensions (513 lines, psyRateTables, tstFLine) differ from the short one's, so this is not the same test
	for sri, sr := range tstSampleRates {
		tab := &psyRateTables[sri]
		if tab.nParts < 1 || tab.nParts > psyMaxParts {
			t.Fatalf("sr=%d: nParts = %d out of range", sr, tab.nParts)
		}
		// partOfLine: starts at 0, non-decreasing, steps of at most 1,
		// ends at nParts-1; lines[] matches the counts; every partition
		// has at least one line.
		if tab.partOfLine[0] != 0 || int(tab.partOfLine[512]) != tab.nParts-1 {
			t.Fatalf("sr=%d: partOfLine endpoints %d..%d", sr, tab.partOfLine[0], tab.partOfLine[512])
		}
		counts := make([]int, tab.nParts)
		for i := range 513 {
			if i > 0 {
				d := int(tab.partOfLine[i]) - int(tab.partOfLine[i-1])
				if d < 0 || d > 1 {
					t.Fatalf("sr=%d: partOfLine jump %d at line %d", sr, d, i)
				}
			}
			counts[tab.partOfLine[i]]++
		}
		for b := range tab.nParts {
			if counts[b] < 1 || float64(counts[b]) != tab.lines[b] {
				t.Fatalf("sr=%d part %d: %d lines, table says %v", sr, b, counts[b], tab.lines[b])
			}
			// Bark span of the partition's lines <= 1/3 plus slack for the
			// boundary rule (a partition closes when the NEXT line would
			// exceed the step).
			lo, hi := -1, -1
			for i := range 513 {
				if int(tab.partOfLine[i]) == b {
					if lo < 0 {
						lo = i
					}
					hi = i
				}
			}
			if span := tstBark(tstFLine(hi, sr)) - tstBark(tstFLine(lo, sr)); span > 1.0/3.0+1e-9 {
				t.Fatalf("sr=%d part %d: bark span %.4f > 1/3", sr, b, span)
			}
			// bval sits inside the partition's bark range.
			if bv := tab.bval[b]; bv < tstBark(tstFLine(lo, sr))-1e-9 || bv > tstBark(tstFLine(hi, sr))+1e-9 {
				t.Fatalf("sr=%d part %d: bval %.4f outside [%f, %f]", sr, b,
					bv, tstBark(tstFLine(lo, sr)), tstBark(tstFLine(hi, sr)))
			}
		}
		// bval strictly increasing.
		for b := 1; b < tab.nParts; b++ {
			if tab.bval[b] <= tab.bval[b-1] {
				t.Fatalf("sr=%d: bval not increasing at %d", sr, b)
			}
		}
	}
}

// TestPsyMdctLineMap recomputes partOfMdctLine exactly: MDCT line k maps
// to the FFT line nearest (k+0.5)*1024/1152; no rounding ties exist on
// that rational grid (proof in the plan), so the recomputation is
// platform-exact.
func TestPsyMdctLineMap(t *testing.T) {
	for sri := range tstSampleRates {
		tab := &psyRateTables[sri]
		counts := make([]float64, tab.nParts)
		for k := range 576 {
			idx := min(int((float64(k)+0.5)*1024/1152+0.5), 512)
			if tab.partOfMdctLine[k] != tab.partOfLine[idx] {
				t.Fatalf("sri=%d: partOfMdctLine[%d] = %d, want %d",
					sri, k, tab.partOfMdctLine[k], tab.partOfLine[idx])
			}
			counts[tab.partOfMdctLine[k]]++
		}
		for b := range tab.nParts {
			if tab.mlines[b] != counts[b] {
				t.Fatalf("sri=%d part %d: mlines %v, want %v", sri, b, tab.mlines[b], counts[b])
			}
		}
	}
}

// TestPsyTableValues recomputes qthr, norm, and sprd from the defining
// formulas GIVEN the committed partition structure, within a relative
// tolerance that absorbs test-side libm variation (the committed hex
// literals are the runtime truth; checksums pin the bits).
func TestPsyTableValues(t *testing.T) {
	const relTol = 1e-9
	relOK := func(got, want float64) bool {
		if want == 0 {
			return got == 0
		}
		return math.Abs((got-want)/want) <= relTol
	}
	// Full-scale-sine anchor energy from the window's closed form.
	norm := math.Sqrt(8.0 / 3.0)
	var wsum float64
	for i := range 1024 {
		wsum += norm * 0.5 * (1 - math.Cos(2*math.Pi*float64(i)/1024))
	}
	fullBin := (wsum / 2) * (wsum / 2)

	for sri, sr := range tstSampleRates {
		tab := &psyRateTables[sri]
		for b := range tab.nParts {
			var q float64
			for i := range 513 {
				if int(tab.partOfLine[i]) == b {
					q += fullBin * math.Pow(10, (tstAthDB(tstFLine(i, sr))-tstAnchorDB)/10)
				}
			}
			if !relOK(tab.qthr[b], q) {
				t.Errorf("sri=%d qthr[%d] = %g, recompute %g", sri, b, tab.qthr[b], q)
			}
			var rowSum float64
			for bb := range tab.nParts {
				want := 0.0
				if d := tstSprdDB(tab.bval[b] - tab.bval[bb]); d > tstSpreadCut {
					want = math.Pow(10, d/10)
				}
				if !relOK(tab.sprd[b][bb], want) {
					t.Errorf("sri=%d sprd[%d][%d] = %g, recompute %g", sri, b, bb, tab.sprd[b][bb], want)
				}
				rowSum += tab.sprd[b][bb]
			}
			if !relOK(tab.norm[b], 1/rowSum) {
				t.Errorf("sri=%d norm[%d] = %g, recompute %g", sri, b, tab.norm[b], 1/rowSum)
			}
			if tab.qthr[b] <= 0 {
				t.Errorf("sri=%d qthr[%d] = %g, want > 0", sri, b, tab.qthr[b])
			}
		}
		// Spreading shape: the diagonal is each row's maximum and rows
		// decay monotonically for the first few steps on both sides.
		for b := 2; b < tab.nParts-2; b++ {
			d := tab.sprd[b][b]
			for _, bb := range []int{b - 1, b + 1} {
				if tab.sprd[b][bb] >= d {
					t.Errorf("sri=%d: sprd[%d][%d] >= diagonal", sri, b, bb)
				}
			}
			if tab.sprd[b][b-2] > tab.sprd[b][b-1] || tab.sprd[b][b+2] > tab.sprd[b][b+1] {
				t.Errorf("sri=%d: spreading row %d not decaying near diagonal", sri, b)
			}
		}
	}
	if psyLog2TenOver10 <= 0.332 || psyLog2TenOver10 >= 0.3325 {
		t.Errorf("psyLog2TenOver10 = %v, want log2(10)/10 ~= 0.33219", psyLog2TenOver10)
	}
}

// psyTablesSHA / psyLineMapsSHA freeze the tables (same procedure as the
// increment 2 checksums: run once empty, paste the printed digests).
const (
	psyTablesSHA   = "2f0d28bf6e42201d63b246b4326cad0b1c56ebf50b5e7e719f2c3240907f34fa"
	psyLineMapsSHA = "5c5701887ff346c39c9a254d1c170d777a81b6646bd99e20e4ca04546c8b2b71"
)

func TestPsyTablesChecksum(t *testing.T) {
	var vs []float64
	var us []uint16
	for sri := range psyRateTables {
		tab := &psyRateTables[sri]
		vs = append(vs, float64(tab.nParts))
		vs = append(vs, tab.lines[:]...)
		vs = append(vs, tab.mlines[:]...)
		vs = append(vs, tab.bval[:]...)
		vs = append(vs, tab.qthr[:]...)
		vs = append(vs, tab.norm[:]...)
		for b := range tab.sprd { //nolint:gocritic // false positive: tab.sprd[b][:] depends on the loop variable b, this flattens a 2D matrix, not a repeated value
			vs = append(vs, tab.sprd[b][:]...)
		}
		for _, v := range tab.partOfLine {
			us = append(us, uint16(v))
		}
		for _, v := range tab.partOfMdctLine {
			us = append(us, uint16(v))
		}
	}
	vs = append(vs, psyLog2TenOver10)
	gotF, gotU := sha256Float64s(vs...), sha256U16(us...)
	if psyTablesSHA == "" || psyLineMapsSHA == "" {
		t.Fatalf("FREEZE ME:\nconst psyTablesSHA = %q\nconst psyLineMapsSHA = %q", gotF, gotU)
	}
	if gotF != psyTablesSHA {
		t.Fatalf("psy float tables changed: %s, frozen %s", gotF, psyTablesSHA)
	}
	if gotU != psyLineMapsSHA {
		t.Fatalf("psy line maps changed: %s, frozen %s", gotU, psyLineMapsSHA)
	}
}

// tstFLineShort is tstFLine's short-path sibling: FFT line i of the
// 256-point transform maps to frequency i*sr/256 (four times the spacing
// of tstFLine's i*sr/1024, since the short window is a quarter of the long
// one's length but still spans the full 0..sr/2 Nyquist range in 129 bins
// instead of 513), with the same half-bin floor at DC.
func tstFLineShort(i, sr int) float64 {
	x := float64(i)
	if i == 0 {
		x = 0.5
	}
	return x * float64(sr) / 256
}

// TestPsyShortPartitionStructure is TestPsyPartitionStructure's short-path
// sibling: same structural checks (contiguity, coverage, the 1/3-Bark
// rule, strictly increasing bval) over psyShortTables' 129-line domain
// instead of psyRateTables' 513-line one.
func TestPsyShortPartitionStructure(t *testing.T) { //nolint:dupl // structurally identical to TestPsyPartitionStructure by design (same construction discipline, decision 8); the short table's dimensions (129 lines, psyShortTables, tstFLineShort) differ from the long one's, so this is not the same test
	for sri, sr := range tstSampleRates {
		tab := &psyShortTables[sri]
		if tab.nParts < 1 || tab.nParts > psyMaxPartsS {
			t.Fatalf("sr=%d: nParts = %d out of range", sr, tab.nParts)
		}
		if tab.partOfLine[0] != 0 || int(tab.partOfLine[128]) != tab.nParts-1 {
			t.Fatalf("sr=%d: partOfLine endpoints %d..%d", sr, tab.partOfLine[0], tab.partOfLine[128])
		}
		counts := make([]int, tab.nParts)
		for i := range 129 {
			if i > 0 {
				d := int(tab.partOfLine[i]) - int(tab.partOfLine[i-1])
				if d < 0 || d > 1 {
					t.Fatalf("sr=%d: partOfLine jump %d at line %d", sr, d, i)
				}
			}
			counts[tab.partOfLine[i]]++
		}
		for b := range tab.nParts {
			if counts[b] < 1 || float64(counts[b]) != tab.lines[b] {
				t.Fatalf("sr=%d part %d: %d lines, table says %v", sr, b, counts[b], tab.lines[b])
			}
			lo, hi := -1, -1
			for i := range 129 {
				if int(tab.partOfLine[i]) == b {
					if lo < 0 {
						lo = i
					}
					hi = i
				}
			}
			if span := tstBark(tstFLineShort(hi, sr)) - tstBark(tstFLineShort(lo, sr)); span > 1.0/3.0+1e-9 {
				t.Fatalf("sr=%d part %d: bark span %.4f > 1/3", sr, b, span)
			}
			if bv := tab.bval[b]; bv < tstBark(tstFLineShort(lo, sr))-1e-9 || bv > tstBark(tstFLineShort(hi, sr))+1e-9 {
				t.Fatalf("sr=%d part %d: bval %.4f outside [%f, %f]", sr, b,
					bv, tstBark(tstFLineShort(lo, sr)), tstBark(tstFLineShort(hi, sr)))
			}
		}
		for b := 1; b < tab.nParts; b++ {
			if tab.bval[b] <= tab.bval[b-1] {
				t.Fatalf("sr=%d: bval not increasing at %d", sr, b)
			}
		}
	}
}

// TestPsyShortMdctLineMap recomputes partOfBand exactly: short-window
// coding-order line k maps to the FFT line nearest (k+0.5)*256/384 (this
// task's derivation of the long path's (k+0.5)*1024/1152 ratio, psytables.go's
// psyShortTable doc comment); the same numerator/denominator parity that
// rules out rounding ties on the long grid rules them out here, so the
// recomputation is platform-exact. Also confirms mlines is never zero: the
// model's division by it (newPsyTables) would give an infinite share for a
// zero-count partition.
func TestPsyShortMdctLineMap(t *testing.T) {
	for sri := range tstSampleRates {
		tab := &psyShortTables[sri]
		counts := make([]float64, tab.nParts)
		for k := range 192 {
			idx := min(int((float64(k)+0.5)*256/384+0.5), 128)
			if tab.partOfBand[k] != tab.partOfLine[idx] {
				t.Fatalf("sri=%d: partOfBand[%d] = %d, want %d",
					sri, k, tab.partOfBand[k], tab.partOfLine[idx])
			}
			counts[tab.partOfBand[k]]++
		}
		for b := range tab.nParts {
			if tab.mlines[b] != counts[b] {
				t.Fatalf("sri=%d part %d: mlines %v, want %v", sri, b, tab.mlines[b], counts[b])
			}
			if tab.mlines[b] == 0 {
				t.Fatalf("sri=%d part %d: mlines is zero, newPsyTables would divide by zero", sri, b)
			}
		}
	}
}

// TestPsyShortTableValues is TestPsyTableValues's short-path sibling:
// recomputes qthr, norm, and sprd from the same defining formulas, using
// the 256-point Hann window's own full-scale-sine anchor energy instead of
// the 1024-point window's.
func TestPsyShortTableValues(t *testing.T) {
	const relTol = 1e-9
	relOK := func(got, want float64) bool {
		if want == 0 {
			return got == 0
		}
		return math.Abs((got-want)/want) <= relTol
	}
	norm := math.Sqrt(8.0 / 3.0)
	var wsum float64
	for i := range 256 {
		wsum += norm * 0.5 * (1 - math.Cos(2*math.Pi*float64(i)/256))
	}
	fullBin := (wsum / 2) * (wsum / 2)

	for sri, sr := range tstSampleRates {
		tab := &psyShortTables[sri]
		for b := range tab.nParts {
			var q float64
			for i := range 129 {
				if int(tab.partOfLine[i]) == b {
					q += fullBin * math.Pow(10, (tstAthDB(tstFLineShort(i, sr))-tstAnchorDB)/10)
				}
			}
			if !relOK(tab.qthr[b], q) {
				t.Errorf("sri=%d qthr[%d] = %g, recompute %g", sri, b, tab.qthr[b], q)
			}
			var rowSum float64
			for bb := range tab.nParts {
				want := 0.0
				if d := tstSprdDB(tab.bval[b] - tab.bval[bb]); d > tstSpreadCut {
					want = math.Pow(10, d/10)
				}
				if !relOK(tab.sprd[b][bb], want) {
					t.Errorf("sri=%d sprd[%d][%d] = %g, recompute %g", sri, b, bb, tab.sprd[b][bb], want)
				}
				rowSum += tab.sprd[b][bb]
			}
			if !relOK(tab.norm[b], 1/rowSum) {
				t.Errorf("sri=%d norm[%d] = %g, recompute %g", sri, b, tab.norm[b], 1/rowSum)
			}
			if tab.qthr[b] <= 0 {
				t.Errorf("sri=%d qthr[%d] = %g, want > 0", sri, b, tab.qthr[b])
			}
		}
	}
}

// psyShortTablesSHA / psyShortLineMapsSHA freeze psyShortTables, the same
// procedure as psyTablesSHA / psyLineMapsSHA above.
const (
	psyShortTablesSHA   = "4dc56f329bac85c1b055b5816eca465b7b9f53b98024d191a5651f209f47d29a"
	psyShortLineMapsSHA = "95a2546db6a749059103ddc7cc5a4f2dca4e139eebbe9e2d92b188e057a2ec2a"
)

func TestPsyShortTablesChecksum(t *testing.T) {
	var vs []float64
	var us []uint16
	for sri := range psyShortTables {
		tab := &psyShortTables[sri]
		vs = append(vs, float64(tab.nParts))
		vs = append(vs, tab.lines[:]...)
		vs = append(vs, tab.bval[:]...)
		vs = append(vs, tab.qthr[:]...)
		vs = append(vs, tab.norm[:]...)
		vs = append(vs, tab.mlines[:]...)
		for b := range tab.sprd { //nolint:gocritic // false positive: tab.sprd[b][:] depends on the loop variable b, this flattens a 2D matrix, not a repeated value
			vs = append(vs, tab.sprd[b][:]...)
		}
		for _, v := range tab.partOfLine {
			us = append(us, uint16(v))
		}
		for _, v := range tab.partOfBand {
			us = append(us, uint16(v))
		}
	}
	gotF, gotU := sha256Float64s(vs...), sha256U16(us...)
	if psyShortTablesSHA == "" || psyShortLineMapsSHA == "" {
		t.Fatalf("FREEZE ME:\nconst psyShortTablesSHA = %q\nconst psyShortLineMapsSHA = %q", gotF, gotU)
	}
	if gotF != psyShortTablesSHA {
		t.Fatalf("psy short float tables changed: %s, frozen %s", gotF, psyShortTablesSHA)
	}
	if gotU != psyShortLineMapsSHA {
		t.Fatalf("psy short line maps changed: %s, frozen %s", gotU, psyShortLineMapsSHA)
	}
}

// polarUnpredictability is the annex's polar form (r/f extrapolation),
// evaluated with unrestricted test-side libm: the independent reference
// proving that the kernel's form without angles computes the same quantity.
func polarUnpredictability(re, im, re1, im1, re2, im2 float64) float64 {
	r := math.Hypot(re, im)
	r1 := math.Hypot(re1, im1)
	r2m := math.Hypot(re2, im2)
	if r1 == 0 || r2m == 0 || (r == 0 && 2*r1-r2m == 0) {
		return 1
	}
	f := math.Atan2(im, re)
	f1 := math.Atan2(im1, re1)
	f2 := math.Atan2(im2, re2)
	rp := 2*r1 - r2m
	fp := 2*f1 - f2
	num := math.Hypot(r*math.Cos(f)-rp*math.Cos(fp), r*math.Sin(f)-rp*math.Sin(fp))
	return num / (r + math.Abs(rp))
}

// samples32 rounds the 1024 samples of an analysis window to float32.
func samples32(pcm []float64) *[1024]float32 {
	var w [1024]float32
	for i := range w {
		w[i] = float32(pcm[i])
	}
	return &w
}

// unscaled returns the first n of the model's energies v without their scale.
func unscaled(v []float32, n int) []float64 {
	out := make([]float64, n)
	for i := range out {
		out[i] = float64(v[i]) / psyEnergyScale
	}
	return out
}

// analyzeGranule runs p's long-block analysis on one window and returns every
// partition's energy and threshold.
func analyzeGranule(p *PsyModel, pcm []float64, out *PsyOut) (e, nb []float64) {
	p.transform(repL, samples32(pcm))
	p.analyzeLong(repL, out)
	h, n := &p.history[repL], psyRateTables[p.srIndex].nParts
	return unscaled(p.e[:], n), unscaled(h.nb[h.last][:], n)
}

// analyzeWindow runs p's short-block analysis on short window w of the 1024
// samples alone and returns every partition's energy and threshold.
func analyzeWindow(p *PsyModel, pcm []float64, w int) (e, nb []float64) {
	p.transformShort(repL, samples32(pcm))
	s := &p.spectraShort[repL]
	s[2] = s[w] // the scratch keeps what the last window left
	p.analyzeShort(repL, new(PsyOut))
	n := psyShortTables[p.srIndex].nParts
	return unscaled(p.e[:], n), unscaled(p.nbShort[:], n)
}

// binStats returns the energy and the unpredictability of every bin after
// analyzeGranule; the latter is NaN for a bin without energy.
func binStats(p *PsyModel) (r2, cw []float64) {
	r2, cw = unscaled(p.energy[:], 513), unscaled(p.energy[specLn:], 513)
	for i := range cw {
		cw[i] /= r2[i]
	}
	return r2, cw
}

// TestPsyCartesianMatchesPolar compares every bin's unpredictability with the
// annex's polar form over eight granules of noise, the fourth silent. The first
// two and the two after the silence have no two granules of history and must
// give exactly 1 (rule R3); the others show that the history moves on by one
// granule at a time, also across the silence.
func TestPsyCartesianMatchesPolar(t *testing.T) {
	const silent = 3
	var p PsyModel
	p.Reset(0)
	seed := uint64(31)
	var spec [8][]float64 // 513 real parts, then 513 imaginary ones
	predicted := 0
	for g := range spec {
		pcm := make([]float64, 1024)
		if g != silent {
			for i := range pcm {
				pcm[i] = testsignal.LCGSigned(&seed)
			}
		}
		analyzeGranule(&p, pcm, new(PsyOut))
		spec[g] = spectrumOf(p.spectra[repL][:])
		r2, cw := binStats(&p)
		for i := range 513 {
			if g == silent {
				if r2[i] != 0 {
					t.Fatalf("granule %d bin %d: energy %v in silence", g, i, r2[i])
				}
				continue
			}
			if g < 2 || g == silent+1 || g == silent+2 {
				if cw[i] != 1 {
					t.Fatalf("granule %d bin %d: unpredictability %v without history, want exactly 1", g, i, cw[i])
				}
				continue
			}
			predicted++
			x, x1, x2 := spec[g], spec[g-1], spec[g-2]
			want := polarUnpredictability(x[i], x[513+i], x1[i], x1[513+i], x2[i], x2[513+i])
			if d := math.Abs(cw[i] - want); d > 1e-5 {
				t.Fatalf("granule %d bin %d: unpredictability %v, polar form %v", g, i, cw[i], want)
			}
			if cw[i] > 1 {
				t.Fatalf("granule %d bin %d: unpredictability %v above 1", g, i, cw[i])
			}
		}
	}
	if predicted != 3*513 {
		t.Fatalf("%d bins compared with the polar form, want 3 granules of them", predicted)
	}
}

func TestPsySineUnpredictability(t *testing.T) {
	// A steady exact-bin sine is perfectly predictable: after two warmup
	// granules, the unpredictability at the tone's bin must be near 0. White
	// noise is not: its mean must be large. The computation is the same on every
	// architecture; the bounds leave a margin to the measured values.
	const bin = 64           // 64 * 44100/1024 = 2756 Hz
	const sineCeil = 1e-6    // measured 0
	const noiseFloor = 0.512 // measured 0.7315
	_, _, p := analyzeN(0, 5, sineGen(bin, 0.5))
	if _, cw := binStats(p); cw[bin] > sineCeil {
		t.Errorf("steady sine: unpredictability %v, want at most %v", cw[bin], sineCeil)
	}
	_, _, p = analyzeN(0, 5, noiseGen(51))
	_, cw := binStats(p)
	var mean float64
	for _, c := range cw[1:512] {
		mean += c / 511
	}
	if mean < noiseFloor {
		t.Errorf("white noise: mean unpredictability %v, want at least %v", mean, noiseFloor)
	}
}

// analyzeN runs n granules of a generator function through the long-block
// analysis and returns the last one's partitions and the model.
func analyzeN(srIndex, n int, gen func(g int, pcm []float64)) (e, nb []float64, p *PsyModel) {
	p = new(PsyModel)
	p.Reset(srIndex)
	pcm := make([]float64, 1024)
	for g := range n {
		gen(g, pcm)
		e, nb = analyzeGranule(p, pcm, new(PsyOut))
	}
	return e, nb, p
}

func sineGen(bin int, amp float64) func(int, []float64) {
	return func(g int, pcm []float64) {
		for i := range pcm {
			n := g*576 + i
			pcm[i] = amp * math.Cos(2*math.Pi*float64(bin)*float64(n)/1024)
		}
	}
}

func noiseGen(seed uint64) func(int, []float64) {
	s := seed
	return func(_ int, pcm []float64) {
		for i := range pcm {
			pcm[i] = testsignal.LCGSigned(&s) * 0.5
		}
	}
}

func TestPsyThresholdFloor(t *testing.T) {
	quiet := &psyRateTables[0].qthr
	for _, gen := range []func(int, []float64){
		sineGen(64, 0.5), noiseGen(71),
		func(_ int, pcm []float64) { clear(pcm) }, // silence
	} {
		_, nb, _ := analyzeN(0, 4, gen)
		requireFloor(t, nb, quiet[:])
	}
}

// requireFloor fails if a threshold lies below the threshold in quiet.
func requireFloor(t *testing.T, nb, quiet []float64) {
	t.Helper()
	for b, v := range nb {
		if v < quiet[b]*(1-1e-7) { // the model rounds its table to float32
			t.Fatalf("partition %d: threshold %g below the threshold in quiet %g", b, v, quiet[b])
		}
	}
}

func TestPsyTonalityContrast(t *testing.T) {
	// A steady sine demands more SNR (tonal masker, flat TMN 15.5 dB)
	// than white noise (NMT 5.5 dB): e/nb at the masker's partition must
	// be clearly larger for the sine. Measured: 20.90 dB and 4.53 dB.
	const bin = 64
	tab := &psyRateTables[0]
	e, nb, _ := analyzeN(0, 5, sineGen(bin, 0.5))
	b := tab.partOfLine[bin]
	sineDB := 10 * math.Log10(e[b]/nb[b])
	e, nb, _ = analyzeN(0, 5, noiseGen(81))
	noiseDB := meanRatioDB(t, e, nb, tab.qthr[:])

	if sineDB < 18 {
		t.Errorf("sine: e/nb = %.1f dB at masker partition, want >= 18", sineDB)
	}
	if noiseDB > sineDB-10 {
		t.Errorf("noise mean e/nb = %.1f dB, want at least 10 dB below sine's %.1f", noiseDB, sineDB)
	}
}

// meanRatioDB is the mean energy-to-threshold ratio in dB over the partitions
// away from both ends whose threshold is not the one in quiet.
func meanRatioDB(t *testing.T, e, nb, quiet []float64) float64 {
	t.Helper()
	var sum, count float64
	for b := 5; b < len(e)-5; b++ {
		if e[b] > 0 && nb[b] > quiet[b]*(1+1e-7) {
			sum += 10 * math.Log10(e[b]/nb[b])
			count++
		}
	}
	if count == 0 {
		t.Fatal("no partition exceeds the threshold in quiet, nothing measured")
	}
	return sum / count
}

// requireSpread fails unless a tone in partition b raises its neighbors'
// thresholds above the threshold in quiet, less so further up.
func requireSpread(t *testing.T, b int, nb, quiet []float64) {
	t.Helper()
	if nb[b+1] <= quiet[b+1]*(1+1e-7) || nb[b-1] <= quiet[b-1]*(1+1e-7) {
		t.Fatalf("neighbors of tone partition %d not elevated above the threshold in quiet", b)
	}
	if !(nb[b] > nb[b+2] && nb[b+2] > nb[b+4]) {
		t.Errorf("upward spreading not decaying: nb[b]=%g nb[b+2]=%g nb[b+4]=%g", nb[b], nb[b+2], nb[b+4])
	}
}

func TestPsySpreadingEffect(t *testing.T) {
	const bin = 128
	tab := &psyRateTables[0]
	_, nb, _ := analyzeN(0, 5, sineGen(bin, 0.5))
	requireSpread(t, int(tab.partOfLine[bin]), nb, tab.qthr[:])
}

func TestPsyPreEchoRule(t *testing.T) {
	// Quiet history then a loud attack: the attack granule's threshold must be
	// twice the quiet one, far below what the loud granule alone would give.
	_, quiet, p := analyzeN(0, 4, sineGen(64, 1e-4))
	pcm := make([]float64, 1024)
	sineGen(64, 0.9)(4, pcm)
	_, loud := analyzeGranule(p, pcm, new(PsyOut))
	b := psyRateTables[0].partOfLine[64]
	if loud[b] != 2*quiet[b] {
		t.Errorf("attack threshold %g after a quiet one of %g, want twice that", loud[b], quiet[b])
	}
}

func TestPsyModelSilenceAndTransientPE(t *testing.T) {
	// Silence has no entropy at all: no partition's energy exceeds its
	// threshold. A click after it must give a spike (measured 2423.65 bits).
	var out PsyOut
	pcm := make([]float64, 1024)
	_, _, p := analyzeN(0, 4, func(int, []float64) {})
	analyzeGranule(p, pcm, &out)
	if out.PE != 0 {
		t.Errorf("silence PE = %v, want 0", out.PE)
	}
	for i := 900; i < 1024; i++ {
		pcm[i] = 0.9
	}
	analyzeGranule(p, pcm, &out)
	if out.PE < 2000 {
		t.Errorf("transient PE = %v, want a spike (>= 2000)", out.PE)
	}
}

// TestPsyModelLevelAnchor gates roadmap D9: a tone at the assumed quiet
// threshold (ATH at its frequency, under the full-scale = 96 dB SPL
// anchor) must land within a few dB of its partition's qthr.
func TestPsyModelLevelAnchor(t *testing.T) {
	const bin = 90 // 90*44100/1024 ~ 3876 Hz, near the ATH minimum
	f := float64(bin) * 44100 / 1024
	ampDB := tstAthDB(f) - tstAnchorDB // dB below full scale
	e, _, _ := analyzeN(0, 5, sineGen(bin, math.Pow(10, ampDB/20)))
	tab := &psyRateTables[0]
	b := tab.partOfLine[bin]
	if got := 10 * math.Log10(e[b]/tab.qthr[b]); math.Abs(got) > 6 {
		t.Errorf("quiet-threshold tone: partition energy %.1f dB relative to qthr, want within +-6 dB", got)
	}
}

// TestPsyScaleHeadroom runs the weakest tone the encoder does not store as
// silence and requires every value of the model to stay far above float32's
// subnormal numbers (2^-126), which would make the analysis several times
// slower on x86. Measured: 2^-55.6; without psyScale it is a subnormal number.
func TestPsyScaleHeadroom(t *testing.T) {
	_, _, p := analyzeN(0, 6, sineGen(64, 2e-9))
	smallest := math.Inf(1)
	for _, v := range [][]float32{p.energy[:], p.e[:], p.ct[:], p.history[repL].nb[p.history[repL].last][:]} {
		for _, x := range v {
			if x > 0 {
				smallest = min(smallest, float64(x))
			}
		}
	}
	if smallest < 0x1p-80 || math.IsInf(smallest, 0) {
		t.Errorf("smallest positive value 2^%.1f, want at least 2^-80", math.Log2(smallest))
	}
	t.Logf("smallest positive value 2^%.1f", math.Log2(smallest))
}

func TestPsyModelEnergyMonotone(t *testing.T) {
	// Doubling the input amplitude quadruples En (energy domain) and
	// never lowers Xmin (thresholds track the masker).
	run := func(amp float64) ([22]float64, [22]float64) {
		_, _, p := analyzeN(0, 4, sineGen(64, amp))
		pcm := make([]float64, 1024)
		sineGen(64, amp)(4, pcm)
		var out PsyOut
		analyzeGranule(p, pcm, &out)
		return out.En, out.Xmin
	}
	en1, x1 := run(0.2)
	en2, x2 := run(0.4)
	b := 0
	for s := range 22 {
		if en1[s] > en1[b] {
			b = s
		}
	}
	if r := en2[b] / en1[b]; math.Abs(r-4) > 0.2 {
		t.Errorf("En scaling: x4 expected on 2x amplitude, got %v", r)
	}
	for s := range 22 {
		if x2[s] < x1[s]*(1-1e-6) {
			t.Errorf("Xmin[%d] decreased on louder input: %g -> %g", s, x1[s], x2[s])
		}
	}
}

// The short windows are the 256 samples from 64, 256 and 448 on of the
// 1024-sample buffer AnalyzeGranule receives (transformShort).

func TestPsyShortSpreadingEffect(t *testing.T) {
	const bin = 40 // 40*44100/256 ~ 6891 Hz; the matching 1024-domain bin is 4x
	tab := &psyShortTables[0]
	pcm := make([]float64, 1024)
	sineGen(4*bin, 0.5)(0, pcm)
	var p PsyModel
	p.Reset(0)
	for w := range 3 {
		_, nb := analyzeWindow(&p, pcm, w)
		requireSpread(t, int(tab.partOfLine[bin]), nb, tab.qthr[:])
	}
}

// TestPsyShortNoiseFloor confirms that the short path's required SNR is the
// fixed noise-masker one. White noise's mean e/nb over the partitions away from
// both ends is 3.60 dB, below psyNmtDB because the spreading averages over the
// neighbors. The ceiling gates against drifting toward the 15.5 dB of a tonal
// masker.
func TestPsyShortNoiseFloor(t *testing.T) {
	pcm := make([]float64, 1024)
	noiseGen(211)(0, pcm)
	var p PsyModel
	p.Reset(0)
	e, nb := analyzeWindow(&p, pcm, 0)
	const noiseCeil = 10.0
	if db := meanRatioDB(t, e, nb, psyShortTables[0].qthr[:]); db > noiseCeil {
		t.Errorf("white noise: mean e/nb = %.2f dB, want <= %.1f dB (NMT-dominated, not tonal)", db, noiseCeil)
	}
}

func TestPsyShortThresholdFloor(t *testing.T) {
	var p PsyModel
	p.Reset(0)
	pcm := make([]float64, 1024)
	for _, gen := range []func(int, []float64){
		sineGen(160, 0.5), noiseGen(221), func(_ int, pcm []float64) { clear(pcm) },
	} {
		gen(0, pcm)
		for w := range 3 {
			_, nb := analyzeWindow(&p, pcm, w)
			requireFloor(t, nb, psyShortTables[0].qthr[:])
		}
	}
}

// TestPsyShortPerWindowResolution is the reason short blocks exist: a
// burst confined to window 2's own span must raise window 2's XminS bands
// relative to window 0's, which sees none of it. Under the decision-11
// re-centered window (gStart = 224: window 0 spans [64,320), window 1
// [256,512), window 2 [448,704)), the burst sits in pcm[600:678), inside
// window 2's span but outside both window 0's and window 1's. Measured once
// (deterministic across arches) after the decision-11 re-centering: sum0 =
// 980.6863938210277, sum2 = 3476.569584518944 (ratio 3.545x). The floor
// below is tightened to that measurement with margin (2.5x, comfortably
// below the measured 3.545x).
func TestPsyShortPerWindowResolution(t *testing.T) {
	var p PsyModel
	p.Reset(0)
	pcm := make([]float64, 1024)
	clear(pcm)
	for i := 600; i < 678; i++ {
		pcm[i] = 0.9
	}
	var out PsyOut
	p.AnalyzeGranule(samples32(pcm), &out)
	var sum0, sum2 float64
	for s := range 13 {
		sum0 += out.XminS[3*s+0]
		sum2 += out.XminS[3*s+2]
	}
	if sum2 <= sum0*2.5 {
		t.Errorf("window 2 (containing the burst) XminS sum = %g, want clearly above window 0's %g", sum2, sum0)
	}
}

// TestPsyShortPESSpike is TestPsyModelSilenceAndTransientPE's short-path
// sibling. Measured once (deterministic across arches, so the margin below
// is not a source of cross-arch flakiness): silence PES = 0 exactly;
// transient PES (the same repositioned burst TestPsyShortPerWindowResolution
// uses, decision-11 re-centering) = 157.4854063118873. The floor is
// tightened to that measurement with margin: >= 100 (about 37% below
// measured).
func TestPsyShortPESSpike(t *testing.T) {
	var p PsyModel
	p.Reset(0)
	pcm := make([]float64, 1024)
	var out PsyOut
	for range 4 {
		clear(pcm)
		p.AnalyzeGranule(samples32(pcm), &out)
	}
	if out.PES > 0.01 {
		t.Errorf("silence PES = %v, want near 0", out.PES)
	}
	clear(pcm)
	for i := 600; i < 678; i++ {
		pcm[i] = 0.9
	}
	p.AnalyzeGranule(samples32(pcm), &out)
	if out.PES < 100 {
		t.Errorf("transient PES = %v, want a spike (>= 100)", out.PES)
	}
}

func TestPsyModelAllocs(t *testing.T) {
	var p PsyModel
	p.Reset(0)
	pcm := make([]float64, 1024)
	noiseGen(131)(0, pcm)
	in := samples32(pcm)
	var out PsyOut
	if n := testing.AllocsPerRun(50, func() { p.AnalyzeGranule(in, &out) }); n != 0 {
		t.Fatalf("AnalyzeGranule allocates: %v allocs per run, want 0", n)
	}
}

// BenchmarkPsy measures one representation's analysis of one granule: the long
// one, as it runs on every granule, and the short one on top of it.
func BenchmarkPsy(b *testing.B) {
	pcm := make([]float64, 1024)
	noiseGen(1)(0, pcm)
	in := samples32(pcm)
	var p PsyModel
	p.Reset(0)
	var out PsyOut
	b.Run("transform", func(b *testing.B) {
		for b.Loop() {
			p.transform(repL, in)
		}
	})
	b.Run("long", func(b *testing.B) {
		for b.Loop() {
			p.analyzeLong(repL, &out)
		}
	})
	b.Run("short", func(b *testing.B) {
		for b.Loop() {
			p.transformShort(repL, in)
			p.analyzeShort(repL, &out)
		}
	})
	b.Run("midSide", func(b *testing.B) {
		for b.Loop() {
			p.midSide()
		}
	})
}

// psyXrCalibrationShortWarmup/Granules mirror internal/dec's
// TestPsyXrCalibration constants (psyXrCalibrationWarmup/Granules): enough
// leading granules for the filterbank+MDCT overlap history and the
// re-centered psymodel window (design decision 11: pcmWindowCenterOffset =
// 224 samples of lookahead) to fill with entirely real content before
// accumulation starts.
const (
	psyXrCalibrationShortWarmup   = 8
	psyXrCalibrationShortGranules = 20
)

// TestPsyXrCalibrationShort measures and freezes XminScaleShort (design
// decision 14's contingency): the SAME ratio methodology internal/dec's
// TestPsyXrCalibration uses for XminScale (sum(xr[i]^2 over a coding
// band)/PsyOut.EnS[band], density-floored, median-of-medians across a
// 3-sample-rate x 2-program grid of STATIONARY content), generalized to
// short coding bands. Lives in this package (not internal/dec, where
// XminScale's own calibration lives) purely for direct access to the
// unexported blockShort/reorderShort/pcmWindowCenterOffset
// symbols the short-block DSP chain needs; the independence property that
// matters (bypassing Encoder/quantizeBandGo/outerLoop entirely, so the
// freeze is not tautological) is preserved identically.
//
// Decision 14 predicted XminScale itself would apply unchanged to XminS.
// That prediction did not hold: this measurement found a systematic,
// tightly-clustered factor of about 15.76x XminScale (the six per-case
// medians span only 1.31e-05 to 1.53e-05, TIGHTER than XminScale's own
// long-block calibration grid), surfaced by a genuine
// TestEncoderMaskingContract regression (a hard silence-to-full-amplitude
// onset became fixable only after freezing this separate constant).
// psyXrCalibrationShortMedian measures ONE (sample rate, program) case's
// median sum(xr[i]^2 over a short coding band)/PsyOut.EnS[band] ratio,
// density-floored: the per-case body TestPsyXrCalibrationShort's grid
// loop calls, factored out to keep that loop's own complexity low.
func psyXrCalibrationShortMedian(t *testing.T, sr, srIndex int, gen func(sr, n int) []float64) (med float64, n int) {
	t.Helper()
	swidths := &sfbWidthsShort[srIndex]

	// pcmWindowCenterOffset leading samples so granule 0's re-centered
	// window (decision 11) never reads before the buffer; granule g's own
	// samples then start at offset pcmWindowCenterOffset + g*576.
	total := pcmWindowCenterOffset + (psyXrCalibrationShortWarmup+psyXrCalibrationShortGranules+1)*576
	pcm := gen(sr, total)

	samples := make([]float32, HistoryLen+len(pcm)-pcmWindowCenterOffset) // zeros, then granule 0 on
	for i, v := range pcm[pcmWindowCenterOffset:] {
		samples[HistoryLen+i] = float32(v)
	}
	var prev, cur [576]float32
	var xrRaw, xr [576]float64
	var psy PsyModel
	psy.Reset(srIndex)
	var psyOut PsyOut

	var sumXr, sumEn [39]float64
	for g := range psyXrCalibrationShortWarmup + psyXrCalibrationShortGranules {
		AnalyzeSubbands((*[HistoryLen + 576]float32)(samples[g*576:]), &cur)
		MDCTGranule(&prev, &cur, blockShort, &xrRaw)
		prev = cur
		reorderShort(&xrRaw, &xr, swidths)

		start := g * 576 // pcmWindowCenterOffset earlier than granule g's own first sample (at pcmWindowCenterOffset+g*576)
		psy.AnalyzeGranule(samples32(pcm[start:start+1024]), &psyOut)

		if g < psyXrCalibrationShortWarmup {
			continue
		}
		i := 0
		for s := range 13 {
			w := swidths[s]
			for win2 := range 3 {
				b := 3*s + win2
				for range w {
					sumXr[b] += xr[i] * xr[i]
					i++
				}
				sumEn[b] += psyOut.EnS[b]
			}
		}
	}

	maxDensity := 0.0
	var density [39]float64
	for b := range 39 {
		w := swidths[b/3]
		if w == 0 {
			continue
		}
		density[b] = sumEn[b] / float64(w)
		if density[b] > maxDensity {
			maxDensity = density[b]
		}
	}

	var ratios []float64
	for b := range 36 { // nScf for short: the highest triple carries no scalefactor
		if sumEn[b] <= 0 || maxDensity <= 0 || density[b]/maxDensity < psyXrCalibrationDensityFloorShort {
			continue
		}
		ratios = append(ratios, sumXr[b]/sumEn[b])
	}
	slices.Sort(ratios)
	if len(ratios) == 0 {
		t.Fatalf("sr=%d: no band survived the density floor; nothing to calibrate against", sr)
	}
	return ratios[len(ratios)/2], len(ratios)
}

// TestPsyXrCalibrationShort measures and freezes XminScaleShort (design
// decision 14's contingency): the SAME ratio methodology internal/dec's
// TestPsyXrCalibration uses for XminScale (sum(xr[i]^2 over a coding
// band)/PsyOut.EnS[band], density-floored, median-of-medians across a
// 3-sample-rate x 2-program grid of STATIONARY content), generalized to
// short coding bands. Lives in this package (not internal/dec, where
// XminScale's own calibration lives) purely for direct access to the
// unexported blockShort/reorderShort/pcmWindowCenterOffset
// symbols the short-block DSP chain needs; the independence property that
// matters (bypassing Encoder/quantizeBandGo/outerLoop entirely, so the
// freeze is not tautological) is preserved identically.
//
// Decision 14 predicted XminScale itself would apply unchanged to XminS.
// That prediction did not hold: this measurement found a systematic,
// tightly-clustered factor of about 15.76x XminScale (the six per-case
// medians span only 1.31e-05 to 1.53e-05, TIGHTER than XminScale's own
// long-block calibration grid), surfaced by a genuine
// TestEncoderMaskingContract regression (a hard silence-to-full-amplitude
// onset became fixable only after freezing this separate constant).
func TestPsyXrCalibrationShort(t *testing.T) {
	rates := []int{44100, 48000, 32000}
	programs := []struct {
		name string
		gen  func(sr, n int) []float64
	}{
		{"lcgNoise", func(_, n int) []float64 {
			seed := uint64(0xC0FFEE)
			x := make([]float64, n)
			for i := range x {
				x[i] = testsignal.LCGSigned(&seed) * 0.3
			}
			return x
		}},
		{"multiTone", func(sr, n int) []float64 {
			return testsignal.MultiTone(sr, n, 0, 0.5)
		}},
	}

	caseMedians := make([]float64, 0, len(rates)*len(programs))
	for srIndex, sr := range rates {
		for _, prog := range programs {
			med, n := psyXrCalibrationShortMedian(t, sr, srIndex, prog.gen)
			t.Logf("sr=%d program=%s median ratio = %v (n=%d surviving bands)", sr, prog.name, med, n)
			caseMedians = append(caseMedians, med)
		}
	}

	slices.Sort(caseMedians)
	overall := caseMedians[len(caseMedians)/2]
	t.Logf("median-of-medians (candidate XminScaleShort) = %#v", overall)

	if XminScaleShort == 0 {
		t.Fatalf("FREEZE ME: const XminScaleShort float64 = %#v", overall)
	}
	for _, r := range caseMedians {
		if rel := r / XminScaleShort; rel < 0.25 || rel > 4 {
			t.Errorf("case median %v is more than 4x from frozen XminScaleShort %v (ratio %v)", r, XminScaleShort, rel)
		}
	}
}

// psyXrCalibrationDensityFloorShort mirrors internal/dec's
// psyXrCalibrationDensityFloor (0.02): the same density-relative exclusion
// rule, needed here because that constant lives in package dec.
const psyXrCalibrationDensityFloorShort = 0.02
