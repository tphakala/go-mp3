//go:build noasm || (!amd64 && !arm64)

package enc

// pairBound falls back to pairBoundGo on the noasm build and on any
// architecture without a kernel.
func pairBound(y *[576]float32, step float32) int { return pairBoundGo(y, step) }
