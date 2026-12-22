//go:build noasm || (!amd64 && !arm64)

package enc

// quantizeLines falls back to quantizeLinesGo on the noasm build and on any
// architecture without a kernel.
func quantizeLines(dst []int32, y, sgn []float32, step float32) (unsure bool) {
	return quantizeLinesGo(dst, y, sgn, step)
}
