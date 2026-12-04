package tag_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"strings"
	"testing"

	"github.com/tphakala/go-mp3/internal/tag"
	"github.com/tphakala/go-mp3/internal/tag/tagtest"
)

// with returns a copy of b with f applied, so table rows can mutate a
// builder's output without touching another row's input.
func with(b []byte, f func([]byte)) []byte {
	c := bytes.Clone(b)
	f(c)
	return c
}

// apeBlock returns a 32-byte APEv2 header or footer block with the given
// version, size and flags, so the block checks can be driven one field at a
// time.
func apeBlock(version, size, flags uint32) []byte {
	b := []byte("APETAGEX")
	b = binary.LittleEndian.AppendUint32(b, version)
	b = binary.LittleEndian.AppendUint32(b, size)
	b = binary.LittleEndian.AppendUint32(b, 1)
	b = binary.LittleEndian.AppendUint32(b, flags)
	return append(b, make([]byte, 8)...)
}

func TestAt(t *testing.T) {
	const headerBlock = 1<<31 | 1<<29
	lyrics3v2 := tagtest.Lyrics3v2(5)
	bigLyrics3v2 := tagtest.Lyrics3v2(150 << 10)
	ape := tagtest.APEv2(10, true)
	v1 := tagtest.Lyrics3v1()
	frame := append([]byte{0xFF, 0xFB, 0x90, 0x00}, make([]byte, 100)...)

	tests := []struct {
		name string
		in   []byte
		kind tag.Kind
		size int64
	}{
		{"id3v1", tagtest.ID3v1(), tag.ID3v1, 128},
		{"id3v1 magic alone", []byte("TAG"), tag.ID3v1, 128},
		{"id3v2", tagtest.ID3v2(100, false), tag.ID3v2, 110},
		{"id3v2 with footer", tagtest.ID3v2(100, true), tag.ID3v2, 120},
		{"id3v2 major 1", with(tagtest.ID3v2(100, false), func(b []byte) { b[3] = 1 }), tag.None, 0},
		{"id3v2 major 5", with(tagtest.ID3v2(100, false), func(b []byte) { b[3] = 5 }), tag.None, 0},
		{"id3v2 revision 0xFF", with(tagtest.ID3v2(100, false), func(b []byte) { b[4] = 0xFF }), tag.None, 0},
		{"id3v2 size byte 0x80", with(tagtest.ID3v2(100, false), func(b []byte) { b[7] = 0x80 }), tag.None, 0},
		{"id3v2 header cut to 9", tagtest.ID3v2(100, false)[:9], tag.None, 0},
		{"apev2 header", ape, tag.APEv2, int64(len(ape))},
		{"apev2 footer-only tag", tagtest.APEv2(10, false), tag.None, 0},
		{"apev2 footer block", apeBlock(2000, 64, 1<<31), tag.None, 0},
		{"apev2 version 1000", apeBlock(1000, 64, headerBlock), tag.None, 0},
		// A header's size counts the items and the footer, not the header, so a
		// tag without a footer may declare fewer than 32 bytes.
		{"apev2 header-only size 31", apeBlock(2000, 31, headerBlock), tag.APEv2, 32 + 31},
		{"apev2 header-only size 0", apeBlock(2000, 0, headerBlock), tag.APEv2, 32},
		{"apev2 size 0xFFFFFFFF", apeBlock(2000, 0xFFFFFFFF, headerBlock), tag.APEv2, 32 + 4294967295},
		{"apev2 header cut to 31", ape[:31], tag.None, 0},
		{"lyrics3v2", lyrics3v2, tag.Lyrics3, int64(len(lyrics3v2))},
		{"lyrics3v2 150 KiB", bigLyrics3v2, tag.Lyrics3, int64(len(bigLyrics3v2))},
		{"lyrics3v2 bad size", with(lyrics3v2, func(b []byte) { b[len(b)-10]++ }), tag.Lyrics3, 0},
		{"lyrics3v2 non-digit size", with(lyrics3v2, func(b []byte) { b[len(b)-10] = 'x' }), tag.Lyrics3, 0},
		// Field text may hold "LYRICS200"; the end marker is the one whose
		// six preceding digits give their own offset.
		{"lyrics3v2 with LYRICS200 in a field", []byte("LYRICSBEGIN" + "LYR00009" + "LYRICS200" + "000028" + "LYRICS200"), tag.Lyrics3, 43},
		{"lyrics3v1", v1, tag.Lyrics3, int64(len(v1))},
		{"lyrics3 begin without end", append([]byte("LYRICSBEGIN"), tagtest.Filler(100)...), tag.Lyrics3, 0},
		{"frame header", frame, tag.None, 0},
		{"empty", nil, tag.None, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			k, size := tag.At(tt.in)
			if k != tt.kind || size != tt.size {
				t.Fatalf("At = (%d, %d), want (%d, %d)", k, size, tt.kind, tt.size)
			}
			// At runs on the decoder's miss path and in pcm's decode loop.
			if n := testing.AllocsPerRun(10, func() { tag.At(tt.in) }); n != 0 {
				t.Fatalf("At allocates %v times per call, want 0", n)
			}
		})
	}
}

func TestID3v2Size(t *testing.T) {
	v23 := []byte{'I', 'D', '3', 3, 0, 0, 0, 0, 0x02, 0x01}
	tests := []struct {
		name string
		in   []byte
		size int64
		ok   bool
	}{
		{"v2.3 header", v23, 10 + 0x101, true},
		{"footer flag", with(v23, func(b []byte) { b[5] = 0x10 }), 20 + 0x101, true},
		// pcm's leading skip masks each size byte with 0x7f, so 0x80 counts
		// as 0; a stricter parse would change what pcm skips.
		{"high bits masked", with(v23, func(b []byte) { b[6], b[9] = 0x80, 0x81 }), 10 + 0x100 + 1, true},
		{"9 bytes", v23[:9], 0, false},
		{"not ID3", with(v23, func(b []byte) { b[0] = 'X' }), 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			size, ok := tag.ID3v2Size(tt.in)
			if size != tt.size || ok != tt.ok {
				t.Fatalf("ID3v2Size = (%d, %v), want (%d, %v)", size, ok, tt.size, tt.ok)
			}
			if n := testing.AllocsPerRun(10, func() { tag.ID3v2Size(tt.in) }); n != 0 {
				t.Fatalf("ID3v2Size allocates %v times per call, want 0", n)
			}
		})
	}
}

// failingReader is an io.ReaderAt whose every read fails.
type failingReader struct{}

func (failingReader) ReadAt([]byte, int64) (int, error) { return 0, errors.New("read failed") }

func TestTrailerStart(t *testing.T) {
	audio := tagtest.Filler(1000)
	cat := func(parts ...[]byte) []byte { return bytes.Join(parts, nil) }
	// An APEv2 tag whose footer says a header exists, with filler where the
	// header should be.
	headless := tagtest.APEv2(64, true)
	copy(headless, tagtest.Filler(32))
	// A "3DI" footer that points at filler instead of "ID3".
	badID3 := tagtest.ID3v2(200, true)
	copy(badID3, "XYZ")
	// A Lyrics3v2 footer that points at filler instead of "LYRICSBEGIN".
	badLyrics := tagtest.Lyrics3v2(5)
	copy(badLyrics, "XYRICSBEGIN")
	// An APEv2 footer claiming the largest size its field holds.
	hugeAPE := apeBlock(2000, 0xFFFFFFFF, 0)
	// "TAG" 128 bytes before the end of an APEv2 tag, inside its value.
	tagInAPE := tagtest.APEv2(512, true)
	copy(tagInAPE[len(tagInAPE)-128:], "TAG")
	// A Lyrics3 v1 tag whose lyrics hold "TAG" 128 bytes before its end.
	tagInLyrics := []byte("LYRICSBEGIN" + strings.Repeat("A", 200) + "LYRICSEND")
	copy(tagInLyrics[len(tagInLyrics)-128:], "TAG")

	// One scratch buffer serves every row, as a caller probing many streams
	// reuses one.
	scratch := make([]byte, tag.TrailerScratchSize)

	tests := []struct {
		name    string
		trailer []byte
		want    int // -1: the full length (nothing peeled)
	}{
		{"no trailer", nil, -1},
		{"id3v1 alone", tagtest.ID3v1(), 1000},
		{"apev2 with header", tagtest.APEv2(64, true), 1000},
		{"apev2 footer only", tagtest.APEv2(64, false), 1000},
		// "APETAGEX"[3:6] is "TAG", so a 131-byte APEv2 tag has "TAG" at end-128.
		{"apev2 of 131 bytes", tagtest.APEv2(53, true), 1000},
		{"apev2 with TAG in its value at end-128", tagInAPE, 1000},
		{"apev2 of 131 bytes and id3v1", cat(tagtest.APEv2(53, true), tagtest.ID3v1()), 1000},
		{"lyrics3v1 with TAG in its lyrics at end-128, and id3v1", cat(tagInLyrics, tagtest.ID3v1()), 1000},
		{"lyrics3v2 and id3v1", cat(tagtest.Lyrics3v2(5), tagtest.ID3v1()), 1000},
		{"lyrics3v1 and id3v1", cat(tagtest.Lyrics3v1(), tagtest.ID3v1()), 1000},
		{"appended id3v2", tagtest.ID3v2(200, true), 1000},
		{"spec order", cat(tagtest.Lyrics3v2(5), tagtest.APEv2(64, true), tagtest.ID3v1()), 1000},
		{"other order", cat(tagtest.APEv2(64, true), tagtest.Lyrics3v2(5), tagtest.ID3v1()), 1000},
		{"apev2 missing header", cat(headless, tagtest.ID3v1()), 1000 + len(headless)},
		{"apev2 huge size", hugeAPE, -1},
		{"apev2 version 3000", apeBlock(3000, 32, 0), -1},
		{"3DI without ID3", badID3, -1},
		{"lyrics3v2 without begin", badLyrics, -1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stream := cat(audio, tt.trailer)
			want := int64(tt.want)
			if tt.want < 0 {
				want = int64(len(stream))
			}
			if got := tag.TrailerStart(bytes.NewReader(stream), 0, int64(len(stream)), scratch); got != want {
				t.Fatalf("TrailerStart = %d, want %d", got, want)
			}
		})
	}
}

// TestTrailerStartLo pins that a tag is peeled only when it starts above lo,
// for a fixed-size tag and for the Lyrics3 v1 begin-marker search.
func TestTrailerStartLo(t *testing.T) {
	for _, tt := range []struct {
		name    string
		trailer []byte
	}{{"id3v1 tag", tagtest.ID3v1()}, {"lyrics3v1 tag", tagtest.Lyrics3v1()}} {
		stream := append(tagtest.Filler(50), tt.trailer...)
		end := int64(len(stream))
		for _, c := range []struct{ lo, want int64 }{{0, 50}, {49, 50}, {50, end}} {
			if got := tag.TrailerStart(bytes.NewReader(stream), c.lo, end, nil); got != c.want {
				t.Errorf("%s, lo %d: TrailerStart = %d, want %d", tt.name, c.lo, got, c.want)
			}
		}
	}
}

// TestTrailerStartShortScratch pins that a scratch shorter than
// TrailerScratchSize, not only a nil one, is replaced and still finds the
// tags. The audio is longer than the Lyrics3 v1 search window, so the search
// reads the full TrailerScratchSize bytes and a scratch one byte short has no
// room for it. Each scratch is a fresh slice whose capacity equals its length,
// so it cannot grow back into a larger backing array.
func TestTrailerStartShortScratch(t *testing.T) {
	stream := append(tagtest.Filler(2*tag.TrailerScratchSize), tagtest.Lyrics3v1()...)
	end := int64(len(stream))
	want := tag.TrailerStart(bytes.NewReader(stream), 0, end, make([]byte, tag.TrailerScratchSize))
	if want != int64(2*tag.TrailerScratchSize) {
		t.Fatalf("TrailerStart with a full scratch = %d, want %d", want, 2*tag.TrailerScratchSize)
	}
	for _, n := range []int{1, 10, tag.TrailerScratchSize - 1} {
		if got := tag.TrailerStart(bytes.NewReader(stream), 0, end, make([]byte, n)); got != want {
			t.Errorf("scratch of %d bytes: TrailerStart = %d, want %d", n, got, want)
		}
	}
}

func TestTrailerStartReadError(t *testing.T) {
	if got := tag.TrailerStart(failingReader{}, 0, 2000, nil); got != 2000 {
		t.Fatalf("TrailerStart = %d, want 2000", got)
	}
}
