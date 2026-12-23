package enc

import (
	"github.com/tphakala/go-mp3/internal/bits"
)

// impossibleCost is what pairCost returns for a pair the table cannot represent
// at all: a non-escape table asked for a value beyond its dim-1, or an escape
// table asked for a magnitude beyond 15+2^linbits-1. It is above the bits of any
// granule, yet summing it over the 288 pairs of one, as the tests do, stays far
// inside int's range on both amd64 and arm64.
const impossibleCost = 1 << 20

// uncapped is the cap on a region search that never binds.
const uncapped = impossibleCost

// nonEscBigTables lists the codebooks below the escape families (16-31), those
// with a column of their own in pairRows. Table 0 codes only zeros, the slots 4
// and 14 are invalid, and pairRows gives their columns to the escape families. A
// column has no room for an escape's linbits, so every member must have
// linbits == 0. TestEscFamilyTablePartition pins these properties against bigTables.
var nonEscBigTables = [14]uint8{0, 1, 2, 3, 5, 6, 7, 8, 9, 10, 11, 12, 13, 15}

// escFam16 and escFam24 are the first tables of the two ISO escape families,
// 16-23 and 24-31. The tables of a family share their codewords (table16Codes,
// table24Codes) and differ only in linbits, which ascend to 13. A family therefore
// needs one codeword and sign cost per pair, and its cheapest table for a range is
// the first whose linbits carry the range's largest magnitude (escTable).
const (
	escFam16 = 16
	escFam24 = 24
)

// escTable returns the first table of the family starting at first whose linbits
// carry the magnitudes of class c (magClassOf): 13 linbits carry every class.
func escTable(first, c uint8) uint8 {
	for bigTables[first].linbits < int(c)-escMaxDirect {
		first++
	}
	return first
}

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
// codedPairs.regions and writeSpectrum both call this so their region-boundary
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

// codedPairs is a quantized granule as the bit counting reads it. load fills scan
// and idx, loadClasses or loopSpectrum.bandClasses fills class, and regions fills
// cost and floor from those for the partition it is given.
type codedPairs struct {
	scan lineScan
	idx  [288]uint16 // each pair as pairRows indexes it (scanLinesGo)

	// These are indexed up to nBands, which reaches 39 for a blockLong-typed
	// granule over a short layout, so they are sized [40] like pairBoundaries'
	// array (AGENTS.md rule 9).
	class [40]uint8      // magClassOf the largest big-values magnitude of each band
	cost  [40][16]uint16 // prefixCostsGo's column sums; row 0 stays zero
	floor [40]int32      // prefixCostsGo's sum of band minima; row 0 stays zero

	// split holds the band boundaries (regionBounds) of the last split chooseRegions
	// picked, zero before the first one. It only shortens the next search.
	split [2]int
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

// mayFit reports whether bigValuesFloor of the first bigValues pairs is at most
// room. It adds them up only when that is in doubt.
func (p *codedPairs) mayFit(bigValues, room int) bool {
	return maxPairMin*bigValues <= room || p.bigValuesFloor(bigValues) <= room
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

// rangeClass is the class of the largest magnitude of bands [a, b), 0 when there are none.
func (p *codedPairs) rangeClass(a, b int) (class uint8) {
	for _, c := range p.class[a:b] {
		class = max(class, c)
	}
	return class
}

// rangeTable is the cheapest table for the pairs of bands [a, b) and its bits,
// the lowest-numbered one on a tie. An empty or all-zero range has class 0 and
// costs 0 bits with table 0, the first one tried and the "region empty/all-zero"
// convention regionInfo documents.
func (p *codedPairs) rangeTable(a, b int) (cost int, table uint8) {
	class := p.rangeClass(a, b)
	adj := &rangeAdjusts[class]
	hi, lo := &p.cost[b], &p.cost[a]
	best := uint16(0xffff) // what mask leaves of a table that cannot code the range
	for _, t := range nonEscBigTables {
		if c := adj.bits(hi, lo, int(t)); c < best {
			best, table = c, t
		}
	}
	if c := adj.bits(hi, lo, colFam16); c < best {
		best, table = c, escTable(escFam16, class)
	}
	if c := adj.bits(hi, lo, colFam24); c < best {
		best, table = c, escTable(escFam24, class)
	}
	return int(best), table
}

// regions picks the region layout and tables for part's big values that the side
// info of blockType can carry: the best of all splits for a long granule, the
// fixed one for a window-switching granule (start, short, stop). load and the
// classes come first; c1Bits and c1Table are what count1Bits returns for part. It
// returns true when the big values cost at most capBits, and false otherwise (the
// returned regionInfo is then not a coding to use). capBits is at most uncapped, and
// a long granule needs a layout of 2 bands or more, one for each region count its
// side info carries: with fewer there is no split and the result is false.
func (p *codedPairs) regions(part spectrumPartition, lay *bandLayout, blockType, c1Bits int, c1Table uint8, capBits int) (ri regionInfo, ok bool) {
	pb := pairBoundaries(lay, part.bigValues)
	prefixCosts(&p.idx, &pb, &p.class, lay.nBands, &p.cost, &p.floor)
	if blockType == blockLong {
		ri, ok = p.chooseRegions(lay.nBands, capBits)
	} else {
		ri = p.fixedRegions(lay.nBands, blockType)
		ok = ri.bits <= capBits
	}
	ri.bits += c1Bits
	ri.count1Table = c1Table
	return ri, ok
}

// chooseRegions picks region boundaries (on scalefactor-band edges, per
// ISO 2.4.2.7) and per-region codebooks minimizing the big-values bits, by exact
// search over region0Count x region1Count with the prefix sums in cost. It
// returns the best split and true when that split costs at most capBits, and
// false otherwise. Ties break toward smaller region0Count then region1Count
// (guaranteed by iterating both ascending and only replacing the running
// best on a strictly smaller total).
//
// The region0Count+region1Count+2<=n bound (ISO 2.4.2.7's region0_count and
// region1_count each contribute count+1 scalefactor bands) keeps every explored
// split within the layout's n coding bands; a wider search would only reach
// nominal boundaries that already saturate to n via pairBoundaries' clamp, so
// nothing optimal is excluded.
//
// The search prunes without changing the winner. floor[k] sums, over the coding
// bands below k, each band's cheapest single table, so the cheapest table of any
// range [a, b) costs at least floor[b]-floor[a] (a minimum of sums is at least
// the sum of minima). The running best is replaced only by a strictly smaller
// total, so a split whose floor already reaches it cannot win and is never
// costed; the first split that does win is the same one the plain search finds,
// ties included. Starting the running best at capBits+1 prunes every split over
// the cap from the start. The last search's split is costed first and lowers that cap:
// the best split costs at most as much, and consecutive codings of a granule-channel
// mostly pick the same or a similar one.
func (p *codedPairs) chooseRegions(n, capBits int) (regionInfo, bool) {
	floor := &p.floor
	if int(floor[n]) > capBits {
		return regionInfo{}, false
	}
	if a, c := p.split[0], p.split[1]; a > 0 && c <= n {
		capBits = min(capBits, p.splitCost(a, c, n))
	}
	bestBits := capBits + 1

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
	if bestBits > capBits {
		return regionInfo{}, false
	}

	p.split = [2]int{bestA, bestC}
	_, t0 := p.rangeTable(0, bestA)
	_, t1 := p.rangeTable(bestA, bestC)
	_, t2 := p.rangeTable(bestC, n)
	return regionInfo{
		region0Count: bestR0,
		region1Count: bestR1,
		tableSelect:  [3]uint8{t0, t1, t2},
		bits:         bestBits,
	}, true
}

// splitCost is the cost of the big values with regions ending at bands a, c and n.
func (p *codedPairs) splitCost(a, c, n int) int {
	return p.rangeMin(0, a, p.rangeClass(0, a)) + p.rangeMin(a, c, p.rangeClass(a, c)) + p.rangeMin(c, n, p.rangeClass(c, n))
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
// to n).
//
// The returned regionInfo's region0Count/region1Count are chosen so
// regionBounds reproduces this exact split (region0Count=a-1, region1Count
// wide enough to saturate the end at n): they are cache-only,
// consumed by writeSpectrum, and writeSideInfo's window-switching branch
// never emits them to the bitstream.
func (p *codedPairs) fixedRegions(n, blockType int) regionInfo {
	a := 8
	if blockType == blockShort {
		a = 9
	}
	a = min(a, n)
	cost0, t0 := p.rangeTable(0, a)
	cost1, t1 := p.rangeTable(a, n)
	return regionInfo{
		region0Count: a - 1,
		region1Count: n, // saturates regionBounds' c to n: no region 2
		tableSelect:  [3]uint8{t0, t1, t1},
		bits:         cost0 + cost1,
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
	p := 0
	for region, end := range [3]int{pb[a], pb[c], part.bigValues} {
		bt := &bigTables[ri.tableSelect[region]]
		for ; p < end; p++ {
			writePair(w, bt, ix[2*p], ix[2*p+1])
		}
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
			f, nf = uint64(e.code), uint(e.len)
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
//
// The magnitudes stay unclamped when bt has no escape. That is safe because the
// region costs (rangeAdjust.mask) never select such a table for a range with a magnitude
// above its dim-1, and the quantizer clamps every magnitude to maxQuant=8206,
// the largest value any table can represent (15 + 2^13-1, the linbits-13
// escape families' capacity), so one feasible table is always left.
func writePair(w *bits.Writer, bt *huffTable, x, y int32) {
	ax, ay := abs32(x), abs32(y)
	if bt.linbits == 0 {
		e := bt.codes[int(ax)*bt.dim+int(ay)]
		f, nf := appendSign(uint64(e.code), uint(e.len), x)
		f, nf = appendSign(f, nf, y)
		w.WriteBits(uint32(f), int(nf))
		return
	}
	maxDirect := int32(bt.dim - 1)
	e := bt.codes[int(min(ax, maxDirect))*bt.dim+int(min(ay, maxDirect))]
	f, nf := appendEscaped(uint64(e.code), uint(e.len), maxDirect, bt.linbits, x)
	f, nf = appendEscaped(f, nf, maxDirect, bt.linbits, y)
	// bits.Writer.WriteBits accepts at most 32 bits per call. The widest field
	// in bigTables is 36 bits (table 23's (15,15) codeword with both values
	// escaped and signed), so the top nf-32 bits go first when it overflows.
	if nf > 32 {
		w.WriteBits(uint32(f>>32), int(nf-32))
		nf = 32
	}
	w.WriteBits(uint32(f), int(nf))
}

// appendEscaped appends the escape field (from maxDirect up) and the sign bit of a
// value coded under an escape table to the nf-bit field f, mirroring
// l3Huffman's per-nibble decode (see writePair's doc comment).
func appendEscaped(f uint64, nf uint, maxDirect int32, linbits int, v int32) (field uint64, nbits uint) {
	if over := abs32(v) - maxDirect; over >= 0 {
		f = f<<uint(linbits) | uint64(uint32(over))
		nf += uint(linbits)
	}
	return appendSign(f, nf, v)
}

// appendSign appends the sign bit (1 = negative) of a nonzero v to the nf-bit field f,
// matching l3Huffman's one-bit sign flush for a nonzero value, used by both the
// big-values and count1 decode loops. It does not branch, since on quiet lines it is as
// good as random whether v is zero.
func appendSign(f uint64, nf uint, v int32) (field uint64, nbits uint) {
	signs := uint(uint32(v|-v) >> 31)
	return f<<(signs&1) | uint64(uint32(v)>>31), nf + signs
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
