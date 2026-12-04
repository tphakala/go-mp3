package enc

import (
	"testing"
	"unsafe"
)

// psyFFTAlign is the boundary every psychoacoustic model's FFT buffers sit on
// inside an Encoder from New. On arm64 the butterfly stages run about 1.75x
// slower when the buffers sit 8 bytes off a 16-byte boundary; the effect on
// amd64 was not measured, and 64 also keeps 32-byte vector loads inside one
// cache line.
const psyFFTAlign = 64

// TestPsyFFTBufferAlignment pins the layout that puts the FFT buffers on a
// psyFFTAlign boundary. Go aligns a float64 array to 8 bytes only, so the
// layout does it: Encoder.psy at offset 0, the buffers first in PsyModel, and
// PsyModel padded to a multiple of psyFFTAlign. The base address of the
// Encoder comes from the allocator, which gives an object this large pages of
// its own; that is a property of the Go runtime, not of the language, so the
// test also checks the real addresses in an Encoder from New.
func TestPsyFFTBufferAlignment(t *testing.T) {
	if unsafe.Sizeof(uintptr(0)) != 8 {
		t.Skip("the PsyModel padding assumes 8-byte pointer and int fields")
	}
	var e Encoder
	var p PsyModel
	for _, c := range []struct {
		name string
		v    uintptr
	}{
		{"offset of Encoder.psy", unsafe.Offsetof(e.psy)},
		{"size of PsyModel (fix the padding at its end)", unsafe.Sizeof(p)},
		{"offset of PsyModel.fftRe", unsafe.Offsetof(p.fftRe)},
		{"offset of PsyModel.fftIm", unsafe.Offsetof(p.fftIm)},
		{"offset of PsyModel.fftReS", unsafe.Offsetof(p.fftReS)},
		{"offset of PsyModel.fftImS", unsafe.Offsetof(p.fftImS)},
	} {
		if c.v%psyFFTAlign != 0 {
			t.Errorf("%s = %d, not a multiple of %d", c.name, c.v, psyFFTAlign)
		}
	}

	enc, err := New(Config{SampleRate: 48000, Channels: 2, BitrateKbps: 128})
	if err != nil {
		t.Fatal(err)
	}
	for i := range enc.psy {
		m := &enc.psy[i]
		for _, b := range []struct {
			name string
			addr uintptr
		}{
			{"fftRe", uintptr(unsafe.Pointer(&m.fftRe))},
			{"fftIm", uintptr(unsafe.Pointer(&m.fftIm))},
			{"fftReS", uintptr(unsafe.Pointer(&m.fftReS))},
			{"fftImS", uintptr(unsafe.Pointer(&m.fftImS))},
		} {
			if b.addr%psyFFTAlign != 0 {
				t.Errorf("psy[%d].%s at address %% %d = %d", i, b.name, psyFFTAlign, b.addr%psyFFTAlign)
			}
		}
	}
}
