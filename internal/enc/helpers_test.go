package enc

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"math"
	"testing"

	"github.com/tphakala/go-mp3/internal/testsignal"
)

// sha256Float64s hashes each float64 in vs, in order, as its IEEE-754 bit
// pattern encoded as an 8-byte little-endian word, and returns the hex
// digest.
func sha256Float64s(vs ...float64) string {
	h := sha256.New()
	var buf8 [8]byte
	for _, v := range vs {
		binary.LittleEndian.PutUint64(buf8[:], math.Float64bits(v))
		h.Write(buf8[:])
	}
	return hex.EncodeToString(h.Sum(nil))
}

// frontParitySample draws one input value in (-scale, scale) and plants
// special values at fixed spacings of i: signed zeros, subnormals and a
// large magnitude.
func frontParitySample(seed *uint64, i int, scale float64) float64 {
	v := testsignal.LCGSigned(seed) * scale
	switch i % 97 {
	case 3:
		v = math.Copysign(0, -1)
	case 5:
		v = 0
	case 23:
		v = math.Copysign(5e-324, v)
	case 29:
		v = math.Copysign(1e-310, v)
	case 31:
		v = math.Copysign(1e150, v)
	}
	return v
}

// sameFloatBits reports whether got and want are the same float64 bit for
// bit, or both NaN. A NaN's sign and payload are not compared: simd leaves
// them unspecified, and no encoder code reads them.
func sameFloatBits(got, want float64) bool {
	return math.Float64bits(got) == math.Float64bits(want) || (math.IsNaN(got) && math.IsNaN(want))
}

// requireSNR fails unless got matches want within minDB decibels of
// signal-to-error ratio.
func requireSNR(t *testing.T, name string, got, want []float64, minDB float64) {
	t.Helper()
	var signal, noise float64
	for i, w := range want {
		signal += float64(w * w)
		d := got[i] - w
		noise += float64(d * d)
	}
	db := 10 * math.Log10(signal/noise)
	t.Logf("%s: %.1f dB", name, db)
	if !(db >= minDB) {
		t.Errorf("%s: signal-to-error ratio %.1f dB, want at least %.0f", name, db, minDB)
	}
}
