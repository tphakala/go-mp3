//go:build (amd64 || arm64) && !noasm

package enc

// checkPrefixCostLayout panics, as the Go reference's bounds checks do, on a
// layout that would take a kernel out of its arrays.
func checkPrefixCostLayout(pb *[40]int, nBands int) {
	if uint(nBands) >= uint(len(pb)) || pb[nBands] > 288 {
		panic("enc: prefix cost layout out of range")
	}
}
