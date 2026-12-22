//go:build !noasm

package enc

// prefixCosts is prefixCostsGo through the AVX2 kernel when the CPU has it.
func prefixCosts(idx *[288]uint16, pb *[40]int, class *[40]uint8, nBands int, cost *[40][16]uint16, floor *[40]int32) {
	checkPrefixCostLayout(pb, nBands)
	if hasAVX2 {
		prefixCostsAVX2(idx, pb, class, nBands, cost, floor, &pairRows, &rangeAdjusts)
		return
	}
	prefixCostsGo(idx, pb, class, nBands, cost, floor)
}

// rangeMin is rangeMinGo through the AVX2 kernel when the CPU has it.
func rangeMin(hi, lo *[16]uint16, adj *rangeAdjust) int {
	if hasAVX2 {
		return rangeMinAVX2(hi, lo, adj)
	}
	return rangeMinGo(hi, lo, adj)
}

//go:noescape
func prefixCostsAVX2(idx *[288]uint16, pb *[40]int, class *[40]uint8, nBands int, cost *[40][16]uint16, floor *[40]int32, rows *[256][16]uint16, adj *[nMagClasses]rangeAdjust)

//go:noescape
func rangeMinAVX2(hi, lo *[16]uint16, adj *rangeAdjust) int
