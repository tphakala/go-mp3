//go:build amd64 && !noasm

package enc

import "github.com/tphakala/simd/cpu"

// dispatchedForm is the form the dispatchers must reach: AVX2 where the CPU has
// it and SIMD_DISABLE does not mask it.
var dispatchedForm = map[bool]string{true: "AVX2", false: "SSE2"}[cpu.X86.AVX2]

// asmAnalysisKernels returns the assembly forms this machine can run. The SSE2
// ones are called directly, because the dispatchers never reach them on a CPU
// with AVX2.
func asmAnalysisKernels() [][]any {
	forms := [][]any{{fbFoldSSE2, fbDCTSSE2, mdctLongSSE2, mdctShortSSE2, aliasOutSSE2,
		psyMidSideSSE2, psyUnpredictSSE2, psyThresholdSSE2, psyEntropySSE2,
		psyMidSideShortSSE2, psyEnergyShortSSE2, psyThresholdShortSSE2, psyEntropyShortSSE2}}
	if hasAVX2 {
		forms = append(forms, []any{fbFoldAVX2, fbDCTAVX2, mdctLongAVX2, mdctShortAVX2, aliasOutAVX2,
			psyMidSideAVX2, psyUnpredictAVX2, psyThresholdAVX2, psyEntropyAVX2,
			psyMidSideShortAVX2, psyEnergyShortAVX2, psyThresholdShortAVX2, psyEntropyShortAVX2})
	}
	return forms
}
