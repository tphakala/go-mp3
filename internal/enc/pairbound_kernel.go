//go:build (amd64 || arm64) && !noasm

package enc

// pairBoundTables are the four shuffle tables in the order the kernels load them.
var pairBoundTables = [4][16]uint8{pairSmall, pairExtra, pairEscLo, pairEscHi}
