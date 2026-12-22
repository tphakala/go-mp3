package enc

import mbits "math/bits"

// This file holds what the bit counting knows about a quantized granule's
// big-values pairs: the cost of a pair under every table (pairRows), the running
// sums of those costs at every band edge (prefixCostsGo), and the cheapest table
// for the pairs between two edges (rangeMinGo). A magnitude enters a pair's cost
// clamped to 15; what lies above, the linbits of the escapes, depends on the
// largest magnitude of the range alone, which its class (magClassOf) stands for.

// The columns of a pairRows row that no table with codes of its own numbers.
const (
	colEscapes = 0  // how many of the two magnitudes escape; table 0 costs nothing
	colFam16   = 4  // tables 16 to 23 without their linbits; table 4 does not exist
	colFam24   = 14 // tables 24 to 31 without their linbits; table 14 does not exist
)

// pairRows holds one row of 16 costs per clamped pair (min(x,15)<<4 | min(y,15)):
// column t is the cost under the non-escape table t, codeword and sign bits, and
// the three columns above. A pair table t cannot code counts 0 there: the class of
// the range rules the table out (rangeAdjust.mask).
var pairRows = func() (r [256][16]uint16) {
	for x := range int32(escTableDim) {
		for y := range int32(escTableDim) {
			row := &r[x<<4|y]
			for _, t := range nonEscBigTables[1:] {
				if c := pairCost(bigTables[t], x, y); c < impossibleCost {
					row[t] = uint16(c)
				}
			}
			signs := uint16(min(x, 1) + min(y, 1))
			row[colEscapes] = uint16(x/escMaxDirect + y/escMaxDirect)
			row[colFam16] = uint16(table16Codes[x<<4|y].len) + signs
			row[colFam24] = uint16(table24Codes[x<<4|y].len) + signs
		}
	}
	return r
}()

// pairMin is the fewest bits any table spends on a clamped pair, a 15 paying the
// smallest escape.
var pairMin = func() (m [256]uint8) {
	for i := range m {
		best := impossibleCost
		for _, t := range validBigTables {
			best = min(best, pairCost(bigTables[t], int32(i>>4), int32(i&15)))
		}
		m[i] = uint8(best)
	}
	return m
}()

// nMagClasses is the number of magnitude classes magClassOf distinguishes.
const nMagClasses = 29

// magClassOf maps a quantized magnitude 0..maxQuant to its class: the value
// itself up to escMaxDirect, then one class per bit length of the escape part
// (m - escMaxDirect). The magnitudes of a class need the same linbits in either
// escape family and are coded by the same other tables, and the pair bound
// charges them the same (TestMagClasses). maxQuant lands in class nMagClasses-1.
func magClassOf(m int32) uint8 {
	if m <= escMaxDirect {
		return uint8(m)
	}
	return uint8(escMaxDirect + mbits.Len32(uint32(m-escMaxDirect)))
}

// magClassRep is the smallest magnitude of class c.
func magClassRep(c int) int32 {
	if c <= escMaxDirect {
		return int32(c)
	}
	return int32(escMaxDirect + 1<<(c-escMaxDirect-1))
}

// rangeAdjust turns the difference of two prefix rows into the bits of the range
// under each table, given the class of the range's largest magnitude: mul is what
// each escape costs in colFam16 and colFam24, the smallest linbits of the family
// that carry the class, and mask is all ones for a table that cannot code it. The
// kernels read mask at offset 0 and mul at 32.
type rangeAdjust struct {
	mask, mul [16]uint16
}

var rangeAdjusts = func() (r [nMagClasses]rangeAdjust) {
	for c := range r {
		for _, t := range nonEscBigTables {
			if magClassRep(c) >= int32(bigTables[t].dim) {
				r[c].mask[t] = 0xffff
			}
		}
		need := max(c-escMaxDirect, 0)
		r[c].mul[colFam16] = smallestLinbits(&escFam16Linbits, need)
		r[c].mul[colFam24] = smallestLinbits(&escFam24Linbits, need)
	}
	return r
}()

// smallestLinbits returns the first of a family's ascending linbits that is at
// least need, which is at most 13, where both families end.
func smallestLinbits(linbits *[8]int, need int) uint16 {
	for _, l := range linbits {
		if l >= need {
			return uint16(l)
		}
	}
	panic("enc: no escape table carries this magnitude")
}

// rangeMinGo returns the cheapest table's bits for the pairs between two prefix
// rows. It and prefixCostsGo are the references for the kernels and the code the
// other builds run. No sum overflows: 288 pairs cost at most 21 bits each in any
// column, and their 576 escapes 13 linbits each (TestRegionCostSumsFit).
func rangeMinGo(hi, lo *[16]uint16, adj *rangeAdjust) int {
	best := uint16(0xffff)
	escapes := hi[colEscapes] - lo[colEscapes]
	for t := range hi {
		best = min(best, (hi[t]-lo[t]+escapes*adj.mul[t])|adj.mask[t])
	}
	return int(best)
}

// prefixCostsGo fills cost[k+1] with the summed pairRows of pairs [0, pb[k+1]) and
// floor[k+1] with the sum over the bands up to k of each band's cheapest table.
// Row 0 of both is not written and has to be zero. The kernels take idx below
// 256 (scanLines), classes from magClassOf, and pb as pairBoundaries makes it.
func prefixCostsGo(idx *[288]uint16, pb *[40]int, class *[40]uint8, nBands int, cost *[40][16]uint16, floor *[40]int32) {
	_ = idx[:pb[nBands]] // panic on a bad layout, as the kernels' callers do
	var acc, prev [16]uint16
	p, sum := 0, int32(0)
	for k := range nBands {
		for ; p < pb[k+1]; p++ {
			row := &pairRows[idx[p]&255]
			for t := range acc {
				acc[t] += row[t]
			}
		}
		sum += int32(rangeMinGo(&acc, &prev, &rangeAdjusts[class[k]]))
		cost[k+1], floor[k+1], prev = acc, sum, acc
	}
}
