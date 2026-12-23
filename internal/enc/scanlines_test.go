package enc

import (
	"slices"
	"testing"

	"github.com/tphakala/go-mp3/internal/testsignal"
)

// scanInput draws a quantized granule: magnitudes up to scale tapering off, a
// run of lines at most 1 after them and zeros at the top, the shape that puts
// the partition's boundaries at every offset within a pair, quad and block.
func scanInput(seed *uint64, scale int32) (ix [576]int32) {
	big := int(testsignal.LCG(seed) * 577)
	ones := big + int(testsignal.LCG(seed)*float64(577-big))
	for i := range ones {
		top := float64(scale) + 1
		if i >= big {
			top = 2
		}
		ix[i] = int32(testsignal.LCG(seed) * top)
		if testsignal.LCG(seed) < 0.5 {
			ix[i] = -ix[i]
		}
	}
	return ix
}

// checkScan compares scanLines with scanLinesGo, and what a scan says of the
// granule with the walks over its lines: partitionSpectrum and count1Cost.
func checkScan(t *testing.T, ix *[576]int32) {
	t.Helper()
	var got, want codedPairs
	got.load(ix)
	scanLinesGo(ix, &want.idx, &want.scan)
	if got.idx != want.idx || got.scan != want.scan {
		t.Fatalf("scanLines differs from scanLinesGo: %+v, want %+v (lines %v)", got.scan, want.scan, *ix)
	}
	part := partitionSpectrum(ix)
	if p := got.scan.partition(); p != part {
		t.Fatalf("partition %+v, partitionSpectrum %+v (lines %v)", p, part, *ix)
	}
	gotBits, gotTable := got.scan.count1Bits(part)
	wantBits, wantTable := count1Cost(ix, part)
	if gotBits != wantBits || gotTable != wantTable {
		t.Fatalf("count1Bits (%d, %d), count1Cost (%d, %d) (lines %v)", gotBits, gotTable, wantBits, wantTable, *ix)
	}
}

func TestScanLines(t *testing.T) {
	var seed uint64 = 31
	for trial := range 6000 {
		ix := scanInput(&seed, []int32{1, 2, 14, 15, 16, 255, 256, 300, maxQuant}[trial%9])
		checkScan(t, &ix)
	}
	// One line alone, at every position: 1 and the largest magnitude.
	for i := range 576 {
		for _, v := range []int32{1, -1, 2, -maxQuant} {
			var ix [576]int32
			ix[i] = v
			checkScan(t, &ix)
		}
	}
}

func FuzzScanLinesParity(f *testing.F) {
	f.Add(uint64(1), uint16(1))
	f.Add(uint64(2), uint16(maxQuant))
	f.Fuzz(func(t *testing.T, seed uint64, scale uint16) {
		ix := scanInput(&seed, int32(scale)%(maxQuant+1))
		checkScan(t, &ix)
	})
}

// TestBandClasses requires bandClasses, which quantizes the band maxima, to give
// the classes of the quantized lines themselves, at every gain a spectrum codes
// at and with the big values ending where the partition puts them.
func TestBandClasses(t *testing.T) {
	var seed uint64 = 17
	ls := new(loopSpectrum)
	for trial := range 60 {
		lay := prefixCostLayouts[trial%len(prefixCostLayouts)]
		xr := probeSpectrum(&seed, trial%4, (float64(testsignal.LCG(&seed)*3)+0.01)*30000)
		sf := randomScfState(&seed, lay)
		ls.reset(&xr, lay)
		ls.setAmp(&sf)
		for gg := ls.minGain; gg < 256; gg++ {
			var ix [576]int32
			ls.quantizeAt(gg, &ix)
			ls.pairs.load(&ix)
			part := ls.pairs.scan.partition()
			ls.bandClasses(gg, &ix, part)
			if got, want := ls.pairs.class[:lay.nBands], loadPairs(&ix, part, lay).class[:lay.nBands]; !slices.Equal(got, want) {
				t.Fatalf("trial %d gain %d bigValues %d: classes %v, want %v", trial, gg, part.bigValues, got, want)
			}
		}
	}
}
