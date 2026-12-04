//go:build arm64 && !noasm

package dec

// synthLoopStereo and synthLoopMono run mp3dSynth's window loop on the NEON
// kernels (NEON is part of the arm64 baseline, so there is no feature check).
func synthLoopStereo(lins *[synLinsLen]float32, dst *[128]float32) { synthLoopStereoNEON(lins, dst) }

func synthLoopMono(lins *[synLinsLen]float32, dst *[64]float32) { synthLoopMonoNEON(lins, dst) }

//go:noescape
func synthLoopStereoNEON(lins *[synLinsLen]float32, dst *[128]float32)

//go:noescape
func synthLoopMonoNEON(lins *[synLinsLen]float32, dst *[64]float32)
