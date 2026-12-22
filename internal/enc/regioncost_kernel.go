//go:build (amd64 || arm64) && !noasm

package enc

// checkPrefixCostLayout panics, as the Go reference's bounds checks do, when nBands
// or the last pair boundary is out of range. That the boundaries before it ascend
// from 0, which keeps a kernel inside its arrays too, is up to pairBoundaries.
func checkPrefixCostLayout(pb *[40]int, nBands int) {
	if uint(nBands) >= uint(len(pb)) || uint(pb[nBands]) > 288 {
		panic("enc: prefix cost layout out of range")
	}
}
