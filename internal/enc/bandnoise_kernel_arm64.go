//go:build !noasm

package enc

// bandNoise is bandNoiseGo, through the NEON kernel when the length is even, as
// every band's is.
func bandNoise(xr []float64, ix []int32, inv float64) float64 {
	if len(xr) > 0 && len(xr)&1 == 0 {
		_ = ix[len(xr)-1]
		return bandNoiseNEON(&xr[0], &ix[0], len(xr), inv, &pow43)
	}
	return bandNoiseGo(xr, ix, inv)
}

//go:noescape
func bandNoiseNEON(xr *float64, ix *int32, n int, inv float64, pow *[maxQuant + 1]float64) float64
