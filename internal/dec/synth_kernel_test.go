package dec

import (
	"encoding/binary"
	"math"
	"testing"
)

// finiteFrom maps 4 bytes to a float32 for the parity inputs: NaN and Inf
// become a large finite value of the same sign, so the bit-exact comparison
// never depends on how a NaN payload propagates through an instruction.
func finiteFrom(b []byte) float32 {
	u := binary.LittleEndian.Uint32(b)
	if u&0x7f800000 == 0x7f800000 {
		u = u&0x80000000 | 0x4e800000 // +/- 2^30
	}
	return math.Float32frombits(u)
}

func fillFloats(dst []float32, data []byte) {
	for i := range dst {
		if len(data) < 4 {
			dst[i] = 0
			continue
		}
		dst[i] = finiteFrom(data[:4])
		data = data[4:]
	}
}

// guardWords is the number of sentinel floats on each side of a kernel's
// output buffer: a store that strays past either end shows up as a changed
// sentinel.
const guardWords = 4

// guardPattern is a bit pattern no kernel result equals by accident.
const guardPattern = 0xfeedc0de

// guarded returns a buffer of n floats between two runs of sentinels, and
// the whole backing array for checkGuards.
func guarded(n int) (body, whole []float32) {
	whole = make([]float32, guardWords+n+guardWords)
	for i := range whole {
		whole[i] = math.Float32frombits(guardPattern)
	}
	clear(whole[guardWords : guardWords+n])
	return whole[guardWords : guardWords+n], whole
}

func checkGuards(t *testing.T, name string, whole []float32) {
	t.Helper()
	for i := range guardWords {
		for _, j := range []int{i, len(whole) - 1 - i} {
			if math.Float32bits(whole[j]) != guardPattern {
				t.Fatalf("%s wrote outside its buffer: guard word %d = %08x", name, j, math.Float32bits(whole[j]))
			}
		}
	}
}

func checkSynthLoop(t *testing.T, lins *[synLinsLen]float32) {
	t.Helper()
	gotBuf, gotWhole := guarded(128)
	got := (*[128]float32)(gotBuf)
	var want [128]float32
	synthLoopStereo(lins, got)
	synthLoopStereoGo(lins, &want)
	checkGuards(t, "synthLoopStereo", gotWhole)
	compareBitExact(t, "synthLoopStereo", got[:], want[:])
	gmBuf, gmWhole := guarded(64)
	gm := (*[64]float32)(gmBuf)
	var wm [64]float32
	synthLoopMono(lins, gm)
	synthLoopMonoGo(lins, &wm)
	checkGuards(t, "synthLoopMono", gmWhole)
	compareBitExact(t, "synthLoopMono", gm[:], wm[:])
}

func TestSynthLoopParity(t *testing.T) {
	r := gateRNG(7)
	var lins [synLinsLen]float32
	for range 200 {
		amp := float32(40000)
		if r.next()&1 == 0 {
			amp = 1e-37 // subnormal products
		}
		for i := range lins {
			lins[i] = r.float(amp)
		}
		checkSynthLoop(t, &lins)
	}
	// Signed-zero trap (see signedZeroHistory), in lins coordinates.
	var qmf [15 * 64]float32
	signedZeroHistory(&qmf)
	clear(lins[:])
	copy(lins[:], qmf[:])
	checkSynthLoop(t, &lins)
}

func FuzzSynthLoopParity(f *testing.F) {
	f.Add(make([]byte, 64))
	f.Fuzz(func(t *testing.T, data []byte) {
		var lins [synLinsLen]float32
		fillFloats(lins[:], data)
		checkSynthLoop(t, &lins)
	})
}
