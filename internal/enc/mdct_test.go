package enc

import (
	"fmt"
	"math"
	"slices"
	"testing"

	"github.com/tphakala/go-mp3/internal/testsignal"
)

// TestMdctWindowKnownAnswer recomputes every MDCTWindow[i] with math.Sin and
// requires agreement with the committed literal within a cross-arch-robust
// tolerance (closeToFormula, filterbank_test.go).
func TestMdctWindowKnownAnswer(t *testing.T) {
	for i := range 36 {
		want := math.Sin(math.Pi / 36 * (float64(i) + 0.5))
		got := MDCTWindow[i]
		if !closeToFormula(got, want) {
			t.Fatalf("MDCTWindow[%d] = %v (bits %x), want %v (bits %x), diff >= %d ULP",
				i, got, math.Float64bits(got), want, math.Float64bits(want), ulpDistance(got, want))
		}
	}
}

// TestMdctShortTablesRecompute recomputes MDCTWindowStart, MDCTWindowStop and
// MDCTWindowShort with math.Sin (test-side libm is legal; see
// TestMdctWindowKnownAnswer) and requires agreement with the committed
// literals within closeToFormula's tolerance, then checks the two
// structural properties the brief calls out: MDCTWindowStart[:18] equals
// MDCTWindow[:18] bit-exactly (both are the same sin(pi/36*(i+0.5)) long
// rise), and MDCTWindowStop is the exact time reverse of MDCTWindowStart
// (decision 3). Finally it freezes a sha256 checksum over the three tables,
// same pattern as TestMdctWindowChecksum.
func TestMdctShortTablesRecompute(t *testing.T) {
	wantStart := func(i int) float64 {
		switch {
		case i < 18:
			return math.Sin(math.Pi / 36 * (float64(i) + 0.5))
		case i < 24:
			return 1.0
		case i < 30:
			return math.Sin(math.Pi / 12 * (float64(i) - 18 + 0.5))
		default:
			return 0.0
		}
	}

	for i := range 36 {
		want := wantStart(i)
		got := MDCTWindowStart[i]
		if !closeToFormula(got, want) {
			t.Fatalf("MDCTWindowStart[%d] = %v (bits %x), want %v (bits %x), diff >= %d ULP",
				i, got, math.Float64bits(got), want, math.Float64bits(want), ulpDistance(got, want))
		}

		wantStop := wantStart(35 - i)
		gotStop := MDCTWindowStop[i]
		if !closeToFormula(gotStop, wantStop) {
			t.Fatalf("MDCTWindowStop[%d] = %v (bits %x), want %v (bits %x), diff >= %d ULP",
				i, gotStop, math.Float64bits(gotStop), wantStop, math.Float64bits(wantStop), ulpDistance(gotStop, wantStop))
		}
	}

	for j := range 12 {
		want := math.Sin(math.Pi / 12 * (float64(j) + 0.5))
		got := MDCTWindowShort[j]
		if !closeToFormula(got, want) {
			t.Fatalf("MDCTWindowShort[%d] = %v (bits %x), want %v (bits %x), diff >= %d ULP",
				j, got, math.Float64bits(got), want, math.Float64bits(want), ulpDistance(got, want))
		}
	}

	for i := range 18 {
		if math.Float64bits(MDCTWindowStart[i]) != math.Float64bits(MDCTWindow[i]) {
			t.Fatalf("MDCTWindowStart[%d] = %v (bits %x), want MDCTWindow[%d] = %v (bits %x) bit-exact",
				i, MDCTWindowStart[i], math.Float64bits(MDCTWindowStart[i]),
				i, MDCTWindow[i], math.Float64bits(MDCTWindow[i]))
		}
	}

	for i := range 36 {
		if math.Float64bits(MDCTWindowStop[i]) != math.Float64bits(MDCTWindowStart[35-i]) {
			t.Fatalf("MDCTWindowStop[%d] = %v (bits %x), want MDCTWindowStart[%d] = %v (bits %x) bit-exact (time reverse)",
				i, MDCTWindowStop[i], math.Float64bits(MDCTWindowStop[i]),
				35-i, MDCTWindowStart[35-i], math.Float64bits(MDCTWindowStart[35-i]))
		}
	}

	const wantHex = "17ed9d9d589c0703b3aaefa0ecc09f66ede6eb1a6092c20dad1ef083d38fd0b7"
	vals := slices.Concat(MDCTWindowStart[:], MDCTWindowStop[:], MDCTWindowShort[:])
	got := sha256Float64s(vals...)
	if got != wantHex {
		t.Fatalf("short mdct tables checksum = %s, want %s", got, wantHex)
	}
}

// TestMdctWindowChecksum guards MDCTWindow's committed literals against
// accidental edits with a golden sha256 over their float64 bit patterns, same
// pattern as TestFBWindowChecksum (filterbank_test.go).
func TestMdctWindowChecksum(t *testing.T) {
	const wantHex = "0c476bbca88ab0f69bfa64fdb319fbb35e45e090986f646113b045e39db0bebc"
	if got := sha256Float64s(MDCTWindow[:]...); got != wantHex {
		t.Fatalf("MDCTWindow checksum = %s, want %s", got, wantHex)
	}
}

// randomSubbands fills a granule of subband samples.
func randomSubbands(seed *uint64) (sub [576]float32) {
	for i := range sub {
		sub[i] = float32(testsignal.LCGSigned(seed))
	}
	return sub
}

// TestMDCTMatchesDefinition compares MDCTGranule with ISO/IEC 11172-3 C.1.5.1
// in float64, for all four block types: the frequency inversion of the odd
// subbands, the window, the cosine sum over 36 or 12 samples, and for all but
// short blocks the alias reduction with the coefficients of Table B.9.
func TestMDCTMatchesDefinition(t *testing.T) {
	tableB9 := []float64{-0.6, -0.535, -0.33, -0.185, -0.095, -0.041, -0.0142, -0.0037}
	seed := uint64(1)
	prev, cur := randomSubbands(&seed), randomSubbands(&seed)

	// mdct is line k of subband b for the len(w) samples from row first on.
	mdct := func(b, k, first int, w []float64, scale float64) float64 {
		n := len(w)
		sum := 0.0
		for i, wi := range w {
			from, row := &prev, first+i
			if row >= 18 {
				from, row = &cur, row-18
			}
			v := float64(from[row*32+b])
			if b%2 == 1 && row%2 == 1 {
				v = -v
			}
			sum += float64(float64(v*wi) * math.Cos(math.Pi/float64(2*n)*float64((2*i+1+n/2)*(2*k+1))))
		}
		return sum * scale
	}
	for blockType, window := range map[int][]float64{
		blockLong: MDCTWindow[:], blockStart: MDCTWindowStart[:], blockShort: MDCTWindowShort[:], blockStop: MDCTWindowStop[:],
	} {
		var want, got [576]float64
		MDCTGranule(&prev, &cur, blockType, &got)
		for i := range want {
			b, k := i/18, i%18
			if blockType == blockShort {
				want[i] = mdct(b, k%6, 6+k/6*6, window, mdctScaleShort)
			} else {
				want[i] = mdct(b, k, 0, window, mdctScale)
			}
		}
		if blockType != blockShort {
			for b := 18; b < 576; b += 18 {
				for i, c := range tableB9 {
					u, d, s := want[b+i], want[b-1-i], math.Sqrt(1+float64(c*c))
					want[b+i], want[b-1-i] = (u-float64(d*c))/s, (float64(u*c)+d)/s
				}
			}
		}
		requireSNR(t, fmt.Sprintf("block type %d", blockType), got[:], want[:], 120) // measured 129 dB or more
	}
}

// BenchmarkMDCTGranule measures the long-block MDCT of one granule.
func BenchmarkMDCTGranule(b *testing.B) {
	seed := uint64(1)
	prev, cur := randomSubbands(&seed), randomSubbands(&seed)
	var xr [576]float64
	b.ReportAllocs()
	for b.Loop() {
		MDCTGranule(&prev, &cur, blockLong, &xr)
	}
}
