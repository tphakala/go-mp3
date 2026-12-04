//go:build noasm || (!amd64 && !arm64)

package dec

// synthLoopStereo and synthLoopMono run the pure-Go references on the noasm
// build and on architectures without a kernel.
func synthLoopStereo(lins *[synLinsLen]float32, dst *[128]float32) { synthLoopStereoGo(lins, dst) }

func synthLoopMono(lins *[synLinsLen]float32, dst *[64]float32) { synthLoopMonoGo(lins, dst) }
