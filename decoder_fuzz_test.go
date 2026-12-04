package mp3_test

import (
	"bytes"
	"errors"
	"hash/fnv"
	"math"
	"slices"
	"testing"

	mp3 "github.com/tphakala/go-mp3"
	"github.com/tphakala/go-mp3/internal/tag/tagtest"
)

// fuzzCall records one DecodeFrame call of fuzzWalk: where it was made, how
// much data it was handed, its results, and a hash of the samples it produced.
// The type is comparable, so two walks compare with slices.Equal.
type fuzzCall struct {
	pos, window, n int
	info           mp3.FrameInfo
	unsupported    bool
	sum            uint64
}

// fuzzMaxCalls bounds a walk: with a small step every retry is a call, and a
// long input would otherwise make one fuzz execution slow.
const fuzzMaxCalls = 512

// fuzzWalk drives d over data with the public frame API and checks each call
// against the documented contract.
//
// With step 0 it is the godoc loop over the whole rest of the data. With step
// above 0 it is a streaming caller: it hands data[pos:pos+window], starting
// with a window of step bytes, and on a call that found no frame while the
// window is short of the rest it appends step more bytes and retries at the
// same position. Otherwise it advances by FrameBytes and resets the window.
func fuzzWalk(t *testing.T, d *mp3.Decoder, data []byte, step int) []fuzzCall {
	t.Helper()
	pcm := make([]float32, 1152*2)
	var calls []fuzzCall
	pos, window := 0, step
	for len(calls) < fuzzMaxCalls && pos < len(data) {
		rest := len(data) - pos
		w := rest
		if step > 0 {
			w = min(window, rest)
		}
		in := data[pos : pos+w]
		n, fi, err := d.DecodeFrame(in, pcm)
		// FrameBytes is 0 only for empty data, and the cold-start rule adjusts
		// FrameBytes and FrameOffset together.
		if fi.FrameBytes < 1 || fi.FrameBytes > len(in) || fi.FrameOffset < 0 || fi.FrameOffset > fi.FrameBytes {
			t.Fatalf("pos %d window %d: FrameBytes %d FrameOffset %d, want 0 <= FrameOffset <= FrameBytes with 1 <= FrameBytes <= %d",
				pos, w, fi.FrameBytes, fi.FrameOffset, len(in))
		}
		if n > 0 && (fi.Layer != 3 || n > 1152 || (fi.Channels != 1 && fi.Channels != 2) || fi.SampleRate <= 0) {
			t.Fatalf("pos %d window %d: decoded n=%d with %+v", pos, w, n, fi)
		}
		if err != nil && (!errors.Is(err, mp3.ErrUnsupported) || n != 0 || (fi.Layer != 1 && fi.Layer != 2)) {
			t.Fatalf("pos %d window %d: n=%d %+v err %v, want an ErrUnsupported only for Layer 1 or 2 with n 0",
				pos, w, n, fi, err)
		}
		h := fnv.New64a()
		var b [4]byte
		for _, v := range pcm[:n*fi.Channels] {
			u := math.Float32bits(v)
			b[0], b[1], b[2], b[3] = byte(u), byte(u>>8), byte(u>>16), byte(u>>24)
			_, _ = h.Write(b[:])
		}
		calls = append(calls, fuzzCall{pos, w, n, fi, err != nil, h.Sum64()})
		if step > 0 && n == 0 && fi.Layer == 0 && w < rest {
			window += step
			continue
		}
		pos += fi.FrameBytes
		window = step
	}
	return calls
}

// FuzzDecoderAPI fuzzes the public mp3.Decoder, which is the only place the
// in-sync and cold-start rules run (the port-only FuzzDecodeFrame in
// internal/dec reaches neither). Each input is walked twice, whole-buffer when
// step is 0 and as a caller that appends to a short window and retries when
// it is not, and the walk after Reset must equal a new Decoder's walk: Reset
// clears the rules' state (missed and coldStarted in decoder.go).
func FuzzDecoderAPI(f *testing.F) {
	// Frame cuts come from a walk, so the seeds end on frame boundaries.
	frames := func(path string, n int) []byte {
		data, offs := fixtureFrames(f, path)
		if len(offs) <= n {
			f.Fatalf("%s: %d frame offsets, want more than %d", path, len(offs), n)
		}
		return data[:offs[n]]
	}
	s32 := frames(sine44s32Fixture, 12)
	one, two := frames(sine44s32Fixture, 1), frames(sine44s32Fixture, 2)
	s128 := frames(sine44s128Fixture, 12)
	free := frames(sine44sFree168Fixture, 4)
	// A Lyrics3v2 tag of 17,044 bytes whose lyrics begin with "LYRICSEND" and
	// a frame ("LYRICSBEGIN", the IND field and the LYR field header take 29
	// bytes). Its LYRICS200 lies past the first 16 KiB.
	earlyEnd := bytes.Clone(tagtest.Lyrics3v2(17000))
	copy(earlyEnd[29:], slices.Concat([]byte("LYRICSEND"), one))
	for _, s := range []struct {
		data []byte
		step uint16
	}{
		{nil, 0},
		{[]byte{0xFF}, 0},
		{s32, 0},
		{s128, 0},
		{slices.Concat(s128, tagtest.Filler(300)), 0},
		{slices.Concat(free, tagtest.ID3v1()), 0},
		{slices.Concat(one, tagtest.ID3v1()), 0},
		// A lone frame that ends in junk leaves the walk after a miss, so a
		// Reset that kept that state would show in the second walk.
		{slices.Concat(one, tagtest.Filler(50)), 0},
		{slices.Concat(tagtest.Filler(500), two, tagtest.ID3v1()), 0},
		{slices.Concat(tagtest.ID3v2(100, false), one, make([]byte, 300)), 0},
		{slices.Repeat(slices.Concat(two, tagtest.ID3v1()), 3), 0},
		{slices.Concat(two, tagtest.ID3v1(), s128), 0},
		{slices.Concat(earlyEnd, two, tagtest.ID3v1()), 0},
		// A frame cut short, completed by an append at the same position.
		{slices.Concat(one, tagtest.Filler(50)), 100},
		{slices.Concat(tagtest.Filler(500), two, tagtest.ID3v1(), one, tagtest.Filler(50)), 100},
		// pcm's smallest window (maxFrameBytes, pcm/decoder.go:27).
		{slices.Concat(s128, tagtest.APEv2(64, true), tagtest.ID3v1()), 2880},
	} {
		f.Add(s.data, s.step)
	}
	f.Fuzz(func(t *testing.T, data []byte, step uint16) {
		d := mp3.NewDecoder()
		first := fuzzWalk(t, d, data, int(step))
		d.Reset()
		if again := fuzzWalk(t, d, data, int(step)); !slices.Equal(first, again) {
			t.Fatalf("walk after Reset differs from a new Decoder's walk (step %d, %d bytes)", step, len(data))
		}
	})
}
