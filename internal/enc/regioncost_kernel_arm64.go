//go:build !noasm

package enc

// prefixCosts is prefixCostsGo through the NEON kernel.
func prefixCosts(idx *[288]uint16, pb *[40]int, class *[40]uint8, nBands int, cost *[40][16]uint16, floor *[40]int32) {
	checkPrefixCostLayout(pb, nBands)
	prefixCostsNEON(idx, pb, class, nBands, cost, floor, &pairRows, &rangeAdjusts)
}

// rangeMin is rangeMinGo through the NEON kernel.
func rangeMin(hi, lo *[16]uint16, adj *rangeAdjust) int {
	return rangeMinNEON(hi, lo, adj)
}

//go:noescape
func prefixCostsNEON(idx *[288]uint16, pb *[40]int, class *[40]uint8, nBands int, cost *[40][16]uint16, floor *[40]int32, rows *[256][16]uint16, adj *[nMagClasses]rangeAdjust)

//go:noescape
func rangeMinNEON(hi, lo *[16]uint16, adj *rangeAdjust) int
