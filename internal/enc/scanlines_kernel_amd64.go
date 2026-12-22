//go:build !noasm

package enc

// scanLines is scanLinesGo through the AVX2 kernel when the CPU has it.
func scanLines(ix *[576]int32, idx *[288]uint16, s *lineScan) {
	if hasAVX2 {
		scanLinesAVX2(ix, idx, s)
		return
	}
	scanLinesGo(ix, idx, s)
}

//go:noescape
func scanLinesAVX2(ix *[576]int32, idx *[288]uint16, s *lineScan)
