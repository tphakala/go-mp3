package enc

import (
	"fmt"
	"math"
	"testing"
)

// The annex's constants that the kernels hold in combined form.
const (
	refTmnDB   = 15.5 // tone masking noise: how far below a tone its threshold lies, in dB
	refRpelev  = 2.0  // pre-echo limits: against the last threshold
	refRpelev2 = 16.0 // and the one before it
)

// The model runs in float32: its energies must agree with the reference within
// refEnergyTol relative and its thresholds, whose required ratio is a
// polynomial, within refThresholdTol.
const (
	refEnergyTol    = 1e-5
	refThresholdTol = 1e-4
	refEntropyTol   = 1e-4
)

// refTable is what psyRateTable and psyShortTable have in common.
type refTable struct {
	partOfBin, partOfMdctLine     []uint8
	widths                        []int
	lines, mdctLines, quiet, norm []float64
	sprd                          func(b, bb int) float64
}

func refTableLong(rate int) *refTable {
	t := &psyRateTables[rate]
	n := t.nParts
	return &refTable{t.partOfLine[:], t.partOfMdctLine[:], sfbWidthsLong[rate][:], t.lines[:n], t.mlines[:n], t.qthr[:n], t.norm[:n],
		func(b, bb int) float64 { return t.sprd[b][bb] }}
}

func refTableShort(rate int) *refTable {
	t := &psyShortTables[rate]
	n := t.nParts
	return &refTable{t.partOfLine[:], t.partOfBand[:], sfbWidthsShort[rate][:], t.lines[:n], t.mlines[:n], t.qthr[:n], t.norm[:n],
		func(b, bb int) float64 { return t.sprd[b][bb] }}
}

// refThresholds computes the partitions' energies and thresholds from the bins'
// energies r2 and unpredictabilities cw as the annex writes them (ISO/IEC
// 11172-3 D.2.4), in float64 with unrestricted libm. nb1 and nb2 are the last
// two granules' thresholds. Without cw it is the short-block form: noise
// throughout and no history.
func refThresholds(tab *refTable, r2, cw, nb1, nb2 []float64) (e, nb []float64) {
	n := len(tab.lines)
	e, nb = make([]float64, n), make([]float64, n)
	ct := make([]float64, n)
	for i, b := range tab.partOfBin {
		e[b] += r2[i]
		if cw != nil && r2[i] > 0 {
			ct[b] += cw[i] * r2[i]
		}
	}
	for b := range n {
		var ecb, cbs float64
		for bb := range n {
			ecb += e[bb] * tab.sprd(b, bb)
			cbs += ct[bb] * tab.sprd(b, bb)
		}
		tb := 0.0
		if cw != nil && ecb > 0 {
			tb = min(max(-0.299-0.43*math.Log(cbs/ecb), 0), 1)
		}
		nb[b] = ecb * tab.norm[b] * math.Pow(10, -(tb*refTmnDB+(1-tb)*psyNmtDB)/10)
		if cw != nil {
			nb[b] = min(nb[b], refRpelev*nb1[b], refRpelev2*nb2[b])
		}
		nb[b] = max(nb[b], tab.quiet[b])
	}
	return e, nb
}

// refBands distributes e and nb over the scalefactor bands line by line and
// returns the perceptual entropy in bits.
func refBands(tab *refTable, e, nb []float64) (en, xmin []float64, pe float64) {
	line := 0
	for _, width := range tab.widths {
		var x, y float64
		for _, b := range tab.partOfMdctLine[line : line+width] {
			x += e[b] / tab.mdctLines[b]
			y += nb[b] / tab.mdctLines[b]
		}
		line += width
		en, xmin = append(en, x), append(xmin, y)
	}
	for b, l := range tab.lines {
		if ratio := e[b] / nb[b]; ratio > 1 {
			pe += l * math.Log2(ratio)
		}
	}
	return en, xmin, pe
}

func requireClose(t *testing.T, name string, got, want []float64, tol float64) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: %d values, reference has %d", name, len(got), len(want))
	}
	for i, w := range want {
		if d := math.Abs(got[i] - w); !(d <= tol*math.Abs(w)) {
			t.Fatalf("%s[%d] = %g, reference %g (relative difference %.3g)", name, i, got[i], w, d/math.Abs(w))
		}
	}
}

// psyRefPrograms are the inputs of the reference tests: noise, a steady tone,
// whose unpredictability falls below the lower limit of the tonality once two
// granules are past, and a step from quiet to loud, where the pre-echo limit
// binds.
var psyRefPrograms = []struct {
	name string
	gen  func() func(g int, pcm []float64)
}{
	{"noise", func() func(int, []float64) { return noiseGen(101) }},
	{"tone", func() func(int, []float64) { return sineGen(64, 0.5) }},
	{"step", func() func(int, []float64) {
		noise := noiseGen(102)
		return func(g int, pcm []float64) {
			noise(g, pcm)
			for i := range pcm {
				if g < 3 {
					pcm[i] *= 1e-3
				}
			}
		}
	}},
}

// TestPsyModelMatchesReference compares the long-block model with the annex at
// every sample rate: partitions, scalefactor bands and entropy. The bins'
// energies and unpredictabilities, which other tests compare with their
// definitions, are the model's own.
func TestPsyModelMatchesReference(t *testing.T) {
	for rate, sr := range tstSampleRates {
		for _, prog := range psyRefPrograms {
			tab, gen := refTableLong(rate), prog.gen()
			var p PsyModel
			p.Reset(rate)
			nb1, nb2 := make([]float64, len(tab.lines)), make([]float64, len(tab.lines))
			for b := range nb1 {
				nb1[b], nb2[b] = 1e30, 1e30
			}
			pcm := make([]float64, 1024)
			for g := range 5 {
				gen(g, pcm)
				var out PsyOut
				e, nb := analyzeGranule(&p, pcm, &out)
				r2, cw := binStats(&p)
				wantE, wantNb := refThresholds(tab, r2, cw, nb1, nb2)
				wantEn, wantXmin, wantPE := refBands(tab, wantE, wantNb)
				name := fmt.Sprintf("%d Hz %s granule %d ", sr, prog.name, g)
				requireClose(t, name+"e", e, wantE, refEnergyTol)
				requireClose(t, name+"nb", nb, wantNb, refThresholdTol)
				requireClose(t, name+"En", out.En[:], wantEn, refEnergyTol)
				requireClose(t, name+"Xmin", out.Xmin[:], wantXmin, refThresholdTol)
				requireClose(t, name+"PE", []float64{out.PE}, []float64{wantPE}, refEntropyTol)
				nb1, nb2 = nb, nb1
			}
		}
	}
}

// TestPsyShortModelMatchesReference is its short-block sibling, on noise with a
// different level in each window.
func TestPsyShortModelMatchesReference(t *testing.T) {
	for rate, sr := range tstSampleRates {
		tab := refTableShort(rate)
		var p PsyModel
		p.Reset(rate)
		pcm := make([]float64, 1024)
		noiseGen(241)(0, pcm)
		for i := range pcm {
			pcm[i] *= math.Pow(10, -float64(i)/512)
		}
		var out PsyOut
		p.AnalyzeGranule(samples32(pcm), &out)
		spectra := p.spectraShort[repL]

		var wantPES float64
		for w := range 3 {
			spec := spectrumOf(spectra[w][:])
			r2 := make([]float64, 129)
			for i := range r2 {
				r2[i] = (spec[i]*spec[i] + spec[129+i]*spec[129+i]) / psyEnergyScale
			}
			wantE, wantNb := refThresholds(tab, r2, nil, nil, nil)
			wantEn, wantXmin, pe := refBands(tab, wantE, wantNb)
			wantPES += pe
			en, xmin := make([]float64, 13), make([]float64, 13)
			for s := range en {
				en[s], xmin[s] = out.EnS[3*s+w], out.XminS[3*s+w]
			}
			name := fmt.Sprintf("%d Hz window %d ", sr, w)
			requireClose(t, name+"EnS", en, wantEn, refEnergyTol)
			requireClose(t, name+"XminS", xmin, wantXmin, refThresholdTol)
		}
		requireClose(t, fmt.Sprintf("%d Hz PES", sr), []float64{out.PES}, []float64{wantPES}, refEntropyTol)
	}
}
