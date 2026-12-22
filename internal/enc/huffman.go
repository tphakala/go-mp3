package enc

import (
	"github.com/tphakala/go-mp3/internal/bits"
)

// impossibleCost marks a (table, magnitude) combination the table cannot
// represent at all: a non-escape table asked for a value beyond its
// dim-1, or an escape table asked for a magnitude beyond 15+2^linbits-1.
// Large enough to always lose chooseRegions' minimization against any real
// codeword cost, yet small enough that summing it across a full 288-pair
// granule (worst case about 3*10^8) stays far inside int's range on both
// amd64 and arm64.
const impossibleCost = 1 << 20

// validBigTables lists every real (non-alias, non-invalid) big-values
// codebook number: table 0 (the all-zero table) plus every populated
// bigTables entry except the invalid slots 4 and 14. Tables 16-23 and
// 24-31 are listed individually even though each family shares one
// codes slice, because their linbits (hence their escape cost) differ.
var validBigTables = [30]uint8{
	0, 1, 2, 3, 5, 6, 7, 8, 9, 10, 11, 12, 13, 15,
	16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31,
}

// nonEscBigTables is validBigTables minus the two escape families (16-31):
// the tables with a column of their own in pairRows, which has no room for an
// escape's linbits, so every member must have linbits == 0. Tables 4 and 14
// stay excluded (invalid slots); pairRows gives their columns to the escape
// families. TestEscFamilyTablePartition pins these properties against bigTables.
var nonEscBigTables = [14]uint8{0, 1, 2, 3, 5, 6, 7, 8, 9, 10, 11, 12, 13, 15}

// escFam16Tables / escFam16Linbits describe ISO escape tables 16-23, which
// all share table16Codes (dim 16, maxDirect 15) and differ only in linbits.
// escFam24* describe tables 24-31, sharing table24Codes. A family therefore
// needs one codeword and sign cost per pair, and its cheapest table for a range
// is the one with the fewest linbits that carry the range's largest magnitude.
// linbits values copied verbatim from bigTables in hufftables.go.
var (
	escFam16Tables  = [8]uint8{16, 17, 18, 19, 20, 21, 22, 23}
	escFam16Linbits = [8]int{1, 2, 3, 4, 6, 8, 10, 13}
	escFam24Tables  = [8]uint8{24, 25, 26, 27, 28, 29, 30, 31}
	escFam24Linbits = [8]int{4, 5, 6, 7, 8, 9, 11, 13}
)

// Escape codebooks 16-31 share a common 16x16 geometry: the codeword table is
// indexed by the clamped magnitudes with stride escTableDim, and any magnitude
// at or above escMaxDirect is coded via the linbits escape rather than a direct
// codeword.
const (
	escTableDim  = 16              // dim of every escape codebook (16x16)
	escMaxDirect = escTableDim - 1 // 15: magnitudes 0..14 direct, >=15 escaped
)

// regionInfo is a coded big-values region layout: boundaries expressed as
// side-info counts, chosen tables, and the exact part3 bit cost.
type regionInfo struct {
	region0Count int      // side-info field, 0..15
	region1Count int      // side-info field, 0..7
	tableSelect  [3]uint8 // codebook per region (0 = region empty/all-zero)
	count1Table  uint8    // 0 = table A, 1 = table B
	bits         int      // exact part3 bits (big values + count1, incl. signs and linbits)
}

// pairCost returns the number of bits table t spends encoding the
// magnitude pair (ax, ay): the table's own codeword length at the
// (possibly escape-clamped) index, plus t.linbits extra bits for each of
// ax, ay that triggered the escape (index saturated at dim-1), plus one
// sign bit per nonzero value. Returns impossibleCost if t cannot
// represent this pair (ax or ay exceeds what t.linbits can escape to, or
// exceeds dim-1 on a non-escape table).
//
// Escape tables can never represent a magnitude of exactly dim-1 (15)
// directly: index 15 is reserved as the escape marker (ISO 2.4.2.7), so
// even a magnitude of 15 costs an extra t.linbits bits (with an escape
// value of 0), mirroring the `if lsb == 15` branch of l3Huffman
// (internal/dec/huffman.go) rather than checking ax > 15.
//
// It runs at package init only, where it fills pairRows and pairMin; the tests
// use it as the oracle for the bit counting.
func pairCost(t huffTable, ax, ay int32) int {
	maxDirect := int32(t.dim - 1)
	maxVal := maxDirect
	if t.linbits > 0 {
		maxVal += int32(1)<<uint(t.linbits) - 1
	}
	if t.codes == nil || ax > maxVal || ay > maxVal {
		return impossibleCost
	}
	cost := int(t.codes[int(min(ax, maxDirect))*t.dim+int(min(ay, maxDirect))].len)
	for _, m := range [2]int32{ax, ay} {
		if t.linbits > 0 && m >= maxDirect {
			cost += t.linbits
		}
		if m != 0 {
			cost++
		}
	}
	return cost
}

// pairBoundaries returns, for coding-band layout lay and a big-values
// region of bigValues pairs, the cumulative pair count through each of
// lay's coding bands (for bigValues in 0..288: pb[0] = 0, pb[lay.nBands] =
// min(lay's total pairs, bigValues)), clamped so a region that runs out of
// big-values pairs mid-band never claims pairs beyond what actually exists.
// This mirrors l3Huffman's walk exactly: bigValCnt there stops the decode the
// moment it hits 0, regardless of how many nominal sfb's a region's side-info
// count implies (the big-values loops of l3Huffman in internal/dec/huffman.go).
// chooseRegions and writeSpectrum both call this so their region-boundary
// arithmetic can never diverge. The prefixCosts kernels rely on its output
// being non-decreasing within 288 for bigValues in 0..288
// (TestPairBoundariesProducerContract).
func pairBoundaries(lay *bandLayout, bigValues int) [40]int {
	var pb [40]int
	cum := 0
	for k := range lay.nBands {
		cum += lay.width[k] / 2
		if cum > bigValues {
			cum = bigValues
		}
		pb[k+1] = cum
	}
	return pb
}

// quadIndex packs a count1 quad's presence pattern (1 for nonzero) into
// the v<<3|w<<2|x<<1|y index count1A is keyed by, ISO Table B.7's count1
// codebook layout.
func quadIndex(v, w, x, y int32) int {
	idx := 0
	if v != 0 {
		idx |= 8
	}
	if w != 0 {
		idx |= 4
	}
	if x != 0 {
		idx |= 2
	}
	if y != 0 {
		idx |= 1
	}
	return idx
}

// regionBounds converts region0Count/region1Count (ISO side-info
// scalefactor-band counts) into pair-boundary band indices a and c: a is the
// end of region 0 (clamped to nBands), c is the end of region 1 (clamped to
// nBands, computed from the already-clamped a).
func regionBounds(region0Count, region1Count, nBands int) (a, c int) {
	a = min(region0Count+1, nBands)
	c = min(a+region1Count+1, nBands)
	return
}

// chooseRegions picks region boundaries (on scalefactor-band edges, per
// ISO 2.4.2.7) and per-region codebooks minimizing total bits, by exact
// search over region0Count x region1Count with per-sfb per-table prefix
// cost sums. Ties break toward smaller region0Count then region1Count
// (guaranteed by iterating both ascending and only replacing the running
// best on a strictly smaller total).
//
// The region0Count+region1Count+2<=lay.nBands bound (ISO 2.4.2.7's
// region0_count and region1_count each contribute count+1 scalefactor
// bands) keeps every explored split within lay's real coding bands; a
// wider search would only reach nominal boundaries that already saturate to
// lay.nBands via pairBoundaries' clamp, so nothing optimal is excluded.
//
// The search itself is codedPairs.chooseRegions, uncapped here.
func chooseRegions(ix *[576]int32, part spectrumPartition, lay *bandLayout) regionInfo {
	var p codedPairs
	p.load(ix)
	p.loadClasses(ix, part, lay)
	c1Bits, c1Table := p.scan.count1Bits(part)
	ri, _ := p.chooseRegions(part, lay, c1Bits, c1Table, impossibleCost-1)
	return ri
}

// chooseRegionsWS is chooseRegions for a window-switching granule, whose split
// is fixed (codedPairs.fixedRegions).
func chooseRegionsWS(ix *[576]int32, part spectrumPartition, lay *bandLayout, blockType int) regionInfo {
	var p codedPairs
	p.load(ix)
	p.loadClasses(ix, part, lay)
	c1Bits, c1Table := p.scan.count1Bits(part)
	return p.fixedRegions(part, lay, blockType, c1Bits, c1Table)
}

// codedPairs is a quantized granule as the bit counting reads it. load fills scan
// and idx, loadClasses or loopSpectrum.bandClasses fills class, and chooseRegions
// and fixedRegions fill cost and floor from those for the partition they are
// given.
type codedPairs struct {
	scan lineScan
	idx  [288]uint16 // each pair as pairRows indexes it (scanLinesGo)

	// These are indexed up to nBands, which reaches 39 for a blockLong-typed
	// granule over a short layout, so they are sized [40] like pairBoundaries'
	// array (AGENTS.md rule 9).
	class [40]uint8      // magClassOf the largest big-values magnitude of each band
	cost  [40][16]uint16 // prefixCostsGo's column sums; row 0 stays zero
	floor [40]int32      // prefixCostsGo's sum of band minima; row 0 stays zero
}

// load scans the lines ix.
func (p *codedPairs) load(ix *[576]int32) { scanLines(ix, &p.idx, &p.scan) }

// bigValuesFloor is a lower bound on the bits of the first bigValues pairs: each
// one's cheapest table, with an escape charged as magnitude 15.
func (p *codedPairs) bigValuesFloor(bigValues int) int {
	sum := 0
	for _, i := range p.idx[:bigValues] {
		sum += int(pairMin[i&255])
	}
	return sum
}

// loadClasses fills class from the lines ix, for callers without a loopSpectrum
// that prepared them (loopSpectrum.bandClasses does it in less time).
func (p *codedPairs) loadClasses(ix *[576]int32, part spectrumPartition, lay *bandLayout) {
	pb := pairBoundaries(lay, part.bigValues)
	for b := range lay.nBands {
		m := int32(0)
		for _, v := range ix[2*pb[b] : 2*pb[b+1]] {
			m = max(m, v, -v)
		}
		p.class[b] = magClassOf(m)
	}
}

// rangeMin is the cheapest table's bits for the pairs of bands [a, b), whose
// largest magnitude has the given class: rangeTable without the table.
func (p *codedPairs) rangeMin(a, b int, class uint8) int {
	return rangeMin(&p.cost[b], &p.cost[a], &rangeAdjusts[class])
}

// rangeTable is the cheapest table for the pairs of bands [a, b) and its bits,
// the lowest-numbered one on a tie. An empty range costs 0 bits with table 0,
// the "region empty/all-zero" convention regionInfo documents.
func (p *codedPairs) rangeTable(pb *[40]int, a, b int) (cost int, table uint8) {
	if pb[a] == pb[b] {
		return 0, 0
	}
	class := uint8(0)
	for _, c := range p.class[a:b] {
		class = max(class, c)
	}
	adj := &rangeAdjusts[class]
	hi, lo := &p.cost[b], &p.cost[a]
	escapes := hi[0] - lo[0]
	at := func(col uint8) int {
		return int((hi[col] - lo[col] + escapes*adj.mul[col]) | adj.mask[col])
	}
	best := 0xffff // what mask leaves of a table that cannot code the range
	for _, t := range nonEscBigTables {
		if c := at(t); c < best {
			best, table = c, t
		}
	}
	if c := at(colFam16); c < best {
		best, table = c, familyTable(&escFam16Tables, &escFam16Linbits, adj.mul[colFam16])
	}
	if c := at(colFam24); c < best {
		best, table = c, familyTable(&escFam24Tables, &escFam24Linbits, adj.mul[colFam24])
	}
	return best, table
}

// familyTable returns the table of an escape family that has the given linbits.
func familyTable(tables *[8]uint8, linbits *[8]int, want uint16) uint8 {
	for i, l := range linbits {
		if l == int(want) {
			return tables[i]
		}
	}
	panic("enc: no table with these linbits")
}

// chooseRegions is the search of the function chooseRegions given the count1
// cost (c1Bits, c1Table as count1Bits returns them) and a cap on the big-values
// bits: it returns the best split and true when that split's big-values cost is
// at most capBits, and false otherwise (the returned regionInfo is then not a
// coding). capBits impossibleCost-1 never binds: every split of magnitudes up
// to maxQuant costs less than impossibleCost.
//
// The search prunes without changing the winner. floor[k] sums, over the coding
// bands below k, each band's cheapest single table, so the cheapest table of any
// range [a, b) costs at least floor[b]-floor[a] (a minimum of sums is at least
// the sum of minima). The running best is replaced only by a strictly smaller
// total, so a split whose floor already reaches it cannot win and is never
// costed; the first split that does win is the same one the plain search finds,
// ties included. Starting the running best at capBits+1 prunes every split over
// the cap from the start.
func (p *codedPairs) chooseRegions(part spectrumPartition, lay *bandLayout, c1Bits int, c1Table uint8, capBits int) (regionInfo, bool) {
	pb := pairBoundaries(lay, part.bigValues)
	prefixCosts(&p.idx, &pb, &p.class, lay.nBands, &p.cost, &p.floor)
	n := lay.nBands
	floor := &p.floor
	limit := min(capBits+1, impossibleCost)
	bestBits := limit
	if int(floor[n]) >= bestBits {
		return regionInfo{}, false
	}

	// Every combo the bound admits has r0+r1+2 <= n, so regionBounds never
	// clamps it: a = r0+1 and c = r0+r1+2. Each middle range [a, c) is therefore
	// distinct and costed once, uncached; the head range [0, a) is shared by
	// every r1 of one r0 and hoisted out of the r1 loop; the tail range [c, n)
	// is shared by every combo with the same r0+r1 and is memoized by c in tail.
	// Both loops stop at the first combo the bound rejects.
	//
	// tail is indexed by c, which r0 <= 15 and r1 <= 7 keep within 24. It is
	// sized [40] to match pairBoundaries' array; AGENTS.md rule 9 records which
	// of the [40] dimensions are load-bearing.
	//
	// The class of a range is the largest of its bands' classes: the head's and
	// the middle's grow with the loops, and tailClass[c] is that of [c, n). The
	// search keeps the cost alone, which one vector minimum gives; rangeTable
	// finds the tables of the three winning ranges.
	var tailClass [41]uint8
	for b := n - 1; b >= 0; b-- {
		tailClass[b] = max(tailClass[b+1], p.class[b])
	}
	var tail [40]int
	var tailSet [40]bool
	var bestR0, bestR1, bestA, bestC int
	var headClass uint8
	for r0 := range 16 {
		a := r0 + 1
		if a+1 > n {
			break
		}
		headClass = max(headClass, p.class[r0])
		head := p.rangeMin(0, a, headClass)
		if head+int(floor[n]-floor[a]) >= bestBits {
			continue
		}
		var midClass uint8
		for r1 := range 8 {
			c := a + r1 + 1
			if c > n {
				break
			}
			midClass = max(midClass, p.class[c-1])
			low := head + int(floor[c]-floor[a])
			if !tailSet[c] {
				if low+int(floor[n]-floor[c]) >= bestBits {
					continue
				}
				tail[c], tailSet[c] = p.rangeMin(c, n, tailClass[c]), true
			}
			if low+tail[c] >= bestBits {
				continue
			}
			total := head + p.rangeMin(a, c, midClass) + tail[c]
			if total < bestBits {
				bestBits = total
				bestR0, bestR1, bestA, bestC = r0, r1, a, c
			}
		}
	}
	if bestBits == limit && capBits < impossibleCost-1 {
		return regionInfo{}, false
	}

	cost0, t0 := p.rangeTable(&pb, 0, bestA)
	cost1, t1 := p.rangeTable(&pb, bestA, bestC)
	cost2, t2 := p.rangeTable(&pb, bestC, n)
	return regionInfo{
		region0Count: bestR0,
		region1Count: bestR1,
		tableSelect:  [3]uint8{t0, t1, t2},
		bits:         cost0 + cost1 + cost2 + c1Bits,
		count1Table:  c1Table,
	}, true
}

// fixedRegions picks per-table costs for a window-switching granule's
// two FIXED big-values regions (ISO 2.4.2.7, design decision 5): unlike
// chooseRegions' exhaustive search, the region boundary is not a free
// parameter here, because the decoder never reads region0_count/
// region1_count for a window-switching granule at all
// (internal/dec/sideinfo.go:119-124 hard-codes regionCount[0] to 7 for a
// start/stop granule and 8 for a pure-short one, with regionCount[1]=255
// swallowing everything else). Region 0 therefore covers coding bands
// [0, a): a=8 for start/stop (the first 8 long sfb's, the long geometry
// blockType!=blockShort still carries per bandLayout's doc comment) or
// a=9 for short (the first 9 coding bands, i.e. the first 3 short sfb's
// across all 3 windows). Region 1 covers the rest of big_values; there is
// no region 2 (table_select[2] is never transmitted for a window-
// switching granule, so it is filled in equal to table_select[1] here,
// though writeSpectrum never actually reaches it once region1 is widened
// to lay.nBands).
//
// The returned regionInfo's region0Count/region1Count are chosen so
// regionBounds reproduces this exact split (region0Count=a-1, region1Count
// wide enough to saturate the end at lay.nBands): they are cache-only,
// consumed by writeSpectrum, and writeSideInfo's window-switching branch
// never emits them to the bitstream.
func (p *codedPairs) fixedRegions(part spectrumPartition, lay *bandLayout, blockType, c1Bits int, c1Table uint8) regionInfo {
	a := 8
	if blockType == blockShort {
		a = 9
	}
	a = min(a, lay.nBands)

	pb := pairBoundaries(lay, part.bigValues)
	prefixCosts(&p.idx, &pb, &p.class, lay.nBands, &p.cost, &p.floor)

	cost0, t0 := p.rangeTable(&pb, 0, a)
	cost1, t1 := p.rangeTable(&pb, a, lay.nBands)

	return regionInfo{
		region0Count: a - 1,
		region1Count: lay.nBands, // saturates regionBounds' c to lay.nBands: no region 2
		tableSelect:  [3]uint8{t0, t1, t1},
		bits:         cost0 + cost1 + c1Bits,
		count1Table:  c1Table,
	}
}

// writeSpectrum emits the Huffman-coded spectrum (big values then count1)
// exactly as counted by chooseRegions; returns bits written, which must
// equal ri.bits.
//
// lay must be the same layout chooseRegions was called with.
// region0Count/region1Count are ISO side-info scalefactor-band counts,
// not pair positions (regionInfo's doc comment), so recovering which
// pairs belong to which region needs the same band-width table
// chooseRegions used; this mirrors how l3Huffman derives the walk from
// gr.sfbTab at decode time rather than from a precomputed boundary
// (internal/dec/huffman.go). Deviates from the task-5 brief's
// sketched 4-parameter signature for exactly this reason.
func writeSpectrum(w *bits.Writer, ix *[576]int32, part spectrumPartition, ri regionInfo, lay *bandLayout) int {
	before := w.BitsWritten()
	pb := pairBoundaries(lay, part.bigValues)
	a, c := regionBounds(ri.region0Count, ri.region1Count, lay.nBands)
	region0End, region1End := pb[a], pb[c]

	for p := range part.bigValues {
		var table uint8
		switch {
		case p < region0End:
			table = ri.tableSelect[0]
		case p < region1End:
			table = ri.tableSelect[1]
		default:
			table = ri.tableSelect[2]
		}
		writePair(w, bigTables[table], ix[2*p], ix[2*p+1])
	}

	start := part.bigValues * 2
	for i := range part.count1 {
		base := start + 4*i
		v, wv, x, y := ix[base], ix[base+1], ix[base+2], ix[base+3]
		idx := quadIndex(v, wv, x, y)
		var f uint64
		var nf uint
		if ri.count1Table == 0 {
			e := count1A[idx]
			f, nf = uint64(e.code)&(uint64(1)<<e.len-1), uint(e.len)
		} else {
			// Table B: every codeword is 4 bits, the complement of the
			// presence index (see the count1 doc in hufftables.go).
			f, nf = uint64(^idx&0xF), 4
		}
		f, nf = appendSign(f, nf, v)
		f, nf = appendSign(f, nf, wv)
		f, nf = appendSign(f, nf, x)
		f, nf = appendSign(f, nf, y)
		w.WriteBits(uint32(f), int(nf))
	}

	return w.BitsWritten() - before
}

// writePair emits one big-values pair's codeword followed by its two
// values' escape/sign fields, in l3Huffman's exact read order: codeword,
// then x's [linbits][sign], then y's [linbits][sign]
// (the `for range 2` nibble loops of l3Huffman in internal/dec/huffman.go).
func writePair(w *bits.Writer, bt huffTable, x, y int32) {
	ax, ay := abs32(x), abs32(y)
	// ix/iy stay unclamped when bt.linbits == 0 (no escape): that is safe
	// only because the caller never hands this function an out-of-range
	// index for such a table. The quantizer clamps every magnitude to
	// maxQuant=8206, which is exactly the largest value any table can
	// represent (15 + 2^13-1, the linbits-13 escape family's capacity),
	// so chooseRegions' cost search (pairCost) always finds at least one
	// feasible table for every pair and never selects a non-escape table
	// whose dim-1 the pair's magnitude exceeds; writePair is only ever
	// invoked with the table chooseRegions actually picked.
	ix, iy := ax, ay
	if bt.linbits > 0 {
		maxDirect := int32(bt.dim - 1)
		if ix > maxDirect {
			ix = maxDirect
		}
		if iy > maxDirect {
			iy = maxDirect
		}
	}
	e := bt.codes[int(ix)*bt.dim+int(iy)]
	f, nf := uint64(e.code)&(uint64(1)<<e.len-1), uint(e.len)
	f, nf = appendValue(f, nf, bt, x)
	f, nf = appendValue(f, nf, bt, y)
	// bits.Writer.WriteBits accepts at most 32 bits per call. The widest field
	// in bigTables is 36 bits (table 23's (15,15) codeword with both values
	// escaped and signed), so the top nf-32 bits go first when it overflows.
	if nf > 32 {
		w.WriteBits(uint32(f>>32), int(nf-32))
		nf = 32
	}
	w.WriteBits(uint32(f), int(nf))
}

// appendValue appends one big-values nibble's escape field (if the index
// saturated at dim-1) and sign bit (if nonzero) to the nf-bit field f,
// mirroring l3Huffman's per-nibble decode (see writePair's doc comment).
func appendValue(f uint64, nf uint, bt huffTable, v int32) (field uint64, nbits uint) {
	mag := abs32(v)
	if bt.linbits > 0 {
		maxDirect := int32(bt.dim - 1)
		if mag >= maxDirect {
			f = f<<uint(bt.linbits) | uint64(uint32(mag-maxDirect))&(uint64(1)<<uint(bt.linbits)-1)
			nf += uint(bt.linbits)
		}
	}
	return appendSign(f, nf, v)
}

// appendSign appends a single sign bit (1 = negative, 0 = positive/zero) to
// the nf-bit field f iff v is nonzero, matching l3Huffman's one-bit sign
// flush for a nonzero value, used by both the big-values and count1 decode
// loops.
func appendSign(f uint64, nf uint, v int32) (field uint64, nbits uint) {
	if v == 0 {
		return f, nf
	}
	f <<= 1
	if v < 0 {
		f |= 1
	}
	return f, nf + 1
}

// --- Test-only cross-package surface ---
//
// regionInfo, chooseRegions and writeSpectrum stay unexported per the
// task-5 brief's sketched API: they are internal encoder plumbing, not
// this package's real public surface (Task 8 defines that). But
// internal/dec's round-trip decode gate (encx_huffman_test.go) is a
// white-box test living in package dec, needed there because it drives
// the decoder's unexported l3Huffman/grInfo/scfLongTable directly; Go
// visibility rules mean it can only reach this package's EXPORTED names,
// even though "internal/dec importing internal/enc in a _test.go file"
// is itself the sanctioned exception to "enc must never import dec" (see
// PROVENANCE.md). The four symbols below are the minimal exported
// surface that gate needs, mirroring Task 2's identical precedent
// (internal/enc/filterbank.go's Filterbank/AnalyzeGranule/PCMScale
// exports for the same cross-package white-box reason): internal/-scoped,
// so no public API risk.

// EncodeHuffmanPin Huffman-codes ix's first bigValues pairs (all under
// codebook table) followed by count1 count1-quads (under count1Table,
// 0 = table A, 1 = table B), exactly as writeSpectrum would for a
// chooseRegions result that picked table for every region. Returns the
// bits written.
func EncodeHuffmanPin(w *bits.Writer, ix *[576]int32, bigValues, count1 int, table, count1Table uint8, sfbWidths *[22]int) int {
	part := spectrumPartition{bigValues: bigValues, count1: count1}
	ri := regionInfo{
		// region0Count=21 covers all 22 real long-block sfb's in one
		// region; harmless since table is pinned across all three
		// regions anyway (region1Count/tableSelect[1:] are never
		// consulted once bigValCnt hits 0 inside region 0's walk).
		region0Count: 21,
		region1Count: 0,
		tableSelect:  [3]uint8{table, table, table},
		count1Table:  count1Table,
	}
	// writeSpectrum now takes a *bandLayout rather than a raw sfb-width
	// table; this exported pin's own signature stays fixed (internal/dec's
	// encx_huffman_test.go calls it with a plain [22]int), so build a
	// minimal long-block layout from sfbWidths locally. Only width/nBands
	// matter to writeSpectrum's own walk (region/count1 emission never
	// reads win/nScf/slen1End), but the whole struct is filled in for
	// clarity.
	var lay bandLayout
	lay.nBands = 22
	lay.nScf = 21
	lay.slen1End = 11
	for i := range 22 {
		lay.width[i] = sfbWidths[i]
		lay.win[i] = -1
	}
	return writeSpectrum(w, ix, part, ri, &lay)
}

// BigTableDim and BigTableLinbits expose bigTables[t]'s shape: the
// round-trip gate needs a table's dimension (to sweep every (x,y) pair in
// its domain) and linbits (to build escape-magnitude test values and to
// cross-check against the decoder's linbitsTable) without duplicating ISO
// Table B.7's per-table layout in the test. See this section's doc
// comment for why they are exported.
func BigTableDim(t int) int { return bigTables[t].dim }

// BigTableLinbits is documented on BigTableDim.
func BigTableLinbits(t int) int { return bigTables[t].linbits }

// SfbWidthsLongRow returns a copy of sfbWidthsLong[rate] (rate: 0=44100,
// 1=48000, 2=32000 Hz), for the round-trip gate's grInfo.sfbTab pin and
// for cross-checking against the decoder's scfLongTable rows. Returned by
// value, not as a pointer into the package-level sfbWidthsLong array: a
// live pointer would let any future cross-package caller mutate (or race
// on) this package's internal table. See this section's doc comment for
// why it is exported.
func SfbWidthsLongRow(rate int) [22]int { return sfbWidthsLong[rate] }
