//go:build (amd64 || arm64) && !noasm

package dec

// asmKernels reports that this build links the SSE2 or NEON kernels.
const asmKernels = true
