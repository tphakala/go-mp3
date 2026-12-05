package dec

import (
	"bytes"
	"testing"

	"github.com/tphakala/go-mp3/internal/bits"
)

// TestHufReaderPeekZerosPastLimit: every peek returns the real bits before the
// limit and zeros for any part of the window at or past it, for byte-aligned,
// unaligned and short limits, windows in the last bytes of the buffer and a
// position far past the limit, and never modifies the caller's buffer.
func TestHufReaderPeekZerosPastLimit(t *testing.T) {
	peekRef := func(buf []byte, limit, p, n int) uint32 {
		var v uint32
		for q := p; q < p+n; q++ {
			v <<= 1
			if q < limit {
				v |= uint32(buf[q>>3] >> (7 - q&7) & 1)
			}
		}
		return v
	}
	r := gateRNG(3)
	for size := 0; size <= 20; size++ {
		buf := make([]byte, size)
		for i := range buf {
			buf[i] = byte(r.next())
		}
		orig := bytes.Clone(buf)
		for _, limit := range []int{8 * size, 8*size - 1, 8*size - 5, 8*size - 8, 3, 0} {
			// NewReaderBits clamps a limit past the buffer, and production never
			// builds a negative one.
			if limit < 0 || limit > 8*size {
				continue
			}
			positions := make([]int, 0, 8*size+10)
			for pos := 0; pos <= 8*size+8; pos++ {
				positions = append(positions, pos)
			}
			positions = append(positions, 8*size+1000)
			for _, pos := range positions {
				for _, skip := range []int{0, 4} {
					for n := 0; n <= 24; n++ {
						src := bits.NewReaderBits(buf, pos, limit)
						h := newHufReader(&src)
						if got, want := h.peekAt(skip, n), peekRef(buf, limit, pos+skip, n); got != want {
							t.Fatalf("size %d limit %d pos %d skip %d n %d: got %#x want %#x", size, limit, pos, skip, n, got, want)
						}
					}
				}
			}
			if !bytes.Equal(buf, orig) {
				t.Fatalf("size %d limit %d: newHufReader modified the caller's buffer", size, limit)
			}
		}
	}
}
