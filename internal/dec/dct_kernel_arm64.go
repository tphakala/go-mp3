//go:build arm64 && !noasm

package dec

// mp3dDctII runs the DCT-II on the NEON kernels for the n = 18 columns
// mp3dSynthGranule always passes: four groups of four columns and one of two.
// Any other n takes the pure-Go reference.
func mp3dDctII(grbuf []float32, n int) {
	if n != 18 {
		mp3dDctIIGo(grbuf, n)
		return
	}
	var t [128]float32
	g := (*[576]float32)(grbuf[:576])
	dctII4NEON(&g[0], &t)
	dctII4NEON(&g[4], &t)
	dctII4NEON(&g[8], &t)
	dctII4NEON(&g[12], &t)
	dctII2NEON(&g[16], &t)
}

// dctII4NEON transforms the four columns starting at y (a pointer into the
// 576-float channel buffer) with t as scratch; dctII2NEON transforms two.
//
//go:noescape
func dctII4NEON(y *float32, t *[128]float32)

//go:noescape
func dctII2NEON(y *float32, t *[128]float32)
