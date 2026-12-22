//go:build noasm

package enc

type realFFT = goRealFFT

func newRealFFT(n int) *realFFT { return newGoRealFFT(n) }
