package enc

import (
	"fmt"
	"testing"

	"github.com/tphakala/go-mp3/internal/testsignal"
)

// prefixCostLayouts are the long and short band layouts of all three sample
// rates.
var prefixCostLayouts = []*bandLayout{
	&layoutLong[0], &layoutLong[1], &layoutLong[2],
	&layoutShort[0], &layoutShort[1], &layoutShort[2],
}

// prefixCostLayoutName names prefixCostLayouts[i] for failure messages.
func prefixCostLayoutName(i int) string {
	if i >= 3 {
		return fmt.Sprintf("short[%d]", i-3)
	}
	return fmt.Sprintf("long[%d]", i)
}

// loadPairs scans the lines ix and their band classes for the partition part.
func loadPairs(ix *[576]int32, part spectrumPartition, lay *bandLayout) *codedPairs {
	p := new(codedPairs)
	p.load(ix)
	p.loadClasses(ix, part, lay)
	return p
}

// checkRegionCost compares prefixCosts and rangeMin with their Go references
// for one quantized spectrum, with the outputs holding a marker first so a row
// a kernel skips or writes outside its range shows, and every band range's
// table and bits with a walk of pairCost over the range's pairs.
func checkRegionCost(t *testing.T, ix *[576]int32, lay *bandLayout, bigValues int, ctx string) {
	t.Helper()
	part := spectrumPartition{bigValues: bigValues}
	p := loadPairs(ix, part, lay)
	pb := pairBoundaries(lay, bigValues)
	for k := range p.cost {
		for c := range p.cost[k] {
			p.cost[k][c] = uint16(40000 + 40*k + c)
		}
		p.floor[k] = int32(-1000 - k)
	}
	p.cost[0], p.floor[0] = [16]uint16{}, 0
	want := *p
	prefixCosts(&p.idx, &pb, &p.class, lay.nBands, &p.cost, &p.floor)
	prefixCostsGo(&want.idx, &pb, &want.class, lay.nBands, &want.cost, &want.floor)
	if p.cost != want.cost || p.floor != want.floor {
		t.Fatalf("%s bigValues=%d: prefixCosts differs from prefixCostsGo", ctx, bigValues)
	}
	var upTo [289][32]int // upTo[i][tab] is what pairs [0, i) cost under table tab
	for i := range pb[lay.nBands] {
		upTo[i+1] = upTo[i]
		for _, tab := range validBigTables {
			upTo[i+1][tab] += pairCost(bigTables[tab], abs32(ix[2*i]), abs32(ix[2*i+1]))
		}
	}
	for a := range lay.nBands {
		class := uint8(0)
		for b := a + 1; b <= lay.nBands; b++ {
			class = max(class, p.class[b-1])
			wantBits, wantTable := impossibleCost, uint8(0)
			for _, tab := range validBigTables {
				if c := upTo[pb[b]][tab] - upTo[pb[a]][tab]; c < wantBits {
					wantBits, wantTable = c, tab
				}
			}
			if bits, table := p.rangeTable(a, b); bits != wantBits || table != wantTable {
				t.Fatalf("%s bigValues=%d bands [%d,%d): rangeTable = (%d, %d), pair costs give (%d, %d)", ctx, bigValues, a, b, bits, table, wantBits, wantTable)
			}
			if got := p.rangeMin(a, b, class); got != wantBits {
				t.Fatalf("%s bigValues=%d bands [%d,%d): rangeMin = %d, want %d", ctx, bigValues, a, b, got, wantBits)
			}
			if got := rangeMinGo(&p.cost[b], &p.cost[a], &rangeAdjusts[class]); got != wantBits {
				t.Fatalf("%s bigValues=%d bands [%d,%d): rangeMinGo = %d, want %d", ctx, bigValues, a, b, got, wantBits)
			}
		}
	}
}

// TestPairRowsMatchPairCost requires every column of pairRows, adjusted for every
// class a range holding the pair can have, to be pairCost of the table it stands
// for: the table itself, or the cheapest one of an escape family that codes the
// class. A table that cannot code the class must be ruled out. The kernels and the
// Go references read the same rows, so comparing them says nothing about a cell,
// and checkRegionCost sees one only where its table wins a range.
// It also requires pairMin to be the cheapest table's cost.
func TestPairRowsMatchPairCost(t *testing.T) {
	familyCost := func(first int, top, x, y int32) int {
		best := impossibleCost
		for _, bt := range bigTables[first : first+8] {
			if tableTop(bt) >= top {
				best = min(best, pairCost(bt, x, y))
			}
		}
		return best
	}
	for i := range pairRows {
		x, y := int32(i>>4), int32(i&15)
		if got, want := int(pairMin[i]), classPairMin[x][y]; got != want {
			t.Errorf("pair (%d,%d): pairMin = %d, want %d", x, y, got, want)
		}
		for c := max(x, y); c < nMagClasses; c++ {
			top := magClassRep(int(c))
			var want [16]int
			for _, tab := range nonEscBigTables {
				want[tab] = 0xffff
				if tableTop(bigTables[tab]) >= top {
					want[tab] = pairCost(bigTables[tab], x, y)
				}
			}
			want[colFam16], want[colFam24] = familyCost(16, top, x, y), familyCost(24, top, x, y)
			for col := range want {
				if got := int(rangeAdjusts[c].bits(&pairRows[i], &[16]uint16{}, col)); got != want[col] {
					t.Errorf("pair (%d,%d) in a range of class %d, column %d: %d bits, want %d", x, y, c, col, got, want[col])
				}
			}
		}
	}
}

// TestRegionCosts checks the region costs on random spectra whose magnitudes
// span every table's range, over the encoder's layouts and over random ones
// with 1 to 39 bands, some of them empty, with the big values ending anywhere.
func TestRegionCosts(t *testing.T) {
	var seed uint64 = 4242
	for _, scale := range []int32{1, 2, 3, 8, 15, 16, 40, 255, 3000, maxQuant} {
		for li, lay := range prefixCostLayouts {
			for range 8 {
				var ix [576]int32
				fillPrefixCostSpectrum(&seed, &ix, scale)
				ctx := fmt.Sprintf("%s scale=%d", prefixCostLayoutName(li), scale)
				checkRegionCost(t, &ix, lay, partitionSpectrum(&ix).bigValues, ctx)
				checkRegionCost(t, &ix, lay, int(testsignal.LCG(&seed)*289), ctx)
			}
		}
		for range 40 {
			lay := randomPartitionLayout(&seed)
			var ix [576]int32
			fillPrefixCostSpectrum(&seed, &ix, scale)
			checkRegionCost(t, &ix, lay, int(testsignal.LCG(&seed)*289), fmt.Sprintf("random layout nBands=%d scale=%d", lay.nBands, scale))
		}
	}
}

// TestRegionCostsEscapeBounds places magnitudes on both sides of every escape
// table's largest value, taken from bigTables.
func TestRegionCostsEscapeBounds(t *testing.T) {
	edges := []int32{0, 1, 14, 15, 16}
	for _, bt := range &bigTables {
		if bt.linbits > 0 {
			top := tableTop(bt)
			edges = append(edges, top-1, top, min(top+1, maxQuant))
		}
	}
	for li, lay := range prefixCostLayouts {
		for _, x := range edges {
			var ix [576]int32
			for i := range 288 {
				ix[2*i], ix[2*i+1] = x, edges[(i/8)%len(edges)]
				if i%3 == 0 {
					ix[2*i], ix[2*i+1] = -ix[2*i+1], -ix[2*i]
				}
			}
			checkRegionCost(t, &ix, lay, 288, fmt.Sprintf("%s x=%d", prefixCostLayoutName(li), x))
		}
	}
}

// FuzzRegionCostParity drives the layout, the magnitude ceiling and the
// big-values count beyond the fixed sweep.
func FuzzRegionCostParity(f *testing.F) {
	f.Add(uint8(0), uint16(15), uint16(288), uint64(1))
	f.Add(uint8(3), uint16(maxQuant), uint16(100), uint64(2))
	f.Add(uint8(5), uint16(1), uint16(0), uint64(3))
	f.Fuzz(func(t *testing.T, layR uint8, scaleR, bigValuesR uint16, seed uint64) {
		var ix [576]int32
		fillPrefixCostSpectrum(&seed, &ix, int32(scaleR)%(maxQuant+1))
		li := int(layR) % len(prefixCostLayouts)
		checkRegionCost(t, &ix, prefixCostLayouts[li], int(bigValuesR)%289, prefixCostLayoutName(li))
	})
}

// randomPartitionLayout returns a long-block layout with nBands in 1..39 and
// random band widths, a quarter of them zero (including the first band and
// bands in the middle), so pb has repeated boundaries and zero-width bands.
func randomPartitionLayout(seed *uint64) *bandLayout {
	lay := layoutLong[0]
	lay.nBands = 1 + int(testsignal.LCG(seed)*39)
	for b := range lay.width {
		lay.width[b] = 0
		if b < lay.nBands && testsignal.LCG(seed) >= 0.25 {
			lay.width[b] = 2 * (1 + int(testsignal.LCG(seed)*20))
		}
	}
	if lay.nBands > 1 {
		lay.width[0] = 0
	}
	return &lay
}

// TestPrefixCostRejectsBadLayout requires a panic, on every build, for layouts
// the kernels cannot take: nBands above 39 (or negative), and a last pair
// boundary beyond the 288 pairs of a granule (or negative). Where a kernel is linked the dispatcher
// must panic before it runs; elsewhere the Go reference does through its
// bounds checks.
func TestPrefixCostRejectsBadLayout(t *testing.T) {
	cases := []struct {
		name   string
		nBands int
		last   int // pb[nBands] when in range
	}{
		{"nBands 40", 40, 0},
		{"nBands negative", -1, 0},
		{"pb[nBands] beyond ix", 22, 289},
		{"pb[nBands] negative", 22, -1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var pb [40]int
			if tc.nBands >= 0 && tc.nBands < len(pb) {
				pb[tc.nBands] = tc.last
			}
			var p codedPairs
			defer func() {
				if recover() == nil {
					t.Fatal("prefixCosts accepted an out-of-range layout")
				}
			}()
			prefixCosts(&p.idx, &pb, &p.class, tc.nBands, &p.cost, &p.floor)
		})
	}
}

// TestPrefixCostIndexBounds requires every build to take the low byte of a pair
// index, so that no index reads past the 256 rows of pairRows.
func TestPrefixCostIndexBounds(t *testing.T) {
	pb := [40]int{1: 4}
	var got, want codedPairs
	for p, idx := range []uint16{0x0100, 0x01ff, 0x8011, 0xffff} {
		got.idx[p], want.idx[p] = idx, idx&255
	}
	prefixCosts(&got.idx, &pb, &got.class, 1, &got.cost, &got.floor)
	prefixCosts(&want.idx, &pb, &want.class, 1, &want.cost, &want.floor)
	if got.cost != want.cost || got.floor != want.floor {
		t.Errorf("costs %v, want %v", got.cost[1], want.cost[1])
	}
}

// TestPairBoundariesProducerContract pins what the prefix-cost kernels rely on
// and checkPrefixCostLayout does not check: pairBoundaries yields pb[0] = 0, a
// non-decreasing sequence ending at min(layout pairs, bigValues) within the 288
// pairs of ix, for every layout and every bigValues in 0..288.
func TestPairBoundariesProducerContract(t *testing.T) {
	layouts := make([]*bandLayout, 0, 6)
	for r := range 3 {
		layouts = append(layouts, &layoutLong[r], &layoutShort[r])
	}
	for _, lay := range layouts {
		pairs := 0
		for k := range lay.nBands {
			pairs += lay.width[k] / 2
		}
		for bigValues := 0; bigValues <= 288; bigValues++ {
			pb := pairBoundaries(lay, bigValues)
			prev := 0
			if pb[0] != 0 {
				t.Fatalf("nBands %d bigValues %d: pb[0] = %d, want 0", lay.nBands, bigValues, pb[0])
			}
			for k := 1; k <= lay.nBands; k++ {
				if pb[k] < prev {
					t.Fatalf("nBands %d bigValues %d: pb[%d] = %d below pb[%d] = %d", lay.nBands, bigValues, k, pb[k], k-1, prev)
				}
				prev = pb[k]
			}
			if want := min(pairs, bigValues); pb[lay.nBands] != want {
				t.Fatalf("nBands %d bigValues %d: pb[nBands] = %d, want %d", lay.nBands, bigValues, pb[lay.nBands], want)
			}
		}
	}
}

// fillPrefixCostSpectrum fills ix with signed magnitudes up to scale that taper
// toward the top of the spectrum, the shape quantized granules have.
func fillPrefixCostSpectrum(seed *uint64, ix *[576]int32, scale int32) {
	for i := range ix {
		frac := float64(576-i) / 576
		v := int32(testsignal.LCG(seed) * float64(scale+1) * frac)
		if testsignal.LCG(seed) < 0.5 {
			v = -v
		}
		ix[i] = v
	}
}
