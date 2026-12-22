//go:build !noasm

package enc

// scanLines is scanLinesGo through the NEON kernel.
func scanLines(ix *[576]int32, idx *[288]uint16, s *lineScan) {
	scanLinesNEON(ix, idx, s)
}

//go:noescape
func scanLinesNEON(ix *[576]int32, idx *[288]uint16, s *lineScan)
