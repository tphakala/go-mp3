package dec

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"hash"
	"math"
	"os"
	"path/filepath"
	"testing"
)

// gateRNG is a fixed xorshift64* so the golden inputs never depend on a
// stdlib generator.
type gateRNG uint64

func (r *gateRNG) next() uint64 {
	x := uint64(*r)
	x ^= x >> 12
	x ^= x << 25
	x ^= x >> 27
	*r = gateRNG(x)
	return x * 2685821657736338717
}

// float returns a value in (-amp, amp); about 1 in 8 values is +0 or -0 so
// signed-zero handling in the window steps reaches the hash.
func (r *gateRNG) float(amp float32) float32 {
	v := r.next()
	switch v & 15 {
	case 0:
		return 0
	case 1:
		return float32(math.Copysign(0, -1))
	}
	return (float32(v>>40)/float32(1<<24)*2 - 1) * amp
}

func hashFloats(h hash.Hash, xs []float32) {
	var b [4]byte
	for _, x := range xs {
		binary.LittleEndian.PutUint32(b[:], math.Float32bits(x))
		h.Write(b[:])
	}
}

// synthGolden runs mp3dSynthGranule over a deterministic sequence of
// granules for nch channels and returns sha256 over every pcm output and,
// after each granule, the whole qmfState (stereo) or its even entries (mono,
// the only live ones).
func synthGolden(nch int, seed uint64) string {
	r := gateRNG(seed)
	var qmf [15 * 64]float32
	var grbuf [2 * 576]float32
	var pcm [576 * 2]float32
	var syn [(18 + 15) * 2 * 32]float32
	h := sha256.New()
	for g := range 24 {
		switch {
		case g == 5: // silence after history
			clear(grbuf[:])
		case g == 6: // negative-zero silence
			for i := range grbuf {
				grbuf[i] = float32(math.Copysign(0, -1))
			}
		case g >= 7 && g < 9: // silence with cleared history
			clear(grbuf[:])
			clear(qmf[:])
		case g == 9: // signed-zero trap for S2's operand order
			clear(grbuf[:])
			signedZeroHistory(&qmf)
		default:
			amp := float32(40000)
			if g%3 == 1 {
				amp = 1e-3
			}
			for i := range grbuf {
				grbuf[i] = r.float(amp)
			}
		}
		for i := range pcm {
			pcm[i] = float32(math.NaN())
		}
		mp3dSynthGranule(qmf[:], grbuf[:], 18, nch, pcm[:576*nch], syn[:])
		hashFloats(h, pcm[:576*nch])
		if nch == 2 {
			hashFloats(h, qmf[:])
		} else {
			for i := 0; i < len(qmf); i += 2 {
				hashFloats(h, qmf[i:i+1])
			}
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// signedZeroHistory sets qmf so that, in the first mp3dSynth call of a
// silent granule, lane 0 of iteration i = 14 (window row gWin[0:16]) ends
// at +0 only when S2 computes vy*w1 - vz*w0: after S0 the accumulator is
// -0 (vz = vy = +0, w0 < 0 < w1), step 1 has equal products
// (vy = -31, vz = 208 against w0 = -31, w1 = 208) so the difference is +0
// (a negated S1 difference, or a - (vz*w0 - vy*w1), gives -0 instead), and
// steps 2..7 each add a -0 term, which keeps the sign either way.
func signedZeroHistory(qmf *[15 * 64]float32) {
	nz := float32(math.Copysign(0, -1))
	clear(qmf[:])
	const lane = 4 * 14
	qmf[64*14+lane] = 208 // k=1 vz
	qmf[64*1+lane] = -31  // k=1 vy
	for k := 2; k < 8; k++ {
		qmf[64*(15-k)+lane] = nz // vz: -0 (S1: vz*w0 = -0 with w0 > 0; S2: +0 with w0 < 0)
		if k%2 == 1 {
			qmf[64*k+lane] = nz // S2 vy: vy*w1 = -0 with w1 > 0
		}
	}
}

// TestSynthGranuleGolden pins mp3dSynthGranule bit for bit over 24
// deterministic granules per channel count, carrying qmfState across them;
// the hashes were frozen from the port before its window loop was unrolled
// and must not change with it.
func TestSynthGranuleGolden(t *testing.T) {
	for _, tc := range []struct {
		nch  int
		want string
	}{
		{1, "33ea7ce86dac9a238ad7ca84a97ccbff312b4aaec16a04f9a0bed0dd4ed9a918"},
		{2, "b133962f1f18b57bf5027412400d6b9ea84f1968ae5c4609e78096c5d896bb36"},
	} {
		got := synthGolden(tc.nch, 0x9e3779b97f4a7c15)
		if got != tc.want {
			t.Errorf("nch=%d synth golden = %s, want %s", tc.nch, got, tc.want)
		}
	}
}

// TestDecodeFixturesPCMHash pins the port's float output over every committed
// fixture without oracle dumps, so the default CI test job (amd64 and arm64)
// gates the port against frozen output.
func TestDecodeFixturesPCMHash(t *testing.T) {
	paths, err := filepath.Glob("../../testdata/fixtures/*.mp3")
	if err != nil || len(paths) == 0 {
		t.Fatalf("no fixtures: %v", err)
	}
	h := sha256.New()
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		pcm := decodeAllFrames(NewDecoder(), data, nil)
		ph := sha256.New()
		hashFloats(ph, pcm)
		t.Logf("%s %d %x", filepath.Base(p), len(pcm), ph.Sum(nil))
		h.Write([]byte(filepath.Base(p)))
		hashFloats(h, pcm)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != "3c2d806bb858b9e1d428f5822bf3d6ae912a127ea24215fefb92b44d5da2c8c6" {
		t.Errorf("fixture PCM hash = %s; it changes when a file in testdata/fixtures is added, replaced or renamed, or when the port's output on one changes; re-freeze it only after the oracle and conformance tests, run with MP3_REQUIRE_DUMPS=1 so they cannot skip, agree with the new output", got)
	}
}
