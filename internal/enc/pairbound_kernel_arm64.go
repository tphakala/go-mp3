//go:build !noasm

package enc

// pairBound is pairBoundGo through the NEON kernel.
func pairBound(y *[576]float32, step float32) int {
	return pairBoundNEON(y, step, &pairBoundTables)
}

//go:noescape
func pairBoundNEON(y *[576]float32, step float32, tab *[4][16]uint8) int
