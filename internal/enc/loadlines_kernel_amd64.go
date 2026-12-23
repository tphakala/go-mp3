//go:build !noasm

package enc

// loadLines is loadLinesGo through the AVX2 kernel when the CPU has it.
func loadLines(xr *[576]float64, width *[39]int, nBands int, sgn, x34 *[576]float32, top, roots *[40]float32) {
	if !checkLoadLinesLayout(width, nBands) {
		return
	}
	if hasAVX2 {
		loadLinesAVX2(xr, width, nBands, sgn, x34, top, roots)
		return
	}
	loadLinesGo(xr, width, nBands, sgn, x34, top, roots)
}

//go:noescape
func loadLinesAVX2(xr *[576]float64, width *[39]int, nBands int, sgn, x34 *[576]float32, top, roots *[40]float32)
