//go:build noasm || (!amd64 && !arm64)

package enc

// bandNoise falls back to bandNoiseGo on the noasm build and on any
// architecture without a kernel.
func bandNoise(xr []float64, ix []int32, inv float64) float64 { return bandNoiseGo(xr, ix, inv) }
