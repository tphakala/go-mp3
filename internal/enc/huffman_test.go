package enc

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"slices"
	"testing"

	"github.com/tphakala/go-mp3/internal/bits"
	"github.com/tphakala/go-mp3/internal/testsignal"
)

// allHuffCodeTables lists every distinct transcribed ISO Table B.7
// codeword slice: the 15 real big-values code arrays (table16Codes and
// table24Codes represent their whole escape family; the family members
// differ only in linbits, not codewords) plus count1A. Table 0's
// synthetic {0,0} placeholder is deliberately excluded: it is not a
// transcribed table, just the "0 bits, all-zero region" convention
// bigTables[0] documents.
var allHuffCodeTables = []struct {
	name  string
	codes []codeEntry
}{
	{"table1", table1Codes},
	{"table2", table2Codes},
	{"table3", table3Codes},
	{"table5", table5Codes},
	{"table6", table6Codes},
	{"table7", table7Codes},
	{"table8", table8Codes},
	{"table9", table9Codes},
	{"table10", table10Codes},
	{"table11", table11Codes},
	{"table12", table12Codes},
	{"table13", table13Codes},
	{"table15", table15Codes},
	{"table16", table16Codes},
	{"table24", table24Codes},
	{"count1A", count1A[:]},
}

// TestHuffTablesChecksum freezes every transcribed ISO Table B.7 codeword
// (code, len) against a golden SHA-256, serialized in allHuffCodeTables'
// order as little-endian uint32 code + uint8 len per entry. A change here
// means a table transcription changed; TestEncHuffmanDecRoundTrip
// (internal/dec/encx_huffman_test.go) is the authority on whether a new
// value is correct, not this golden.
func TestHuffTablesChecksum(t *testing.T) {
	const wantHex = "9cafb5eddf802d6245937c10b0f775c3c88dfcb3c07814a6d399a6496c8b3867"

	h := sha256.New()
	var buf5 [5]byte
	for _, tbl := range allHuffCodeTables {
		for _, e := range tbl.codes {
			binary.LittleEndian.PutUint32(buf5[:4], e.code)
			buf5[4] = e.len
			h.Write(buf5[:])
		}
	}

	got := hex.EncodeToString(h.Sum(nil))
	if got != wantHex {
		t.Fatalf("huffman code table checksum = %s, want %s", got, wantHex)
	}
}

// isPrefixFree reports whether no codeword in codes is a bit-prefix of
// another: for every pair with lenA <= lenB, codeA must not equal codeB's
// top lenA bits. O(n^2) pairwise check, cheap at these table sizes (at
// most 256 entries).
func isPrefixFree(codes []codeEntry) bool {
	for i, a := range codes {
		for j, b := range codes {
			if i == j || a.len == 0 || b.len == 0 || a.len > b.len {
				continue
			}
			if a.code == b.code>>uint(b.len-a.len) {
				return false
			}
		}
	}
	return true
}

// TestHuffPrefixFree requires every transcribed table's codewords form a
// prefix-free (instantaneously decodable) set, the defining property of a
// canonical Huffman code.
func TestHuffPrefixFree(t *testing.T) {
	for _, tbl := range allHuffCodeTables {
		if !isPrefixFree(tbl.codes) {
			t.Errorf("%s: codewords are not prefix-free", tbl.name)
		}
	}
}

// TestHuffLensSane requires every transcribed codeword's length is in
// [1, 19] (ISO Table B.7's longest codeword is 19 bits, table13's
// (15,18)/(15,19) entries) and that the code value actually fits in that
// many bits.
func TestHuffLensSane(t *testing.T) {
	for _, tbl := range allHuffCodeTables {
		for i, e := range tbl.codes {
			if e.len < 1 || e.len > 19 {
				t.Errorf("%s[%d]: len=%d out of [1,19]", tbl.name, i, e.len)
			}
			if e.code>>e.len != 0 {
				t.Errorf("%s[%d]: code=0x%x does not fit in %d bits", tbl.name, i, e.code, e.len)
			}
		}
	}
}

// bruteChooseRegions finds the minimum-cost region split independently of
// chooseRegions' prefix-sum search: running per-table pair-cost sums built
// straight from pairCost (not prefixCosts or rangeTable), every
// (region0Count, region1Count) the ISO bound allows, and the cheapest table of
// each range with ties to the lowest table number, as rangeTable breaks them.
func bruteChooseRegions(ix *[576]int32, part spectrumPartition, lay *bandLayout) regionInfo {
	pb := pairBoundaries(lay, part.bigValues)
	var cum [32][]int
	for _, tnum := range validBigTables {
		bt := bigTables[tnum]
		cum[tnum] = make([]int, part.bigValues+1)
		for p := range part.bigValues {
			cum[tnum][p+1] = cum[tnum][p] + pairCost(bt, abs32(ix[2*p]), abs32(ix[2*p+1]))
		}
	}
	bruteRangeCost := func(a, b int) (best int, table uint8) {
		if pb[a] == pb[b] {
			return 0, 0
		}
		best = impossibleCost
		for _, tnum := range validBigTables {
			if cost := cum[tnum][pb[b]] - cum[tnum][pb[a]]; cost < best {
				best, table = cost, tnum
			}
		}
		return best, table
	}

	bestBits := impossibleCost
	var want regionInfo
	for r0 := range 16 {
		for r1 := range 8 {
			if r0+r1+2 > lay.nBands {
				continue
			}
			a, c := regionBounds(r0, r1, lay.nBands)
			c0, t0 := bruteRangeCost(0, a)
			c1, t1 := bruteRangeCost(a, c)
			c2, t2 := bruteRangeCost(c, lay.nBands)
			if total := c0 + c1 + c2; total < bestBits {
				bestBits = total
				want = regionInfo{region0Count: r0, region1Count: r1, tableSelect: [3]uint8{t0, t1, t2}}
			}
		}
	}
	c1Bits, c1Table := count1Cost(ix, part)
	want.bits = bestBits + c1Bits
	want.count1Table = c1Table
	return want
}

// TestChooseRegionsExhaustiveSmall brute-forces the minimum-cost region
// split for a small, hand-picked granule (bruteChooseRegions), and requires
// chooseRegions finds the same minimum and the same tie-broken
// (region0Count, region1Count).
func TestChooseRegionsExhaustiveSmall(t *testing.T) {
	var ix [576]int32
	vals := []int32{1, -2, 0, 3, -1, 2, 4, -3, 0, 1, 5, -2, 0, 0, 2, -1, 3, 0, -4, 1}
	copy(ix[:], vals)
	part := spectrumPartition{bigValues: 10, count1: 0}
	lay := &layoutLong[0]

	got := chooseRegions(&ix, part, lay)
	want := bruteChooseRegions(&ix, part, lay)

	if got.bits != want.bits {
		t.Fatalf("chooseRegions.bits = %d, want independently brute-forced minimum %d", got.bits, want.bits)
	}
	if got.region0Count != want.region0Count || got.region1Count != want.region1Count {
		t.Fatalf("chooseRegions picked region0Count=%d region1Count=%d, want %d,%d (tie-break: smallest region0Count then region1Count)",
			got.region0Count, got.region1Count, want.region0Count, want.region1Count)
	}
}

// TestChooseRegionsExhaustiveDense runs the brute-force comparison on random
// dense granules over all six layouts, including the 39-band short layouts
// whose pb and codedPairs indexes reach the end of their [40] dimension (a
// blockLong-typed granule over them is what TestOuterLoopShortConverges
// drives). Region counts, table selections, count1 table and total bits must
// all match.
func TestChooseRegionsExhaustiveDense(t *testing.T) {
	var seed uint64 = 2718
	scales := []int32{1, 3, 15, 40, 700, maxQuant}
	for _, lay := range prefixCostLayouts {
		for _, scale := range scales {
			for trial := range 12 {
				var ix [576]int32
				fillPrefixCostSpectrum(&seed, &ix, scale)
				part := partitionSpectrum(&ix)
				if trial%3 == 2 {
					// Fewer big values than the layout has pairs, so some
					// bands are empty or partial.
					part = spectrumPartition{bigValues: int(testsignal.LCG(&seed) * 289)}
				}
				got := chooseRegions(&ix, part, lay)
				want := bruteChooseRegions(&ix, part, lay)
				if got != want {
					t.Fatalf("short=%v nBands=%d scale=%d trial=%d bigValues=%d: chooseRegions = %+v, brute force = %+v",
						lay.short, lay.nBands, scale, trial, part.bigValues, got, want)
				}
			}
		}
	}
}

// count1Cost is the oracle for lineScan.count1Bits: the bits of the count1 region
// of ix under the cheaper of table A and table B, quad by quad, and which table
// that is (0 = A, 1 = B).
func count1Cost(ix *[576]int32, part spectrumPartition) (bitsCost int, table uint8) {
	costA, costB := 0, 0
	for q := range part.count1 {
		quad := ix[2*part.bigValues+4*q:][:4]
		signs := 0
		for _, e := range quad {
			if e != 0 {
				signs++
			}
		}
		costA += int(count1A[quadIndex(quad[0], quad[1], quad[2], quad[3])].len) + signs
		costB += 4 + signs
	}
	if costB < costA {
		return costB, 1
	}
	return costA, 0
}

// TestCount1BitsMatchesQuadWalk checks count1Bits against a per-quad walk of
// count1A and the sign bits (count1Cost), and the bits it reports against what
// writeSpectrum emits for the table it picks. A
// region of one repeated presence pattern isolates each of the 16 table
// entries; random quads with random signs mix them. Both tables must win in
// some case.
func TestCount1BitsMatchesQuadWalk(t *testing.T) {
	var seed uint64 = 99
	lay := &layoutLong[0]
	var tableWins [2]int
	check := func(name string, quads []int32) {
		t.Helper()
		var ix [576]int32
		copy(ix[:], quads)
		part := spectrumPartition{count1: len(quads) / 4}
		var p codedPairs
		p.load(&ix)
		gotBits, gotTable := p.scan.count1Bits(part)
		if wantBits, wantTable := count1Cost(&ix, part); gotBits != wantBits || gotTable != wantTable {
			t.Fatalf("%s: count1Bits = (%d, %d), want (%d, %d)", name, gotBits, gotTable, wantBits, wantTable)
		}
		tableWins[gotTable]++

		w := bits.NewWriter(nil)
		ri := regionInfo{count1Table: gotTable}
		if written := writeSpectrum(&w, &ix, part, ri, lay); written != gotBits {
			t.Fatalf("%s: writeSpectrum emitted %d bits for table %d, count1Bits says %d", name, written, gotTable, gotBits)
		}
	}

	sign := func() int32 {
		if testsignal.LCG(&seed) < 0.5 {
			return -1
		}
		return 1
	}
	for idx := range 16 {
		for n := 1; n <= 3; n++ {
			quads := make([]int32, 0, 4*n)
			for range n {
				for bit := 3; bit >= 0; bit-- {
					if idx>>bit&1 != 0 {
						quads = append(quads, sign())
					} else {
						quads = append(quads, 0)
					}
				}
			}
			check(fmt.Sprintf("pattern %04b x%d", idx, n), quads)
		}
	}
	for trial := range 40 {
		quads := make([]int32, 4*(1+int(testsignal.LCG(&seed)*20)))
		density := testsignal.LCG(&seed)
		for i := range quads {
			if testsignal.LCG(&seed) < density {
				quads[i] = sign()
			}
		}
		check(fmt.Sprintf("random trial %d", trial), quads)
	}
	if tableWins[0] == 0 || tableWins[1] == 0 {
		t.Fatalf("table wins A=%d B=%d: both tables must be exercised", tableWins[0], tableWins[1])
	}
}

// TestChooseRegionsCap checks codedPairs.chooseRegions against the brute-force
// winner at caps around its big-values cost m: below m no split fits, so it
// must report no fit; at m (a split that fits exactly), above it and with the
// never-binding cap it must return the brute-force winner, ties included. The
// spectra are the dense ones of TestChooseRegionsExhaustiveDense, over every
// layout, so the pruning sees 22 and 39 bands and sparse and dense tails.
func TestChooseRegionsCap(t *testing.T) {
	var seed uint64 = 2718
	scales := []int32{1, 3, 15, 40, 700, maxQuant}
	for _, lay := range prefixCostLayouts {
		for _, scale := range scales {
			for trial := range 12 {
				var ix [576]int32
				fillPrefixCostSpectrum(&seed, &ix, scale)
				part := partitionSpectrum(&ix)
				if trial%3 == 2 {
					part = spectrumPartition{bigValues: int(testsignal.LCG(&seed) * 289)}
				}
				want := bruteChooseRegions(&ix, part, lay)
				c1Bits, c1Table := count1Cost(&ix, part)
				m := want.bits - c1Bits
				for _, capBits := range []int{m - 1, m, m + 1, impossibleCost - 1} {
					got, ok := loadPairs(&ix, part, lay).chooseRegions(part, lay, c1Bits, c1Table, capBits)
					if wantOK := capBits >= m; ok != wantOK {
						t.Fatalf("nBands=%d scale=%d trial=%d bigValues=%d cap=%d (m=%d): ok=%v, want %v",
							lay.nBands, scale, trial, part.bigValues, capBits, m, ok, wantOK)
					}
					if ok && got != want {
						t.Fatalf("nBands=%d scale=%d trial=%d bigValues=%d cap=%d (m=%d): got %+v, want %+v",
							lay.nBands, scale, trial, part.bigValues, capBits, m, got, want)
					}
				}
			}
		}
	}
}

// TestWriteSpectrumBitsMatchCount runs the real partition -> chooseRegions
// -> writeSpectrum pipeline (ix is built directly from the LCG, not via
// the quantizer) over LCG-random granules across all three MPEG-1
// rates, and requires writeSpectrum's returned bit count
// always equals chooseRegions' predicted ri.bits: the two must never
// diverge, or a real encoder would either overrun its declared part23
// length or under-fill it.
func TestWriteSpectrumBitsMatchCount(t *testing.T) {
	var seed uint64 = 7
	next := func() float64 {
		return testsignal.LCG(&seed)
	}

	for rate := range 3 {
		lay := &layoutLong[rate]
		for trial := range 20 {
			var ix [576]int32
			for i := range ix {
				// Cubic taper concentrates magnitude in the low-frequency
				// half and empties toward the tail, like a real quantized
				// spectrum, so partitionSpectrum sometimes finds a
				// nonempty count1/rzero tail instead of always returning
				// bigValues=288.
				frac := float64(576-i) / 576
				scale := float64(maxQuant) * frac * frac * frac
				v := int32(next() * scale)
				if next() < 0.5 {
					v = -v
				}
				ix[i] = v
			}

			part := partitionSpectrum(&ix)
			ri := chooseRegions(&ix, part, lay)

			var buf []byte
			w := bits.NewWriter(buf)
			got := writeSpectrum(&w, &ix, part, ri, lay)
			if got != ri.bits {
				t.Fatalf("rate %d trial %d: writeSpectrum returned %d bits, chooseRegions costed %d", rate, trial, got, ri.bits)
			}
		}
	}
}

// TestHuffmanGolden freezes the coded bytes of a fixed, LCG-generated
// granule against a golden SHA-256: a cross-arch determinism gate for the
// partition -> chooseRegions -> writeSpectrum chain (ix is built directly
// from the LCG, not via the quantizer), the same role
// TestFBGolden/TestMdctGolden play for the DSP front end.
func TestHuffmanGolden(t *testing.T) {
	var seed uint64 = 42
	next := func() float64 {
		return testsignal.LCG(&seed)
	}

	var ix [576]int32
	for i := range 500 {
		v := int32(next() * 200)
		if next() < 0.5 {
			v = -v
		}
		ix[i] = v
	}
	for i := 500; i < 576; i += 4 {
		if next() < 0.3 {
			v := int32(1)
			if next() < 0.5 {
				v = -1
			}
			ix[i] = v
		}
	}

	part := partitionSpectrum(&ix)
	lay := &layoutLong[1]
	ri := chooseRegions(&ix, part, lay)

	var buf []byte
	w := bits.NewWriter(buf)
	n := writeSpectrum(&w, &ix, part, ri, lay)
	if n != ri.bits {
		t.Fatalf("writeSpectrum returned %d bits, want ri.bits=%d", n, ri.bits)
	}
	coded := w.Flush()

	const wantHex = "1f35acafba563db8dd7e554f1646fc34802e56dd2aecacd5fdfccd6fe547b72e"
	got := hex.EncodeToString(sha256Sum(coded))
	if got != wantHex {
		t.Fatalf("TestHuffmanGolden checksum = %s, want %s (coded %d bytes, %d bits)", got, wantHex, len(coded), ri.bits)
	}
}

// sha256Sum is a small local wrapper so TestHuffmanGolden reads as one
// expression; crypto/sha256's package-level Sum256 already does exactly
// this, this just spells out the []byte->[]byte call.
func sha256Sum(b []byte) []byte {
	sum := sha256.Sum256(b)
	return sum[:]
}

// TestEscFamilyTablePartition asserts the hand-written big-value table
// partitions in huffman.go stay in lockstep with the canonical bigTables /
// validBigTables definitions in hufftables.go. nonEscBigTables, escFam16Tables/
// escFam16Linbits, and escFam24Tables/escFam24Linbits are hand-maintained
// copies with no compiler-enforced link to their sources, so a future reorder
// or edit could silently desync them; TestRegionCosts covers that only
// indirectly. This pins the link directly.
func TestEscFamilyTablePartition(t *testing.T) {
	// The three partitions must sum to the ISO split: 14 non-escape + 8 + 8.
	if got := len(nonEscBigTables) + len(escFam16Tables) + len(escFam24Tables); got != len(validBigTables) {
		// Errorf, not Fatalf: the checks below iterate fixed-size arrays and
		// cannot panic, so on a size desync they still surface which member
		// dropped or duplicated instead of masking it behind the count.
		t.Errorf("partition sizes sum to %d, want %d (len(validBigTables))", got, len(validBigTables))
	}

	// They must form a set-partition of validBigTables: every member appears
	// exactly once, with no drops and no duplicates.
	valid := make(map[uint8]bool, len(validBigTables))
	for _, tbl := range validBigTables {
		valid[tbl] = true
	}
	seen := make(map[uint8]bool, len(validBigTables))
	add := func(tbl uint8) {
		switch {
		case !valid[tbl]:
			t.Errorf("partition contains table %d not in validBigTables", tbl)
		case seen[tbl]:
			t.Errorf("partition contains duplicate table %d", tbl)
		}
		seen[tbl] = true
	}
	for _, tbl := range nonEscBigTables {
		add(tbl)
	}
	for _, tbl := range escFam16Tables {
		add(tbl)
	}
	for _, tbl := range escFam24Tables {
		add(tbl)
	}
	for _, tbl := range validBigTables {
		if !seen[tbl] {
			t.Errorf("validBigTables member %d missing from the partition", tbl)
		}
	}

	// Non-escape members must be genuine non-escape codebooks: zero linbits and
	// a populated codes slice (which also rejects the invalid slots 4 and 14,
	// whose codes are nil).
	// pairRows holds one cost per pair for these tables, so a member that grew
	// linbits would be mispriced silently.
	for _, tbl := range nonEscBigTables {
		bt := bigTables[tbl]
		if bt.linbits != 0 {
			t.Errorf("nonEscBigTables table %d: linbits=%d, want 0 (pairRows has no room for an escape)", tbl, bt.linbits)
		}
		if len(bt.codes) == 0 {
			t.Errorf("nonEscBigTables table %d: empty codes slice", tbl)
		}
		if bt.dim < 1 {
			t.Errorf("nonEscBigTables table %d: dim=%d, want >= 1", tbl, bt.dim)
		}
	}

	// Escape families: each escFam*Linbits entry must equal the linbits of the
	// matching bigTables entry, every member must share one backing codes array
	// (table16Codes / table24Codes), and every escape table is dim escTableDim.
	checkFamily := func(name string, tables *[8]uint8, linbits *[8]int, shared []codeEntry) {
		for j, tbl := range tables {
			bt := bigTables[tbl]
			if bt.linbits != linbits[j] {
				t.Errorf("%s[%d] (table %d): linbits=%d, want %d", name, j, tbl, bt.linbits, linbits[j])
			}
			if bt.dim != escTableDim {
				t.Errorf("%s[%d] (table %d): dim=%d, want %d", name, j, tbl, bt.dim, escTableDim)
			}
			if len(bt.codes) != len(shared) || &bt.codes[0] != &shared[0] {
				t.Errorf("%s[%d] (table %d): codes is not the shared backing array", name, j, tbl)
			}
		}
	}
	checkFamily("escFam16", &escFam16Tables, &escFam16Linbits, table16Codes)
	checkFamily("escFam24", &escFam24Tables, &escFam24Linbits, table24Codes)
}

// pairCostSweep returns the magnitudes TestPairCostMatchesWritePair
// compares over. A hand-written list cannot do this job, because the
// interesting magnitudes are per-table and a fixed list misses most of them
// silently: bigTables carries dims 1, 2, 3, 4, 6, 8 and 16, so the
// direct/escape boundary dim-1 sits at seven different magnitudes, and the
// linbits in use put the representability ceiling maxVal anywhere from 16 to
// maxQuant. The sweep is therefore DERIVED from the table data, straddling
// every table's dim boundary and every escape table's maxVal, so a table
// added later cannot slip through with its boundaries untested.
func pairCostSweep() []int32 {
	seen := make(map[int32]bool)
	var out []int32
	add := func(v int32) {
		if v >= 0 && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	add(0)
	add(1)
	add(maxQuant)
	add(maxQuant + 1)
	for i := range bigTables {
		d := int32(bigTables[i].dim)
		add(d - 2)
		add(d - 1) // the escape marker / last direct index
		add(d)
		if l := bigTables[i].linbits; l > 0 {
			maxVal := d - 1 + (int32(1)<<uint(l) - 1)
			add(maxVal - 1)
			add(maxVal)
			add(maxVal + 1)
		}
	}
	slices.Sort(out)
	return out
}

// TestPairCostMatchesWritePair requires pairCost to be the bits writePair emits
// for every pair a table can code, and impossibleCost for every other one,
// whether a magnitude is beyond the table or the slot has no codes (4 and 14).
func TestPairCostMatchesWritePair(t *testing.T) {
	mags := pairCostSweep()
	for ti, bt := range bigTables {
		top := int32(bt.dim-1) + int32(1)<<uint(bt.linbits) - 1
		for _, ax := range mags {
			for _, ay := range mags {
				want := impossibleCost
				if bt.codes != nil && max(ax, ay) <= top {
					w := bits.NewWriter(nil)
					writePair(&w, bt, ax, -ay)
					want = w.BitsWritten()
				}
				if got := pairCost(bt, ax, ay); got != want {
					t.Fatalf("table %d, pair (%d,%d): pairCost = %d, want %d", ti, ax, ay, got, want)
				}
			}
		}
	}
}

// writePairRef serializes one big-values pair the way the encoder did before it
// packed the fields: codeword, then x's linbits and sign, then y's, each as its
// own WriteBits call, so no field is ever wider than 32 bits.
func writePairRef(w *bits.Writer, bt huffTable, x, y int32) {
	ax, ay := abs32(x), abs32(y)
	maxDirect := int32(bt.dim - 1)
	ix, iy := ax, ay
	if bt.linbits > 0 {
		ix, iy = min(ax, maxDirect), min(ay, maxDirect)
	}
	e := bt.codes[int(ix)*bt.dim+int(iy)]
	w.WriteBits(e.code, int(e.len))
	for _, v := range [2]int32{x, y} {
		if mag := abs32(v); bt.linbits > 0 && mag >= maxDirect {
			w.WriteBits(uint32(mag-maxDirect), bt.linbits)
		}
		if v != 0 {
			sign := uint32(0)
			if v < 0 {
				sign = 1
			}
			w.WriteBits(sign, 1)
		}
	}
}

// TestWritePairWideFields covers pairs whose packed field (codeword, two
// linbits fields, two signs) exceeds 32 bits, which writePair must split into
// two WriteBits calls. The pairs are found from bigTables, and the output is
// compared bit for bit with writePairRef at every starting bit offset.
func TestWritePairWideFields(t *testing.T) {
	type wide struct {
		table int
		ix    int32 // codeword index, 15 means the magnitude escapes
		iy    int32
	}
	var cases []wide
	for tn, bt := range &bigTables {
		if bt.linbits == 0 {
			continue
		}
		for i := range int32(bt.dim) {
			for j := range int32(bt.dim) {
				width := int(bt.codes[int(i)*bt.dim+int(j)].len)
				for _, v := range [2]int32{i, j} {
					if v > 0 {
						width++ // sign
					}
					if v == int32(bt.dim-1) {
						width += bt.linbits
					}
				}
				if width > 32 {
					cases = append(cases, wide{tn, i, j})
				}
			}
		}
	}
	if len(cases) == 0 {
		t.Fatal("no table and pair has a field wider than 32 bits; the split path is untested")
	}

	for _, c := range cases {
		checkWritePairWide(t, c.table, bigTables[c.table], c.ix, c.iy)
	}

	// The real tables reach only 36 bits, and their one wide codeword starts
	// with zero bits, so a wrong shift of the upper half would go unseen. A
	// synthetic dim-2 escape table with 19-bit codewords of mixed bits spans
	// the 47-bit worst case.
	synth := huffTable{dim: 2, linbits: 13, codes: []codeEntry{{0x6A5A5, 19}, {0x5C3C3, 19}, {0x71E1E, 19}, {0x5B2D6, 19}}}
	checkWritePairWide(t, -1, synth, 1, 1)
}

// checkWritePairWide writes the pairs of table bt whose codeword indexes are
// (ix, iy), over escape values, signs and starting bit offsets, and compares
// writePair with writePairRef. An index of dim-1 is an escaped magnitude.
func checkWritePairWide(t *testing.T, table int, bt huffTable, ix, iy int32) {
	t.Helper()
	maxDirect := int32(bt.dim - 1)
	maxVal := maxDirect + int32(1)<<uint(bt.linbits) - 1
	mags := func(idx int32) []int32 {
		if idx < maxDirect {
			return []int32{idx}
		}
		return []int32{maxDirect, maxDirect + 1, maxDirect + int32(1)<<uint(bt.linbits)/2, maxVal}
	}
	for _, mx := range mags(ix) {
		for _, my := range mags(iy) {
			for _, sx := range [2]int32{1, -1} {
				for _, sy := range [2]int32{1, -1} {
					x, y := sx*mx, sy*my
					for off := range 8 {
						got, want := bits.NewWriter(nil), bits.NewWriter(nil)
						got.WriteBits(0x55, off)
						want.WriteBits(0x55, off)
						writePair(&got, bt, x, y)
						writePairRef(&want, bt, x, y)
						if got.BitsWritten() != want.BitsWritten() {
							t.Fatalf("table %d pair (%d,%d) offset %d: %d bits, want %d", table, x, y, off, got.BitsWritten(), want.BitsWritten())
						}
						if !slices.Equal(got.Flush(), want.Flush()) {
							t.Fatalf("table %d pair (%d,%d) offset %d: bytes differ from the per-field serializer", table, x, y, off)
						}
					}
				}
			}
		}
	}
}

// TestWriteSpectrumCount1MatchesPerFieldWrites compares the count1 quads
// writeSpectrum packs into one field (codeword plus sign bits) with separate
// WriteBits calls for the codeword and each sign, for both count1 tables and
// every starting bit offset.
func TestWriteSpectrumCount1MatchesPerFieldWrites(t *testing.T) {
	var seed uint64 = 31
	lay := &layoutLong[0]
	for table := range uint8(2) {
		var ix [576]int32
		const quads = 40
		for i := range 4 * quads {
			switch r := testsignal.LCG(&seed); {
			case r < 0.35:
			case r < 0.675:
				ix[i] = 1
			default:
				ix[i] = -1
			}
		}
		part := spectrumPartition{bigValues: 0, count1: quads}
		ri := regionInfo{count1Table: table}
		for off := range 8 {
			got := bits.NewWriter(nil)
			got.WriteBits(0x2a, off)
			writeSpectrum(&got, &ix, part, ri, lay)

			want := bits.NewWriter(nil)
			want.WriteBits(0x2a, off)
			for q := range quads {
				v, w, x, y := ix[4*q], ix[4*q+1], ix[4*q+2], ix[4*q+3]
				idx := quadIndex(v, w, x, y)
				if table == 0 {
					want.WriteBits(count1A[idx].code, int(count1A[idx].len))
				} else {
					want.WriteBits(uint32(^idx&0xF), 4)
				}
				for _, e := range [4]int32{v, w, x, y} {
					if e != 0 {
						sign := uint32(0)
						if e < 0 {
							sign = 1
						}
						want.WriteBits(sign, 1)
					}
				}
			}
			if got.BitsWritten() != want.BitsWritten() || !slices.Equal(got.Flush(), want.Flush()) {
				t.Fatalf("count1 table %d offset %d: packed output differs from per-field writes", table, off)
			}
		}
	}
}
