//go:build noasm || (!amd64 && !arm64)

package enc

// prefixCosts and rangeMin fall back to the Go references on the noasm build
// and on any architecture without a kernel.

func prefixCosts(idx *[288]uint16, pb *[40]int, class *[40]uint8, nBands int, cost *[40][16]uint16, floor *[40]int32) {
	prefixCostsGo(idx, pb, class, nBands, cost, floor)
}

func rangeMin(hi, lo *[16]uint16, adj *rangeAdjust) int { return rangeMinGo(hi, lo, adj) }
