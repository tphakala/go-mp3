//go:build amd64 && !noasm

package dec

// synthLoopStereo and synthLoopMono run mp3dSynth's window loop on the SSE2
// kernels. SSE2 is part of the amd64 baseline (GOAMD64=v1), so there is no
// feature check.
func synthLoopStereo(lins *[synLinsLen]float32, dst *[128]float32) { synthLoopStereoSSE(lins, dst) }

func synthLoopMono(lins *[synLinsLen]float32, dst *[64]float32) { synthLoopMonoSSE(lins, dst) }

//go:noescape
func synthLoopStereoSSE(lins *[synLinsLen]float32, dst *[128]float32)

//go:noescape
func synthLoopMonoSSE(lins *[synLinsLen]float32, dst *[64]float32)
