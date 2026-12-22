//go:build noasm || (!amd64 && !arm64)

package enc

// scanLines falls back to scanLinesGo on the noasm build and on any
// architecture without a kernel.
func scanLines(ix *[576]int32, idx *[288]uint16, s *lineScan) { scanLinesGo(ix, idx, s) }
