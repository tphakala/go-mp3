//go:build (!amd64 && !arm64) || noasm

package enc

const dispatchedForm = "Go"

// asmAnalysisKernels returns none: this build runs the pure-Go forms.
func asmAnalysisKernels() [][]any { return nil }
