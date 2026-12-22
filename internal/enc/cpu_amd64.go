//go:build !noasm

package enc

import "github.com/tphakala/simd/cpu"

// hasAVX2 selects the AVX2 kernels. simd's check also honours SIMD_DISABLE and
// stays off on NetBSD, where a signal can lose the upper halves of the YMM
// registers.
var hasAVX2 = cpu.X86.AVX2
