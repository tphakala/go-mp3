package dec

import "testing"

func benchSynth(b *testing.B, nch int) {
	b.Helper()
	r := gateRNG(1)
	var qmf [15 * 64]float32
	var src, grbuf [2 * 576]float32
	var pcm [576 * 2]float32
	var syn [(18 + 15) * 2 * 32]float32
	for i := range src {
		src[i] = r.float(30000)
	}
	b.ReportAllocs()
	for b.Loop() {
		copy(grbuf[:], src[:])
		mp3dSynthGranule(qmf[:], grbuf[:], 18, nch, pcm[:576*nch], syn[:])
	}
}

func BenchmarkSynthGranuleMono(b *testing.B)   { benchSynth(b, 1) }
func BenchmarkSynthGranuleStereo(b *testing.B) { benchSynth(b, 2) }

func BenchmarkDctII(b *testing.B) {
	r := gateRNG(2)
	var src, grbuf [576]float32
	for i := range src {
		src[i] = r.float(30000)
	}
	for b.Loop() {
		copy(grbuf[:], src[:])
		mp3dDctII(grbuf[:], 18)
	}
}
