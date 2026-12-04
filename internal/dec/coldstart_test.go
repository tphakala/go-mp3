package dec

import "testing"

// TestColdStartCut pins ColdStartCut's boundary: only a valid, non-free-format
// Layer III header whose frame is longer than the data counts as cut short.
func TestColdStartCut(t *testing.T) {
	// MPEG-1 Layer III, 128 kbps, 44.1 kHz, no padding: 417 bytes.
	const frame = 417
	withHeader := func(h [4]byte, n int) []byte {
		b := make([]byte, n)
		copy(b, h[:])
		return b
	}
	l3 := [4]byte{0xFF, 0xFB, 0x90, 0x64}
	l3Padded := [4]byte{0xFF, 0xFB, 0x92, 0x64}
	freeFormat := [4]byte{0xFF, 0xFB, 0x00, 0x64}
	layer2 := [4]byte{0xFF, 0xFD, 0x90, 0x64}
	badBitrate := [4]byte{0xFF, 0xFB, 0xF0, 0x64}

	tests := []struct {
		name string
		in   []byte
		want bool
	}{
		{"header only", withHeader(l3, 4), true},
		{"one byte short", withHeader(l3, frame-1), true},
		{"exact fill", withHeader(l3, frame), false},
		{"longer than the frame", withHeader(l3, frame+1), false},
		{"padding byte makes it one byte longer", withHeader(l3Padded, frame), true},
		{"fewer than 4 bytes", []byte{0xFF, 0xFB, 0x90}, false},
		{"empty", nil, false},
		{"free format", withHeader(freeFormat, 100), false},
		{"Layer II", withHeader(layer2, 100), false},
		{"invalid bitrate", withHeader(badBitrate, 100), false},
		{"not a header", make([]byte, 100), false},
	}
	for _, tt := range tests {
		if got := ColdStartCut(tt.in); got != tt.want {
			t.Errorf("%s: ColdStartCut = %v, want %v", tt.name, got, tt.want)
		}
	}
}
