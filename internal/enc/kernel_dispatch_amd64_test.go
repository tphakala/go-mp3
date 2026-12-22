//go:build !noasm

package enc

import (
	"os"
	"testing"

	"github.com/tphakala/simd/cpu"
)

// TestKernelDispatch requires hasAVX2, which every AVX2 dispatcher tests, to
// follow simd's feature check, which is false on NetBSD and under SIMD_DISABLE.
// The parity and golden tests cannot tell: the kernels and their references give
// the same bits.
func TestKernelDispatch(t *testing.T) {
	if hasAVX2 != cpu.X86.AVX2 {
		t.Errorf("hasAVX2 = %v, simd's check says %v", hasAVX2, cpu.X86.AVX2)
	}
	if hasAVX2 && os.Getenv("SIMD_DISABLE") == "all" {
		t.Error("the AVX2 kernels are on under SIMD_DISABLE=all")
	}
}
