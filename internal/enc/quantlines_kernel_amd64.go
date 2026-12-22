//go:build !noasm

package enc

// quantizeLines is quantizeLinesGo, through the AVX2 kernel when the CPU
// has it and the length is even, as every band's is.
func quantizeLines(dst []int32, y, sgn []float32, step float32) (unsure bool) {
	if hasAVX2 && len(dst) > 0 && len(dst)&1 == 0 {
		_, _ = y[len(dst)-1], sgn[len(dst)-1]
		return quantLinesAVX2(&dst[0], &y[0], &sgn[0], len(dst), step)
	}
	return quantizeLinesGo(dst, y, sgn, step)
}

//go:noescape
func quantLinesAVX2(dst *int32, y, sgn *float32, n int, step float32) (unsure bool)
