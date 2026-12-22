package enc

import (
	mbits "math/bits"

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
// the tables bigValuesPrefixCostGo (the pure-Go reference, which runs under
// noasm, on amd64 without AVX2 and on other architectures) still costs one at
// a time, since each has its own codes slice. The SIMD kernels cost all 32
// slots through pairCost rows instead. Tables 4 and 14 stay excluded (invalid
// slots). Every member must have linbits == 0 and dim >= 1:
// bigValuesPrefixCostGo costs them with pairCostDirect, which has no escape
// handling at all, so a member
// that grew linbits would be mispriced with no escape addend and no runtime
// complaint. TestEscFamilyTablePartition pins both properties against
// bigTables. Move such a table into an escape family instead of adding it here.
var nonEscBigTables = [14]uint8{0, 1, 2, 3, 5, 6, 7, 8, 9, 10, 11, 12, 13, 15}

// escFam16Tables / escFam16Linbits describe ISO escape tables 16-23, which
// all share table16Codes (dim 16, maxDirect 15) and differ only in linbits.
// escFam24* describe tables 24-31, sharing table24Codes. These let
// bigValuesPrefixCostGo compute the shared codeword+sign cost once per family
// per pair (the expensive codes[] lookup) and add only the per-table
// linbits escape term, algebraically identical to a pairCost call per table
// (issue #37). linbits values copied verbatim from bigTables in
// hufftables.go.
var (
	escFam16Tables  = [8]uint8{16, 17, 18, 19, 20, 21, 22, 23}
	escFam16Linbits = [8]int{1, 2, 3, 4, 6, 8, 10, 13}
	escFam24Tables  = [8]uint8{24, 25, 26, 27, 28, 29, 30, 31}
	escFam24Linbits = [8]int{4, 5, 6, 7, 8, 9, 11, 13}
)

// escFam16MaxVal / escFam24MaxVal are each family's per-table maxVal bound,
// escMaxDirect + (1<<linbits) - 1: the largest magnitude that table can
// escape to before a pair becomes unrepresentable. They depend only on the
// fixed linbits list, not on the pair being costed, so accumEscFamilyCost
// reads them instead of recomputing the shift for every pair (issue #37's
// escape-family factoring, taken one step further). Pure hoisting: the same
// int32 arithmetic as the inline form, evaluated once at package init.
var (
	escFam16MaxVal = escFamMaxVals(&escFam16Linbits)
	escFam24MaxVal = escFamMaxVals(&escFam24Linbits)
)

// escFamMaxVals derives a family's maxVal table from its linbits list,
// matching accumEscFamilyCost's former inline expression exactly.
func escFamMaxVals(linb *[8]int) [8]int32 {
	var mv [8]int32
	for j, l := range linb {
		mv[j] = escMaxDirect + (int32(1) << uint(l)) - 1
	}
	return mv
}

// Escape codebooks 16-31 share a common 16x16 geometry: the codeword table is
// indexed by the clamped magnitudes with stride escTableDim, and any magnitude
// at or above escMaxDirect is coded via the linbits escape rather than a direct
// codeword. Named here so accumEscFamilyCost documents intent instead of
// repeating the bare 15/16 literals (pairCost derives the same bound as
// t.dim-1 for the general case).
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
// pairCost is the general entry point, a two-way dispatch over the halves
// below; the halves themselves exist because Go charges a flat 57 for any
// call to a non-inlinable function, so a hot loop that wants an inlined
// per-pair cost has to call the half it needs directly rather than the
// dispatcher (issue #48). bigValuesPrefixCostGo's per-pair loop therefore
// inlines pairCostDirect (issue #56), not pairCost: it costs only
// nonEscBigTables, every one of which has linbits == 0
// (TestEscFamilyTablePartition pins that), and the escape families reach
// their costs through escFamilyPrefix (issue #66; accumEscFamilyFlat and
// accumEscFamilyCost now survive only as its test oracle).
//
// pairCost itself stays the one entry point that is correct for an arbitrary
// table. Its production callers are buildPairCostRows (the prefix-cost
// kernels' pairCostRows, filled at package init in the amd64 and arm64
// non-noasm builds) and buildPairMinDirect (part3bound.go, the exact scan's
// skip bound, every build); the tests use it as the oracle that both halves
// are checked against.
func pairCost(t huffTable, ax, ay int32) int {
	if t.linbits > 0 {
		return pairCostEsc(t, ax, ay)
	}
	return pairCostDirect(t, ax, ay)
}

// pairCostDirect is pairCost's linbits == 0 half: with no escape available,
// a magnitude beyond dim-1 is simply unrepresentable, and the codeword index
// is the magnitude itself. Small enough to inline, which is the point.
func pairCostDirect(t huffTable, ax, ay int32) int {
	if t.codes == nil {
		return impossibleCost
	}
	maxDirect := int32(t.dim - 1)
	if ax > maxDirect || ay > maxDirect {
		return impossibleCost
	}
	cost := int(t.codes[int(ax)*t.dim+int(ay)].len)
	if ax != 0 {
		cost++
	}
	if ay != 0 {
		cost++
	}
	return cost
}

// pairCostEsc is pairCost's linbits > 0 half: a magnitude beyond
// dim-1 + (1<<linbits - 1) is unrepresentable, the codeword index saturates
// at dim-1, and every magnitude at or above dim-1 pays the linbits escape.
func pairCostEsc(t huffTable, ax, ay int32) int {
	if t.codes == nil {
		return impossibleCost
	}
	maxDirect := int32(t.dim - 1)
	maxVal := maxDirect + (int32(1)<<uint(t.linbits) - 1)
	if ax > maxVal || ay > maxVal {
		return impossibleCost
	}
	ix, iy := ax, ay
	if ix > maxDirect {
		ix = maxDirect
	}
	if iy > maxDirect {
		iy = maxDirect
	}
	cost := int(t.codes[int(ix)*t.dim+int(iy)].len)
	if ax >= maxDirect {
		cost += t.linbits
	}
	if ay >= maxDirect {
		cost += t.linbits
	}
	if ax != 0 {
		cost++
	}
	if ay != 0 {
		cost++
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
// arithmetic can never diverge. The
// prefix-cost kernels rely on its output being non-decreasing within 288
// for bigValues in 0..288 (TestPairBoundariesProducerContract).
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

// accumEscFamilyFlat is accumEscFamilyCost's non-escaping case: with neither
// magnitude at or above escMaxDirect, no table in the family applies a linbits
// addend and none can find the pair unrepresentable, so every one of the eight
// costs is the same shared codeword-plus-sign total. Since issue #66 folded the
// production escape-family cost into escFamilyAccum (reached through
// escFamilyPrefix), this and accumEscFamilyCost
// survive only as the differential test oracle (escFamilyAccumScalarOld).
//
// Callers must test that themselves; this half does not re-check it, and
// the way it fails is worth knowing before adding a caller. At exactly
// escMaxDirect the index stays inside codes, so it returns a cost that
// silently omits every linbits addend, which is the cheap direction and so
// the one that would change table selection. Only a magnitude at or above
// escTableDim is out of range and panics.
func accumEscFamilyFlat(acc *[8]int, codes []codeEntry, ax, ay int32) {
	base := int(codes[int(ax)*escTableDim+int(ay)].len)
	if ax != 0 {
		base++
	}
	if ay != 0 {
		base++
	}
	for j := range acc {
		acc[j] += base
	}
}

// accumEscFamilyCost adds, into the per-family running-cost accumulator acc,
// the cost of encoding pair (ax, ay) under every table of a dim-16 escape
// family sharing codes slice codes and linbits list linb. It is the exact
// per-table result of pairCost, computed with the shared codeword lookup and
// sign bits done once (issue #37's escape-family factoring). ax, ay are
// already-absolute magnitudes. acc[j] corresponds to family table j.
//
// pairCost semantics reproduced exactly: maxDirect is 15 for these tables,
// so the codeword index is min(val, 15); a value >= 15 takes the escape
// addend linbits (index 15 is the escape marker, ISO 2.4.2.7), and a value
// beyond 15 + (1<<linbits) - 1 makes the pair unrepresentable (impossibleCost).
//
// This function stays correct for any pair. It once split escaping from
// non-escaping pairs (routing the flat case to accumEscFamilyFlat for an
// inlinable fast path, issue #48); since issue #66 folded the production path
// into escFamilyAccum (reached through escFamilyPrefix), both halves
// now serve only as the differential test
// oracle (escFamilyAccumScalarOld), so the split is kept for that oracle's
// fidelity to the historical scalar path, not for hot-path performance.
// maxv is the family's precomputed per-table maxVal bounds (escFam16MaxVal /
// escFam24MaxVal), passed in rather than recomputed per pair.
func accumEscFamilyCost(acc, linb *[8]int, maxv *[8]int32, codes []codeEntry, ax, ay int32) {
	ix, iy := ax, ay
	if ix > escMaxDirect {
		ix = escMaxDirect
	}
	if iy > escMaxDirect {
		iy = escMaxDirect
	}
	base := int(codes[int(ix)*escTableDim+int(iy)].len)
	if ax != 0 {
		base++
	}
	if ay != 0 {
		base++
	}
	escX, escY := ax >= escMaxDirect, ay >= escMaxDirect
	for j := range linb {
		if ax > maxv[j] || ay > maxv[j] {
			acc[j] += impossibleCost
			continue
		}
		c := base
		l := linb[j]
		if escX {
			c += l
		}
		if escY {
			c += l
		}
		acc[j] += c
	}
}

// bigValuesPrefixCostGo fills prefixCost[k][t]: the bits needed to encode
// pairs [0, pb[k]) of ix using table t, for every table t in
// validBigTables and every coding-band prefix k in [0,lay.nBands]. Fills a
// caller-owned array in place rather than returning by value, since it runs
// up to 150x per granule inside the outer loop's masking escalation and the
// [40][32]int32 result is large enough that a by-value return costs a
// measurable copy on every call.
//
// The layout is band-major ([k][t], band prefix outermost) and int32 so
// rangeCost's SIMD min-reduce reads a contiguous 32-wide band row per prefix
// (issue #57). Values are bit costs; the worst-case cumulative (about 3e8,
// bounded by impossibleCost times 288 pairs) is far inside int32. The invalid
// table columns 4 and 14 are filled with an all-impossible ramp so a fixed
// 32-wide reduction still equals the min over valid tables (see the ramp fill).
func bigValuesPrefixCostGo(ix *[576]int32, pb *[40]int, lay *bandLayout, prefixCost *[40][32]int32) {
	// Pre-hoist the per-pair absolute values once (issue #37): the per-table
	// loop below otherwise recomputes abs32 of the same two int32s 30 times
	// per pair. ax/ay are fixed-size local arrays, stack-allocated, so this
	// stays zero-alloc. nPairs is pb's last (already-clamped) boundary, at
	// most 288 (partitionSpectrum caps bigValues there).
	nPairs := pb[lay.nBands]
	var ax, ay [288]int32
	for p := range nPairs {
		ax[p] = abs32(ix[2*p])
		ay[p] = abs32(ix[2*p+1])
	}

	// Non-escape tables: each has its own codes slice, so cost them
	// individually (abs already hoisted). pairCostDirect's per-table
	// invariants (its codes-nil guard and maxDirect = dim-1) do not depend on
	// the pair, so lift them out of the per-pair loop and inline the rest,
	// instead of re-deriving them on each of the up to 288 pairs per table
	// (issue #56; pairCostDirect stays the shared helper for its other
	// callers). Every nonEscBigTables member has non-nil codes and dim >= 1
	// (TestEscFamilyTablePartition pins linbits == 0 and dim >= 1; tables 4 and
	// 14, the only nil-codes slots, are excluded), so the nil branch is
	// unreachable for these tables; it stays to match pairCostDirect's graceful
	// impossibleCost (rather than a nil-index panic) if that ever changes.
	for _, t := range nonEscBigTables {
		bt := bigTables[t]
		codes := bt.codes
		dim := bt.dim
		maxDirect := int32(dim - 1)
		cost := 0
		p := 0
		if codes == nil {
			for k := range lay.nBands {
				end := pb[k+1]
				cost += (end - p) * impossibleCost
				p = end
				prefixCost[k+1][t] = int32(cost)
			}
			continue
		}
		for k := range lay.nBands {
			end := pb[k+1]
			for ; p < end; p++ {
				x, y := ax[p], ay[p]
				if x > maxDirect || y > maxDirect {
					cost += impossibleCost
					continue
				}
				c := int(codes[int(x)*dim+int(y)].len)
				if x != 0 {
					c++
				}
				if y != 0 {
					c++
				}
				cost += c
			}
			prefixCost[k+1][t] = int32(cost)
		}
	}

	// Escape families 16-23 and 24-31: the shared codeword and sign cost for
	// each family is computed once per pair here (the codes[] gather, done once
	// per pair rather than per table), then escFamilyPrefix folds in each
	// table's linbits escape term across the family's 8 lanes (issue #66,
	// generalizing issue #37's per-family factoring). base16/base24 hold the
	// per-pair codeword-plus-sign totals; ax/ay carry the unclamped magnitudes
	// the maxVal and escape tests still need.
	var base16, base24 [288]int32
	for p := range nPairs {
		x, y := ax[p], ay[p]
		cx, cy := x, y
		if cx > escMaxDirect {
			cx = escMaxDirect
		}
		if cy > escMaxDirect {
			cy = escMaxDirect
		}
		var sign int32
		if x != 0 {
			sign++
		}
		if y != 0 {
			sign++
		}
		base16[p] = int32(table16Codes[int(cx)*escTableDim+int(cy)].len) + sign
		base24[p] = int32(table24Codes[int(cx)*escTableDim+int(cy)].len) + sign
	}

	escFamilyPrefix(prefixCost, pb, lay.nBands, &ax, &ay, &base16, &base24)

	// Invalid table slots 4 and 14 carry no codes and are never selected, but
	// rangeCost's SIMD min-reduce scans the full 32-wide band row rather than
	// only validBigTables. Fill them with the all-impossible ramp
	// pb[k]*impossibleCost, exactly what a table that cannot represent any pair
	// would sum to, so their range difference (pb[b]-pb[a])*impossibleCost can
	// never undercut a representable table: the 32-wide min then equals the min
	// over the valid tables (which the scalar rangeCost still computes directly).
	// Row 0 (the empty prefix) stays zero for every table.
	for k := range lay.nBands {
		ramp := int32(pb[k+1] * impossibleCost)
		prefixCost[k+1][4] = ramp
		prefixCost[k+1][14] = ramp
	}
}

// rangeCost returns the cheapest single table (and its cost) for encoding
// pairs [pb[a], pb[b]) of a big-values region, using prefixCost's
// per-table per-band-prefix sums. An empty range (pb[a]==pb[b]) costs 0
// bits with table 0, the "region empty/all-zero" convention regionInfo
// documents.
//
// This is the table-returning form the three final region costings need. The
// range search in chooseRegionsWithin, which needs only the minimum cost and
// not the table, uses rangeCostMin instead, whose SIMD reduction is the payoff
// of the band-major layout.
func rangeCost(prefixCost *[40][32]int32, pb *[40]int, a, b int) (cost int, table uint8) {
	if pb[a] == pb[b] {
		return 0, 0
	}
	best := impossibleCost
	var bestT uint8
	rb := &prefixCost[b]
	ra := &prefixCost[a]
	for _, t := range validBigTables {
		c := int(rb[t] - ra[t])
		if c < best {
			best, bestT = c, t
		}
	}
	return best, bestT
}

// rangeCostMin returns just the cheapest table's cost for pairs [pb[a], pb[b]),
// without identifying which table. It is rangeCost's inner minimization with the
// table tracking dropped, so the whole 32-wide band-difference reduces through
// the fused SIMD kernel (subMinReduce) over contiguous int32 rows. The invalid
// table columns 4 and 14 carry the all-impossible ramp bigValuesPrefixCost
// fills, so the 32-wide minimum equals the minimum over validBigTables that
// rangeCost computes, keeping the range search and the final costing in exact
// agreement. An empty range costs 0 (the regionInfo all-zero convention).
func rangeCostMin(prefixCost *[40][32]int32, pb *[40]int, a, b int) int {
	if pb[a] == pb[b] {
		return 0
	}
	return int(subMinReduce(prefixCost[b][:], prefixCost[a][:]))
}

// count1Cost returns the bit cost of the count1 (quad) region under the
// cheaper of table A and table B, and which table that is (0 = A,
// 1 = B). partitionSpectrum guarantees every quad element's magnitude is
// 0 or 1 here, so the presence pattern (which elements are nonzero) IS
// the magnitude pattern, and an element's low bit is its presence.
func count1Cost(ix *[576]int32, part spectrumPartition) (bitsCost int, table uint8) {
	start := part.bigValues * 2
	quads := ix[start : start+4*part.count1]
	costA, signs := 0, 0
	for len(quads) >= 4 {
		// Every element is -1, 0 or 1 here, so its low bit is its presence.
		idx := int(quads[0]&1)<<3 | int(quads[1]&1)<<2 | int(quads[2]&1)<<1 | int(quads[3]&1)
		costA += int(count1ALenSigns[idx])
		signs += int(count1Signs[idx])
		quads = quads[4:]
	}
	costB := 4*part.count1 + signs
	if costA <= costB {
		return costA, 0
	}
	return costB, 1
}

// count1ALenSigns[idx] is table A's codeword length plus the sign bits of the
// count1 quad with presence pattern idx (quadIndex), and count1Signs[idx] the
// sign bits alone; table B costs 4 plus the sign bits.
var count1ALenSigns, count1Signs = func() (a, s [16]uint8) {
	for idx := range 16 {
		n := mbits.OnesCount8(uint8(idx))
		a[idx] = count1A[idx].len + uint8(n)
		s[idx] = uint8(n)
	}
	return a, s
}()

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
// The search itself is chooseRegionsWithin, uncapped here.
func chooseRegions(ix *[576]int32, part spectrumPartition, lay *bandLayout) regionInfo {
	c1Bits, c1Table := count1Cost(ix, part)
	ri, _ := chooseRegionsWithin(ix, part, lay, c1Bits, c1Table, impossibleCost-1)
	return ri
}

// chooseRegionsWithin is chooseRegions given the count1 cost (c1Bits, c1Table
// as count1Cost returns them) and a cap on the big-values bits: it returns the
// split chooseRegions would pick and true when that split's big-values cost is
// at most capBits, and false otherwise (the returned regionInfo is then not a
// coding). capBits impossibleCost-1 never binds: every split of magnitudes up
// to maxQuant costs less than impossibleCost.
//
// The search prunes without changing the winner. bandFloor[k] sums, over the
// coding bands below k, each band's cheapest single table, so the cheapest
// table of any range [a, b) costs at least bandFloor[b]-bandFloor[a] (a
// minimum of sums is at least the sum of minima). The running best is replaced
// only by a strictly smaller total, so a split whose floor already reaches it
// cannot win and is never costed; the first split that does win is the same
// one the plain search finds, ties included. Starting the running best at
// capBits+1 prunes every split over the cap from the start.
func chooseRegionsWithin(ix *[576]int32, part spectrumPartition, lay *bandLayout, c1Bits int, c1Table uint8, capBits int) (regionInfo, bool) {
	pb := pairBoundaries(lay, part.bigValues)
	var prefixCost [40][32]int32
	bigValuesPrefixCost(ix, &pb, lay, &prefixCost)
	n := lay.nBands

	// bandFloor is indexed up to n, which reaches 39 for a blockLong-typed
	// granule over a short layout, so it is sized [40] like pb (AGENTS.md rule 9).
	var bandFloor [40]int
	for k := range n {
		bandFloor[k+1] = bandFloor[k] + rangeCostMin(&prefixCost, &pb, k, k+1)
	}
	limit := min(capBits+1, impossibleCost)
	bestBits := limit
	if bandFloor[n] >= bestBits {
		return regionInfo{}, false
	}

	// Every combo the bound admits has r0+r1+2 <= lay.nBands, so regionBounds
	// never clamps it: a = r0+1 and c = r0+r1+2. Each middle range [a, c) is
	// therefore distinct and costed once, uncached; the head range [0, a) is
	// shared by every r1 of one r0 and hoisted out of the r1 loop; the tail
	// range [c, lay.nBands) is shared by every combo with the same r0+r1 and is
	// memoized by c in tail. A middle range that ends at lay.nBands is also a
	// tail range and is costed in both roles, which is 162 rangeCostMin calls
	// for the 22-band long layout where a memo over every (a, b) pair would make
	// 159; that is the count without pruning, and the band floor and the cap
	// skip the ranges of a split that cannot win. The nBands bound makes both
	// loops stop at the first combo it rejects, so they break instead of skipping each
	// rejected combo.
	//
	// tail is indexed by c = r0+r1+2, which the loop bounds r0 <= 15 and
	// r1 <= 7 keep within 24 (within [2, 22] on the production long-block
	// path), so it never needs more than 25 entries. It is sized [40] to match
	// pb, whose index reaches lay.nBands, 39 for a blockLong-typed granule over
	// a short layout (as TestOuterLoopShortConverges exercises); AGENTS.md
	// rule 9 records which of the [40] dimensions are load-bearing.
	//
	// The search deliberately keeps the cost alone and discards rangeCost's
	// table, even though that means re-costing the three winning ranges after
	// the search. Discarding it is what lets the compiler strip the
	// best-table tracking out of rangeCost's 30-table search loop, which runs
	// per distinct range, and that loop costs far more than three recomputes.
	// Issue #48 proposed carrying the table through the memo instead, judging
	// it negligible; measured on the frame benchmarks it is a 6% per-frame
	// REGRESSION, so the proposal was dropped rather than applied.
	var tail [40]int
	var tailSet [40]bool
	var bestR0, bestR1, bestA, bestC int
	for r0 := range 16 {
		a := r0 + 1
		if a+1 > n {
			break
		}
		head := rangeCostMin(&prefixCost, &pb, 0, a)
		if head+bandFloor[n]-bandFloor[a] >= bestBits {
			continue
		}
		for r1 := range 8 {
			c := a + r1 + 1
			if c > n {
				break
			}
			floor := head + bandFloor[c] - bandFloor[a]
			if !tailSet[c] {
				if floor+bandFloor[n]-bandFloor[c] >= bestBits {
					continue
				}
				tail[c], tailSet[c] = rangeCostMin(&prefixCost, &pb, c, n), true
			}
			if floor+tail[c] >= bestBits {
				continue
			}
			total := head + rangeCostMin(&prefixCost, &pb, a, c) + tail[c]
			if total < bestBits {
				bestBits = total
				bestR0, bestR1, bestA, bestC = r0, r1, a, c
			}
		}
	}
	if bestBits == limit && capBits < impossibleCost-1 {
		return regionInfo{}, false
	}

	cost0, t0 := rangeCost(&prefixCost, &pb, 0, bestA)
	cost1, t1 := rangeCost(&prefixCost, &pb, bestA, bestC)
	cost2, t2 := rangeCost(&prefixCost, &pb, bestC, lay.nBands)
	return regionInfo{
		region0Count: bestR0,
		region1Count: bestR1,
		tableSelect:  [3]uint8{t0, t1, t2},
		bits:         cost0 + cost1 + cost2 + c1Bits,
		count1Table:  c1Table,
	}, true
}

// chooseRegionsWS picks per-table costs for a window-switching granule's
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
func chooseRegionsWS(ix *[576]int32, part spectrumPartition, lay *bandLayout, blockType int) regionInfo {
	c1Bits, c1Table := count1Cost(ix, part)
	return chooseRegionsWSC1(ix, part, lay, blockType, c1Bits, c1Table)
}

// chooseRegionsWSC1 is chooseRegionsWS given the count1 cost (c1Bits, c1Table
// as count1Cost returns them).
func chooseRegionsWSC1(ix *[576]int32, part spectrumPartition, lay *bandLayout, blockType, c1Bits int, c1Table uint8) regionInfo {
	a := 8
	if blockType == blockShort {
		a = 9
	}
	a = min(a, lay.nBands)

	pb := pairBoundaries(lay, part.bigValues)
	var prefixCost [40][32]int32
	bigValuesPrefixCost(ix, &pb, lay, &prefixCost)

	cost0, t0 := rangeCost(&prefixCost, &pb, 0, a)
	cost1, t1 := rangeCost(&prefixCost, &pb, a, lay.nBands)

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
