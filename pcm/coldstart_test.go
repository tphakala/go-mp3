package pcm

import (
	"bytes"
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"testing"

	mp3 "github.com/tphakala/go-mp3"
	"github.com/tphakala/go-mp3/internal/tag/tagtest"
	"github.com/tphakala/go-mp3/internal/testsignal"
)

// TestColdStartTagVectorsConformance pins the four minimp3 vectors that hold a
// single frame next to a tag. minimp3 itself (the oracle) decodes none of them,
// since nothing after the frame confirms it; the public decoder's cold-start
// rule does, and must yield the reference's sample count, bit-exact with the
// frame decoded on its own.
func TestColdStartTagVectorsConformance(t *testing.T) {
	requireVectors(t, vectorPaths(t))
	for _, name := range []string{
		"l3-nonstandard-id3v1",
		"l3-nonstandard-apetag",
		"l3-nonstandard-id3v1-apetag",
		"l3-nonstandard-id3v2",
	} {
		t.Run(name, func(t *testing.T) {
			base := filepath.Join("..", "testdata", "vectors", name)
			raw, err := os.ReadFile(base + ".bit")
			if err != nil {
				t.Fatal(err)
			}
			ref, err := os.ReadFile(base + ".pcm")
			if err != nil {
				t.Fatal(err)
			}

			got := decodeAllFloat32ViaFrameAPI(t, raw, 0, 0)
			if len(got) != len(ref)/2 {
				t.Fatalf("decoded %d samples, want %d (the mono S16 reference)", len(got), len(ref)/2)
			}
			_, fi, err := mp3.NewDecoder().DecodeFrame(raw, make([]float32, 1152*2))
			if err != nil || fi.Layer != 3 {
				t.Fatalf("first DecodeFrame: %+v, %v; want a Layer III frame", fi, err)
			}
			alone := decodeAllFloat32ViaFrameAPI(t, raw[fi.FrameOffset:fi.FrameBytes], 0, 0)
			assertF32Equal(t, got, alone, name)
		})
	}
}

// TestColdStartShortStream decodes and seeks short pcm streams that end in a
// trailer: an Info frame and 9 audio frames before an ID3v1 tag, and an Info
// frame and 1 audio frame before zero padding. Neither has enough frames for
// minimp3's confirming chain, so NewDecoder needs the cold-start rule, and a
// seek's first decode after the reseek needs the walked frame handed alone.
func TestColdStartShortStream(t *testing.T) {
	encode := func(t *testing.T, samples int) []byte {
		t.Helper()
		pcmIn := make([]byte, 0, 2*samples)
		for _, v := range testsignal.MultiTone(48000, samples, 0, 0.5) {
			pcmIn = binary.LittleEndian.AppendUint16(pcmIn, uint16(int16(math.Round(v*32767))))
		}
		var buf bytes.Buffer
		if err := EncodeInterleaved(&buf, Config{SampleRate: 48000, Channels: 1, Bitrate: 64000}, pcmIn); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	// offsets walks the frames of b by their headers and returns where each
	// starts; the walk must end exactly at the end of b.
	offsets := func(t *testing.T, b []byte) []int {
		t.Helper()
		var offs []int
		pos := 0
		for pos < len(b) {
			l, ok := frameLength(b[pos:])
			if !ok {
				t.Fatalf("no frame header at %d of %d", pos, len(b))
			}
			offs = append(offs, pos)
			pos += l
		}
		if pos != len(b) {
			t.Fatalf("frame walk ends at %d, want %d", pos, len(b))
		}
		return offs
	}
	decode := func(t *testing.T, b []byte) []byte {
		t.Helper()
		out, _, err := DecodeInterleaved(bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		return out
	}

	tests := []struct {
		name  string
		build func(t *testing.T) (stream, want []byte)
	}{
		{"nine audio frames before ID3v1", func(t *testing.T) ([]byte, []byte) {
			t.Helper()
			enc := encode(t, 9216)
			if n := len(offsets(t, enc)); n != 10 {
				t.Fatalf("precondition: %d frames, want 10 (Info and 9 audio)", n)
			}
			return append(bytes.Clone(enc), tagtest.ID3v1()...), decode(t, enc)
		}},
		{"one audio frame before three stray bytes", func(t *testing.T) ([]byte, []byte) {
			t.Helper()
			enc := encode(t, 1152)
			cut := enc[:offsets(t, enc)[2]] // the Info frame and the first audio frame
			return append(bytes.Clone(cut), 0xFF, 0xFB, 0x90), decode(t, cut)
		}},
		{"one audio frame before zero padding", func(t *testing.T) ([]byte, []byte) {
			t.Helper()
			enc := encode(t, 1152)
			offs := offsets(t, enc)
			if len(offs) != 3 {
				t.Fatalf("precondition: %d frames, want 3 (Info and 2 audio)", len(offs))
			}
			cut := enc[:offs[2]] // the Info frame and the first audio frame
			return append(bytes.Clone(cut), make([]byte, 300)...), decode(t, cut)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stream, want := tt.build(t)
			if len(want) == 0 {
				t.Fatal("precondition: the stream without its trailer decodes to nothing")
			}
			d, err := NewDecoder(bytes.NewReader(stream))
			if err != nil {
				t.Fatalf("NewDecoder: %v", err)
			}
			got, err := readAllFromDecoder(d)
			if err != nil || !bytes.Equal(got, want) {
				t.Fatalf("decode: %d bytes, err %v; want the %d bytes of the stream without its trailer", len(got), err, len(want))
			}

			seeks := []int64{0}
			if len(want)/2 > 1152 {
				seeks = append(seeks, int64(len(want)/4))
			}
			for _, k := range seeks {
				at, err := d.SeekToSample(k)
				if err != nil || at != k {
					t.Fatalf("SeekToSample(%d) = %d, %v; want %d, nil", k, at, err, k)
				}
				got, err := readAllFromDecoder(d)
				if err != nil || !bytes.Equal(got, want[k*2:]) {
					t.Fatalf("after SeekToSample(%d): %d bytes, err %v; want %d bytes", k, len(got), err, len(want[k*2:]))
				}
			}
		})
	}
}
