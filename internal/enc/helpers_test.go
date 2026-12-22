package enc

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"math"
	"testing"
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

// sha256U16 hashes uint16s as 2-byte little-endian words.
func sha256U16(vs ...uint16) string {
	h := sha256.New()
	var b [2]byte
	for _, v := range vs {
		binary.LittleEndian.PutUint16(b[:], v)
		h.Write(b[:])
	}
	return hex.EncodeToString(h.Sum(nil))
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

// panics reports whether f panics.
func panics(f func()) (p bool) {
	defer func() { p = recover() != nil }()
	f()
	return false
}
