//go:build !noasm

package enc

// loadLines is loadLinesGo through the NEON kernel.
func loadLines(xr *[576]float64, width *[39]int, nBands int, sgn, x34 *[576]float32, top, roots *[40]float32) {
	if !checkLoadLinesLayout(width, nBands) {
		return
	}
	loadLinesNEON(xr, width, nBands, sgn, x34, top, roots)
}

//go:noescape
func loadLinesNEON(xr *[576]float64, width *[39]int, nBands int, sgn, x34 *[576]float32, top, roots *[40]float32)
