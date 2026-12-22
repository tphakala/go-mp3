//go:build !noasm

package enc

// pairBound is pairBoundGo, through the AVX2 kernel when the CPU has it.
func pairBound(y *[576]float32, step float32) int {
	if hasAVX2 {
		return pairBoundAVX2(y, step, &pairBoundTables)
	}
	return pairBoundGo(y, step)
}

//go:noescape
func pairBoundAVX2(y *[576]float32, step float32, tab *[4][16]uint8) int
