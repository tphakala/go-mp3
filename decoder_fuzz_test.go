package mp3_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/fnv"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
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
		// FrameBytes and FrameOffset together, so FrameOffset must address the
		// sync word of every frame the call reports (Layer is 0 when none).
		if fi.FrameBytes < 1 || fi.FrameBytes > len(in) || fi.FrameOffset < 0 || fi.FrameOffset > fi.FrameBytes {
			t.Fatalf("pos %d window %d: FrameBytes %d FrameOffset %d, want 0 <= FrameOffset <= FrameBytes with 1 <= FrameBytes <= %d",
				pos, w, fi.FrameBytes, fi.FrameOffset, len(in))
		}
		if n > 0 && (fi.Layer != 3 || n > 1152 || (fi.Channels != 1 && fi.Channels != 2) || fi.SampleRate <= 0) {
			t.Fatalf("pos %d window %d: decoded n=%d with %+v", pos, w, n, fi)
		}
		if fi.Layer != 0 && (fi.FrameOffset+1 >= len(in) || in[fi.FrameOffset] != 0xFF || in[fi.FrameOffset+1]&0xE0 != 0xE0) {
			t.Fatalf("pos %d window %d: Layer %d with FrameOffset %d, which is not a sync word in the %d bytes handed over",
				pos, w, fi.Layer, fi.FrameOffset, len(in))
		}
		// ErrUnsupported is exactly a Layer 1 or 2 call, which decodes nothing.
		unsupported := fi.Layer == 1 || fi.Layer == 2
		if unsupported != (err != nil) || (err != nil && (!errors.Is(err, mp3.ErrUnsupported) || n != 0)) {
			t.Fatalf("pos %d window %d: n=%d %+v err %v, want ErrUnsupported with n 0 for Layer 1 or 2 and no error otherwise",
				pos, w, n, fi, err)
		}
		h := fnv.New64a()
		var b [4]byte
		for _, v := range pcm[:n*fi.Channels] {
			binary.LittleEndian.PutUint32(b[:], math.Float32bits(v))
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
	// Twelve MPEG-1 Layer II frames (160 kbps, 44.1 kHz, no padding, no CRC:
	// 522 bytes each) with a zero body, so the walk reaches ErrUnsupported.
	layer2 := make([]byte, 522*12)
	for i := range 12 {
		copy(layer2[522*i:], []byte{0xFF, 0xFD, 0x90, 0x00})
	}
	if n, fi, err := mp3.NewDecoder().DecodeFrame(layer2, make([]float32, 1152*2)); n != 0 || fi.Layer != 2 || !errors.Is(err, mp3.ErrUnsupported) {
		f.Fatalf("Layer II seed gives n=%d %+v err %v, want n 0, Layer 2, ErrUnsupported", n, fi, err)
	}
	for _, s := range []struct {
		data []byte
		step uint16
	}{
		{nil, 0},
		{[]byte{0xFF}, 0},
		{s32, 0},
		{s128, 0},
		{layer2, 0},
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
		// pcm's smallest window (maxFrameBytes, pcm/decoder.go:28).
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

// TestFuzzWorkflowCoversEveryTarget requires the (package, target) pairs of
// the fuzz.yml matrix to equal the Fuzz functions of the repository, so a new
// target is not left to its seeds and a renamed one does not leave a matrix
// entry that fuzzes nothing: go test -fuzz exits 0 with only a warning when no
// target matches (testing/fuzz.go:594-596 in Go 1.27.4).
func TestFuzzWorkflowCoversEveryTarget(t *testing.T) {
	fn := regexp.MustCompile(`(?m)^func (Fuzz\w+)\(`)
	have := map[string]bool{}
	err := filepath.WalkDir(".", func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if name := e.Name(); e.IsDir() && path != "." && (name == "testdata" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")) {
			return filepath.SkipDir
		}
		if e.IsDir() || !strings.HasSuffix(path, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		pkg := "."
		if dir := filepath.ToSlash(filepath.Dir(path)); dir != "." {
			pkg = "./" + dir
		}
		for _, m := range fn.FindAllSubmatch(src, -1) {
			have[pkg+" "+string(m[1])] = true
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	yml, err := os.ReadFile(".github/workflows/fuzz.yml")
	if err != nil {
		t.Fatal(err)
	}
	row := regexp.MustCompile(`(?m)^\s*- \{id: [^,]+, runner: [^,]+, pkg: ([^,]+), targets: ('[^']*'|[^,]+), `)
	matrix := map[string]bool{}
	for _, m := range row.FindAllStringSubmatch(string(yml), -1) {
		for target := range strings.FieldsSeq(strings.Trim(m[2], "'")) {
			matrix[m[1]+" "+target] = true
		}
	}
	if len(matrix) == 0 {
		t.Fatal("no matrix rows found in .github/workflows/fuzz.yml")
	}
	for k := range have {
		if !matrix[k] {
			t.Errorf("Fuzz function %q (package, name) has no matrix entry in .github/workflows/fuzz.yml", k)
		}
	}
	for k := range matrix {
		if !have[k] {
			t.Errorf("matrix entry %q (package, name) matches no Fuzz function", k)
		}
	}
}
