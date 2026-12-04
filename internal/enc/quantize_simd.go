//go:build !noasm

package enc

import "github.com/tphakala/simd/f64"

// quantizeBand is the default build's quantizer: it quantizes one band with
// scale is, the per-band unit the quantCache fills on a miss (quantCache.ensure,
// gaincache.go), the only way the encoder reaches the quantizer. It is a
// one-element f64.QuantizePow34Bands call, which computes exactly
// quantizeBandGo's lines because simd performs the same operations in the same
// order:
//   - the same five separately rounded float64 operations, never fused;
//   - the maxQuant clamp compared in float64 before the int32 conversion;
//   - NaN -> +maxQuant, +-Inf -> +-maxQuant, +-0 -> 0, as in the reference;
//   - the zero skip uses simd's own proven bound in place of quantZeroMax and
//     never changes a result.
//
// TestQuantizeGranuleParity and FuzzQuantizeGranuleParity assemble granules
// from this and compare them with quantizeGranuleGo, the pure-Go reference in
// the tests.
func quantizeBand(dst []int32, src []float64, is float64) {
	widths := [1]int{len(src)}
	scales := [1]float64{is}
	f64.QuantizePow34Bands(dst, src, widths[:], scales[:], quantRounding, maxQuant)
}
