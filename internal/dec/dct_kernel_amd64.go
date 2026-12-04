//go:build amd64 && !noasm

package dec

// mp3dDctII runs the DCT-II on the SSE2 kernels (the amd64 baseline, so no
// feature check) for the n = 18 columns mp3dSynthGranule always passes: four
// groups of four columns and one of two. Any other n takes the pure-Go
// reference.
func mp3dDctII(grbuf []float32, n int) {
	if n != 18 {
		mp3dDctIIGo(grbuf, n)
		return
	}
	var t [128]float32
	g := (*[576]float32)(grbuf[:576])
	dctII4SSE(&g[0], &t)
	dctII4SSE(&g[4], &t)
	dctII4SSE(&g[8], &t)
	dctII4SSE(&g[12], &t)
	dctII2SSE(&g[16], &t)
}

// dctII4SSE transforms the four columns starting at y (a pointer into the
// 576-float channel buffer) with t as scratch; dctII2SSE transforms two.
//
//go:noescape
func dctII4SSE(y *float32, t *[128]float32)

//go:noescape
func dctII2SSE(y *float32, t *[128]float32)
