//go:build noasm

package enc

// quantizeBand is the noasm build's per-band quantizer: the pure-Go reference
// quantizeBandGo. This build links no simd code.
func quantizeBand(dst []int32, src []float64, is float64) {
	quantizeBandGo(dst, src, is)
}
