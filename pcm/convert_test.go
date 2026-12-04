package pcm

import (
	"encoding/binary"
	"testing"
)

func TestPackS16LE(t *testing.T) {
	cases := []struct {
		name string
		in   float32
		want int16
	}{
		{"zero", 0.0, 0},
		{"positive full scale clamps", 1.0, 32767},
		{"negative full scale", -1.0, -32768},
		{"half positive", 0.5, 16384},
		{"rounds toward the ceiling but stays in range", 32767.4 / 32768, 32767},
		{"below the floor clamps", -32768.6 / 32768, -32768},
		{"half a step rounds up to one", 0.5 / 32768, 1},
		{"minus half a step rounds down to minus one", -0.5 / 32768, -1},
		{"ceiling plus a half rounds to the ceiling", 32767.5 / 32768, 32767},
		{"floor minus a half rounds to the floor", -32768.5 / 32768, -32768},
	}

	dst := make([]byte, 2)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			packS16LE(dst, []float32{tc.in})
			if got := int16(binary.LittleEndian.Uint16(dst)); got != tc.want {
				t.Errorf("packS16LE(%v) = %d, want %d", tc.in, got, tc.want)
			}
		})
	}
}

// TestPackS16LERoundHalfAwayFromZero pins the rounding mode: exactly
// .5 rounds away from zero in both directions, not to-even.
func TestPackS16LERoundHalfAwayFromZero(t *testing.T) {
	src := []float32{2.5 / 32768, -2.5 / 32768}
	want := []int16{3, -3}
	dst := make([]byte, 2*len(src))
	packS16LE(dst, src)
	for i := range want {
		if got := int16(binary.LittleEndian.Uint16(dst[2*i:])); got != want[i] {
			t.Errorf("packS16LE[%d] = %d, want %d", i, got, want[i])
		}
	}
}

func TestS16Float32ConversionRoundTripIdentity(t *testing.T) {
	// deinterleaveS16 (encode direction) composed with packS16LE (decode
	// direction) must be the identity on every representable int16, proving the
	// two scales are exact inverses independent of the MP3 codec.
	src := make([]byte, 65536*2)
	for i := range 65536 {
		binary.LittleEndian.PutUint16(src[i*2:], uint16(int16(i-32768)))
	}
	planar := make([][]float32, 1)
	planar[0] = make([]float32, 65536)
	deinterleaveS16(planar, src, 65536, 1)

	got := make([]byte, 65536*2)
	packS16LE(got, planar[0])
	for i := range 65536 {
		want := int16(i - 32768)
		if v := int16(binary.LittleEndian.Uint16(got[2*i:])); v != want {
			t.Fatalf("round trip mismatch at %d: got %d want %d", i, v, want)
		}
	}
}
