package enc

// checkLoadLinesLayout panics in every build on a layout the kernels cannot walk: one wider
// than a spectrum, or one with an odd or a negative width. It returns false when there is no
// band to load.
func checkLoadLinesLayout(width *[39]int, nBands int) bool {
	left := 576
	for _, w := range width[:nBands] {
		if w < 0 || w&1 != 0 {
			panic("enc: loadLines: a band of an odd or a negative width")
		}
		if w > left {
			panic("enc: loadLines: the bands are wider than a spectrum")
		}
		left -= w
	}
	return nBands > 0
}
