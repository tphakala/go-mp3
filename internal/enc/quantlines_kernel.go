//go:build (amd64 || arm64) && !noasm

package enc

// quantConsts are quantlines.go's constants in the order the quantizeLines and
// pairBound kernels index them.
var quantConsts = [5]float32{quantHi, quantLo, quantTop, quantKeep, roundBase}
