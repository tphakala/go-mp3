//go:build !noasm

package enc

import "github.com/tphakala/simd/f32"

// realFFT is the real Fourier transform of the psychoacoustic model's windows.
// It holds scratch, so one of them must not run two transforms at a time.
type realFFT = f32.RealFFT

// newRealFFT returns the transform of n samples, 1024 or 256.
func newRealFFT(n int) *realFFT {
	t, err := f32.NewRealFFT(n)
	if err != nil {
		panic(err) // both lengths are ones it takes
	}
	return t
}
