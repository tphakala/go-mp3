//go:build !noasm

package enc

// bandNoise is bandNoiseGo, through the AVX2 kernel when the CPU has it and the
// length is even, as every band's is.
func bandNoise(xr []float64, ix []int32, inv float64) float64 {
	if hasAVX2 && len(xr) > 0 && len(xr)&1 == 0 {
		_ = ix[len(xr)-1]
		return bandNoiseAVX2(&xr[0], &ix[0], len(xr), inv, &pow43)
	}
	return bandNoiseGo(xr, ix, inv)
}

//go:noescape
func bandNoiseAVX2(xr *float64, ix *int32, n int, inv float64, pow *[maxQuant + 1]float64) float64
