package dec

import (
	"testing"

	"github.com/tphakala/go-mp3/internal/bits"
)

// TestHufReaderPeekMatchesBits: every peek equals bits.Reader.Bits at the
// same position (real bits when the window ends at or before the limit, 0 when
// it ends past it), including windows in the last bytes of the buffer.
func TestHufReaderPeekMatchesBits(t *testing.T) {
	r := gateRNG(3)
	for size := 1; size <= 20; size++ {
		buf := make([]byte, size)
		for i := range buf {
			buf[i] = byte(r.next())
		}
		for _, limit := range []int{8 * size, 8*size - 1, 8*size - 5, 3} {
			if limit < 0 {
				continue
			}
			for pos := 0; pos <= 8*size+8; pos++ {
				for _, skip := range []int{0, 4} {
					for n := 0; n <= 24; n++ {
						ref := bits.NewReaderBits(buf, pos+skip, limit)
						want := ref.Bits(n)
						src := bits.NewReaderBits(buf, pos, limit)
						h := newHufReader(&src)
						if got := h.peekAt(skip, n); got != want {
							t.Fatalf("size %d limit %d pos %d skip %d n %d: got %#x want %#x", size, limit, pos, skip, n, got, want)
						}
					}
				}
			}
		}
	}
}
