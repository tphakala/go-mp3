//go:build noasm || (!amd64 && !arm64)

package dec

// mp3dDctII runs the pure-Go reference on the noasm build and on
// architectures without a kernel.
func mp3dDctII(grbuf []float32, n int) { mp3dDctIIGo(grbuf, n) }
