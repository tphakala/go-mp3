//go:build noasm || (!amd64 && !arm64)

package enc

// loadLines falls back to loadLinesGo on the noasm build and on any architecture
// without a kernel.
func loadLines(xr *[576]float64, width *[39]int, nBands int, sgn, x34 *[576]float32, top, roots *[40]float32) {
	if checkLoadLinesLayout(width, nBands) {
		loadLinesGo(xr, width, nBands, sgn, x34, top, roots)
	}
}
