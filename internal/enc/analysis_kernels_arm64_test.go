//go:build arm64 && !noasm

package enc

const dispatchedForm = "NEON"

func asmAnalysisKernels() [][]any {
	return [][]any{{fbFoldNEON, fbDCTNEON, mdctLongNEON, mdctShortNEON, aliasOutNEON}}
}
