//go:build noasm || (!amd64 && !arm64)

package dec

// asmKernels reports that this build links the SSE2 or NEON kernels.
const asmKernels = false
