package pcm

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"testing/iotest"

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
// trailer: an Info frame and 9 audio frames before an ID3v1 tag, an Info frame
// and 1 audio frame before stray bytes or zero padding, and a single audio
// frame before zero padding. None has enough frames for minimp3's confirming
// chain, so NewDecoder needs the cold-start rule, and a seek's first decode
// after the reseek needs the walked frame handed alone.
func TestColdStartShortStream(t *testing.T) {
	encode := func(t *testing.T, samples int, omitGaplessTag bool) []byte {
		t.Helper()
		pcmIn := make([]byte, 0, 2*samples)
		for _, v := range testsignal.MultiTone(48000, samples, 0, 0.5) {
			pcmIn = binary.LittleEndian.AppendUint16(pcmIn, uint16(int16(math.Round(v*32767))))
		}
		var buf bytes.Buffer
		cfg := Config{SampleRate: 48000, Channels: 1, Bitrate: 64000, OmitGaplessTag: omitGaplessTag}
		if err := EncodeInterleaved(&buf, cfg, pcmIn); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}

	tests := []struct {
		name  string
		build func(t *testing.T) (stream, want []byte)
	}{
		{"nine audio frames before ID3v1", func(t *testing.T) ([]byte, []byte) {
			t.Helper()
			enc := encode(t, 9216, false)
			if n := len(frameOffsets(t, enc)); n != 10 {
				t.Fatalf("precondition: %d frames, want 10 (Info and 9 audio)", n)
			}
			return append(bytes.Clone(enc), tagtest.ID3v1()...), decodeBytes(t, enc)
		}},
		{"one audio frame before three stray bytes", func(t *testing.T) ([]byte, []byte) {
			t.Helper()
			enc := encode(t, 1152, false)
			cut := enc[:frameOffsets(t, enc)[2]] // the Info frame and the first audio frame
			return append(bytes.Clone(cut), 0xFF, 0xFB, 0x90), decodeBytes(t, cut)
		}},
		{"one audio frame before zero padding", func(t *testing.T) ([]byte, []byte) {
			t.Helper()
			enc := encode(t, 1152, false)
			offs := frameOffsets(t, enc)
			if len(offs) != 3 {
				t.Fatalf("precondition: %d frames, want 3 (Info and 2 audio)", len(offs))
			}
			cut := enc[:offs[2]] // the Info frame and the first audio frame
			return append(bytes.Clone(cut), make([]byte, 300)...), decodeBytes(t, cut)
		}},
		{"one audio frame without an Info frame before zero padding", func(t *testing.T) ([]byte, []byte) {
			t.Helper()
			enc := encode(t, 1152, true)
			offs := frameOffsets(t, enc)
			if len(offs) != 2 {
				t.Fatalf("precondition: %d frames, want 2 audio frames", len(offs))
			}
			first := enc[:offs[1]]
			return append(bytes.Clone(first), make([]byte, 300)...), decodeBytes(t, first)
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

// frameOffsets walks the frames of b by their headers and returns where each
// starts; the walk must end exactly at the end of b.
func frameOffsets(t *testing.T, b []byte) []int {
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

// decodeBytes decodes b with DecodeInterleaved and fails the test on error.
func decodeBytes(t *testing.T, b []byte) []byte {
	t.Helper()
	out, _, err := DecodeInterleaved(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// TestColdStartConcatenated decodes short streams back to back through pcm,
// whose 16 KiB first window and narrower steady windows cut the input at
// arbitrary places. Every short stream must decode as it does alone, wherever
// a window boundary falls. The streams carry no Info frame, so gapless
// trimming does not enter.
func TestColdStartConcatenated(t *testing.T) {
	sine := plainCBRFrames(t, sine44s128)
	sineOffs := frameOffsets(t, sine)
	longer := plainCBRFrames(t, fixturesDir+"/sine44s_320.mp3")
	clip := slices.Concat(sine[:sineOffs[3]], tagtest.ID3v1())
	s32 := readFixture(t, sine44s32)
	s32Frame := s32[:frameOffsets(t, s32)[1]]

	t.Run("80 short streams", func(t *testing.T) {
		alone := decodeBytes(t, clip)
		if len(alone) == 0 {
			t.Fatal("precondition: the short stream alone decodes to nothing")
		}
		if got := decodeBytes(t, slices.Repeat(clip, 80)); !bytes.Equal(got, bytes.Repeat(alone, 80)) {
			t.Fatalf("decoded %d bytes, want 80 copies of the %d bytes one stream decodes to", len(got), len(alone))
		}
	})
	// After the long stream pcm reads in windows narrower than the tag, so the
	// call at the tag misses and is retried with a wider window that starts at
	// the tag (5000), or, past the 16 KiB window, with windows that begin inside
	// the tag body and reach its declared end (30000, and 100000 after several
	// discards).
	for _, size := range []int{5000, 30000, 100000} {
		t.Run(fmt.Sprintf("short stream after a tag of %d bytes", size), func(t *testing.T) {
			tagged := slices.Concat(tagtest.ID3v2(size, false), clip)
			want := slices.Concat(decodeBytes(t, sine), decodeBytes(t, tagged), decodeBytes(t, longer))
			stream := slices.Concat(sine, tagged, longer)
			if got := decodeBytes(t, stream); !bytes.Equal(got, want) {
				t.Fatalf("decoded %d bytes, want the %d bytes of the parts decoded alone", len(got), len(want))
			}
			// The windows fill to the same bytes whatever size the source
			// hands them out in.
			trickled, _, err := DecodeInterleaved(iotest.OneByteReader(bytes.NewReader(stream)))
			if err != nil || !bytes.Equal(trickled, want) {
				t.Fatalf("one-byte source decoded %d bytes, err %v; want the %d bytes of the parts decoded alone", len(trickled), err, len(want))
			}
		})
	}
	t.Run("tag that overstates its size keeps the audio inside it", func(t *testing.T) {
		// The tag declares 30000 bytes but only 10+29500 are there, and the
		// longer stream starts where the tag ends. The search finds it before the
		// declared end, so the decode must not restart at that end and drop the
		// audio inside the tag's declared span.
		want := decodeBytes(t, slices.Concat(sine, tagtest.ID3v2(29500, false), longer))
		got := decodeBytes(t, slices.Concat(sine, tagtest.ID3v2(30000, false)[:10], tagtest.Filler(29500), longer))
		if !bytes.Equal(got, want) {
			t.Fatalf("decoded %d bytes, want %d: the audio inside the overstated tag was dropped", len(got), len(want))
		}
	})
	t.Run("single frame at a discard boundary in junk", func(t *testing.T) {
		// pcm keeps only the last bytes of a window of junk, so the next
		// window starts at an arbitrary position: here, the frame. A single
		// frame that ends in junk is not taken there.
		want := decodeBytes(t, sine)
		got := decodeBytes(t, slices.Concat(sine, tagtest.Filler(13500), s32Frame, tagtest.Filler(20000)))
		if !bytes.Equal(got, want) {
			t.Fatalf("decoded %d bytes, want the %d bytes of the long stream alone", len(got), len(want))
		}
	})
}
