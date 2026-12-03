package mp3_test

import (
	"bytes"
	"errors"
	"os"
	"slices"
	"testing"

	mp3 "github.com/tphakala/go-mp3"
	"github.com/tphakala/go-mp3/internal/dec"
	"github.com/tphakala/go-mp3/internal/tag/tagtest"
)

// sine48m128Fixture is a 48 kHz mono, 128 kbps CBR fixture: 86 frames of
// 1152 samples/channel each (verified against the internal/dec decoder),
// for a total of 99072 samples per channel.
const sine48m128Fixture = "testdata/fixtures/sine48m_128.mp3"

// sine44s128Fixture is a 44.1 kHz stereo 128 kbps CBR fixture with a Xing
// frame; sine44sFree168Fixture is the same signal as a free-format stream.
const (
	sine44s128Fixture     = "testdata/fixtures/sine44s_128.mp3"
	sine44sFree168Fixture = "testdata/fixtures/sine44s_free168.mp3"
)

// sine44s32Fixture is a tagless MPEG-2 16 kHz stereo 32 kbps stream: 58 frames
// of 144 bytes, 576 samples per channel each, with no Info frame.
const sine44s32Fixture = "testdata/fixtures/sine44s_32.mp3"

// decodeAll drives d over the whole file with the public API, mirroring
// internal/dec's TestFullStreamMatchesOracle loop: advance by
// info.FrameBytes (which already includes FrameOffset), stop when no
// further progress is possible.
func decodeAll(t *testing.T, d *mp3.Decoder, data []byte) (samples []float32, info mp3.FrameInfo) {
	t.Helper()

	pcm := make([]float32, 1152*2)
	pos := 0
	for pos < len(data) {
		n, fi, err := d.DecodeFrame(data[pos:], pcm)
		if err != nil {
			t.Fatalf("DecodeFrame at pos %d: %v", pos, err)
		}
		info = fi
		if n > 0 {
			samples = append(samples, pcm[:n*fi.Channels]...)
		}
		if fi.FrameBytes == 0 {
			break
		}
		pos += fi.FrameBytes
	}
	return samples, info
}

func TestDecodeFrameFullStream(t *testing.T) {
	data, err := os.ReadFile(sine48m128Fixture)
	if err != nil {
		t.Fatal(err)
	}

	d := mp3.NewDecoder()
	pcm := make([]float32, 1152*2)
	n, info, err := d.DecodeFrame(data, pcm)
	if err != nil {
		t.Fatalf("DecodeFrame: %v", err)
	}
	if n != 1152 {
		t.Errorf("first frame samples/channel = %d, want 1152", n)
	}
	if info.SampleRate != 48000 {
		t.Errorf("SampleRate = %d, want 48000", info.SampleRate)
	}
	if info.Channels != 1 {
		t.Errorf("Channels = %d, want 1", info.Channels)
	}
	if info.Layer != 3 {
		t.Errorf("Layer = %d, want 3", info.Layer)
	}
	if info.FrameBytes == 0 {
		t.Fatal("FrameBytes = 0 on the first frame of a valid stream")
	}

	// Continue over the rest of the file and check the total sample count.
	// The fixture's 86 frames divide the file exactly, so this loop's last
	// call decodes the 86th frame and then stops via decodeAll's `pos <
	// len(data)` condition; it never needs an explicit FrameBytes == 0
	// call, which TestDecodeFrameEmptyInput covers separately.
	rest, _ := decodeAll(t, d, data[info.FrameBytes:])
	total := n*info.Channels + len(rest)
	const wantSamplesPerChannel = 99072 // 86 frames * 1152 samples/channel, mono
	if total != wantSamplesPerChannel {
		t.Errorf("total samples = %d, want %d", total, wantSamplesPerChannel)
	}
}

// TestDecodeFrameGarbageInput feeds bytes with no recognizable MP3 header.
// The whole input is reported as skippable (FrameBytes == len(garbage),
// Layer == 0), and this is not an error: see DecodeFrame's doc comment for
// why Layer == 0 is distinct from a recognized-but-unsupported layer.
func TestDecodeFrameGarbageInput(t *testing.T) {
	d := mp3.NewDecoder()
	pcm := make([]float32, 1152*2)
	garbage := []byte{0x00, 0x01, 0x02}
	n, info, err := d.DecodeFrame(garbage, pcm)
	if err != nil {
		t.Errorf("err = %v, want nil (no recognized header is not an error)", err)
	}
	if n != 0 {
		t.Errorf("n = %d, want 0", n)
	}
	if info.Layer != 0 {
		t.Errorf("Layer = %d, want 0 (no header recognized)", info.Layer)
	}
	if info.FrameBytes != len(garbage) {
		t.Errorf("FrameBytes = %d, want %d (whole input treated as skippable)", info.FrameBytes, len(garbage))
	}
}

func TestDecodeFrameEmptyInput(t *testing.T) {
	d := mp3.NewDecoder()
	pcm := make([]float32, 1152*2)
	n, info, err := d.DecodeFrame(nil, pcm)
	if err != nil {
		t.Errorf("err = %v, want nil", err)
	}
	if n != 0 || info.FrameBytes != 0 {
		t.Errorf("n=%d info.FrameBytes=%d, want 0, 0 on empty input", n, info.FrameBytes)
	}
}

// TestDecodeFrameSteadyStateAllocs mirrors internal/dec's
// TestDecodeSteadyStateAllocs at the public surface: DecodeFrame must not
// allocate per call in steady state, since Decoder wraps a dec.Decoder that
// keeps all persistent state as caller-owned fields (see decoder.go). The
// fast-path case primes the header cache with a warmup call. The kept-frame
// cases walk the file up to its last frame, then hand DecodeFrame that frame
// followed by an ID3v1 tag: the header stays cached across runs, so every
// measured call keeps the frame although no header follows it. The cold-start
// case hands a reset decoder one frame followed by an ID3v1 tag, so every
// measured call misses in the port and decodes the frame through the
// cold-start rule.
func TestDecodeFrameSteadyStateAllocs(t *testing.T) {
	tests := []struct {
		name      string
		path      string
		keptFrame bool
		cold      bool
	}{
		{"fast path", sine44s128Fixture, false, false},
		{"kept last frame", sine44s128Fixture, true, false},
		{"kept last frame free format", sine44sFree168Fixture, true, false},
		{"cold start before a tag", sine44s32Fixture, false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data, err := os.ReadFile(tt.path)
			if err != nil {
				t.Fatal(err)
			}

			d := mp3.NewDecoder()
			pcm := make([]float32, 1152*2)
			input, wantFrameBytes := data, 0
			if tt.keptFrame {
				steps := walkFrames(t, data)
				last := steps[len(steps)-1]
				for _, s := range steps[:len(steps)-1] { // prime: decode up to the last frame
					if _, _, err := d.DecodeFrame(data[s.pos:], pcm); err != nil {
						t.Fatalf("priming DecodeFrame at %d: %v", s.pos, err)
					}
				}
				input = append(bytes.Clone(data[last.pos:]), tagtest.ID3v1()...)
				wantFrameBytes = last.info.FrameBytes
			}
			if tt.cold {
				input = append(bytes.Clone(data[:walkFrames(t, data)[1].pos]), tagtest.ID3v1()...)
			}

			if _, _, err := d.DecodeFrame(input, pcm); err != nil { // warmup
				t.Fatalf("warmup DecodeFrame: %v", err)
			}

			avg := testing.AllocsPerRun(50, func() {
				if tt.cold {
					d.Reset()
				}
				n, info, err := d.DecodeFrame(input, pcm)
				if err != nil {
					t.Fatalf("DecodeFrame: %v", err)
				}
				if tt.keptFrame && (n == 0 || info.FrameBytes != wantFrameBytes) {
					t.Fatalf("kept frame: n=%d FrameBytes=%d, want n>0 and FrameBytes=%d", n, info.FrameBytes, wantFrameBytes)
				}
				if tt.cold && n == 0 {
					t.Fatalf("cold start: n=0 %+v, want a decoded frame", info)
				}
			})
			if avg != 0 {
				t.Fatalf("steady-state allocs = %v, want 0", avg)
			}
		})
	}
}

// walkStep records one DecodeFrame call of walkFrames: the position it was
// made at, its results, and a copy of the samples it produced.
type walkStep struct {
	pos     int
	n       int
	info    mp3.FrameInfo
	samples []float32
}

// walkFrames drives a fresh Decoder over data with decodeAll's loop and
// returns every call it made.
func walkFrames(t *testing.T, data []byte) []walkStep {
	t.Helper()
	return walkFramesWith(t, mp3.NewDecoder(), data)
}

// walkFramesWith is walkFrames with the caller's Decoder, whose state carries
// over from earlier buffers as it does for a streaming caller.
func walkFramesWith(t *testing.T, d *mp3.Decoder, data []byte) []walkStep {
	t.Helper()
	pcm := make([]float32, 1152*2)
	var steps []walkStep
	for pos := 0; pos < len(data); {
		n, fi, err := d.DecodeFrame(data[pos:], pcm)
		if err != nil {
			t.Fatalf("DecodeFrame at pos %d: %v", pos, err)
		}
		steps = append(steps, walkStep{pos: pos, n: n, info: fi, samples: slices.Clone(pcm[:n*fi.Channels])})
		if fi.FrameBytes == 0 {
			break
		}
		pos += fi.FrameBytes
	}
	return steps
}

// decodedFrames returns the samples of every walk step that decoded a frame.
func decodedFrames(steps []walkStep) [][]float32 {
	var frames [][]float32
	for _, s := range steps {
		if s.n > 0 {
			frames = append(frames, s.samples)
		}
	}
	return frames
}

// TestDecodeFrameTrailingBytes appends a trailer that is not a frame to a
// stream and checks that the frame API still returns the last frame, then
// consumes the trailer in one call with Layer == 0. minimp3 confirms a frame
// by the header after it, so without the in-sync rule the last frame and the
// trailer are skipped together. The 1 and 3 byte rows leave no room for a
// header after the frame, the 4 byte row exactly one header's worth, and the
// free-format row takes the latched frame size path through the guard.
func TestDecodeFrameTrailingBytes(t *testing.T) {
	const chirp = "testdata/fixtures/chirp44m_128.mp3"
	tests := []struct {
		name    string
		path    string
		trailer []byte
	}{
		{"id3v1", chirp, tagtest.ID3v1()},
		{"apev2", chirp, tagtest.APEv2(5, true)},
		{"apev2 and id3v1", chirp, append(tagtest.APEv2(5, true), tagtest.ID3v1()...)},
		{"lyrics3v2 and id3v1", chirp, append(tagtest.Lyrics3v2(5), tagtest.ID3v1()...)},
		{"1 byte", chirp, []byte{0}},
		{"3 bytes", chirp, make([]byte, 3)},
		{"4 bytes", chirp, make([]byte, 4)},
		{"300 zero bytes", chirp, make([]byte, 300)},
		{"free format id3v1", sine44sFree168Fixture, tagtest.ID3v1()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data, err := os.ReadFile(tt.path)
			if err != nil {
				t.Fatal(err)
			}
			clean := walkFrames(t, data)
			tagged := walkFrames(t, append(bytes.Clone(data), tt.trailer...))

			if len(tagged) != len(clean)+1 {
				t.Fatalf("tagged walk made %d calls, want %d (the clean walk's %d plus one for the trailer)",
					len(tagged), len(clean)+1, len(clean))
			}
			for i, c := range clean {
				g := tagged[i]
				if g.n != c.n || g.info != c.info || !slices.Equal(g.samples, c.samples) {
					t.Fatalf("call %d at pos %d: got n=%d %+v, want n=%d %+v (samples equal: %v)",
						i, c.pos, g.n, g.info, c.n, c.info, slices.Equal(g.samples, c.samples))
				}
			}
			if last := clean[len(clean)-1]; last.n != 1152 || last.info.FrameOffset != 0 || last.info.Layer != 3 {
				t.Fatalf("last frame call: n=%d %+v, want n=1152, FrameOffset 0, Layer 3", last.n, last.info)
			}
			end := tagged[len(clean)]
			if end.n != 0 || end.info.FrameBytes != len(tt.trailer) || end.info.FrameOffset != 0 || end.info.Layer != 0 {
				t.Fatalf("trailer call: n=%d %+v, want n=0, FrameBytes %d, FrameOffset 0, Layer 0",
					end.n, end.info, len(tt.trailer))
			}
		})
	}
}

// TestDecodeFrameShortStreamBeforeTrailer checks the cold-start rule on short
// streams: with no cached header, minimp3 confirms a frame only by a chain of
// following headers, so 10 or fewer frames followed by a tag or junk decode to
// nothing without the rule. The decoding rows must walk exactly like the bare
// frames (the first call shifted by the prefix) and then consume the trailer
// in one Layer 0 call. The guard rows pass before and after the rule: each is
// a shape the rule must not accept, so the walk is a single Layer 0 call.
func TestDecodeFrameShortStreamBeforeTrailer(t *testing.T) {
	data, err := os.ReadFile(sine44s32Fixture)
	if err != nil {
		t.Fatal(err)
	}
	steps := walkFrames(t, data)
	if len(steps) != 58 || steps[1].pos != 144 || steps[0].n != 576 {
		t.Fatalf("precondition: %d calls, frame 1 at %d, frame 0 n=%d; want 58 frames of 144 bytes, 576 samples",
			len(steps), steps[1].pos, steps[0].n)
	}

	// Two MPEG-1 Layer II frames: 160 kbps, 44.1 kHz, no padding, no CRC,
	// 1152*160*125/44100 = 522 bytes each with a zero body.
	layer2 := func(frames int) []byte {
		b := make([]byte, 522*frames)
		for i := range frames {
			copy(b[522*i:], []byte{0xFF, 0xFD, 0x90, 0x00})
		}
		return b
	}
	pcm := make([]float32, 1152*2)
	if _, fi, err := mp3.NewDecoder().DecodeFrame(layer2(12), pcm); !errors.Is(err, mp3.ErrUnsupported) || fi.Layer != 2 {
		t.Fatalf("precondition: crafted Layer II frames give Layer %d, err %v; want Layer 2, ErrUnsupported", fi.Layer, err)
	}
	coveringID3v2 := tagtest.ID3v2(200<<10, false)[:10] // declares a 200 KiB body

	tests := []struct {
		name    string
		prefix  []byte
		n       int
		trailer []byte
		decodes bool
	}{
		{"one frame before ID3v1", nil, 1, tagtest.ID3v1(), true},
		{"ten frames before APEv2 and ID3v1", nil, 10, append(tagtest.APEv2(5, true), tagtest.ID3v1()...), true},
		{"two frames before zero padding", nil, 2, make([]byte, 300), true},
		{"two frames after junk before ID3v1", tagtest.Filler(500), 2, tagtest.ID3v1(), true},
		{"ID3v2 then one frame", tagtest.ID3v2(100, false), 1, nil, true},
		// The cold-start rule supplies one run per loss of sync: the second
		// short stream is consumed with the trailer.
		{"second short stream after a first", nil, 2, slices.Concat(tagtest.ID3v1(), data[:steps[2].pos], tagtest.ID3v1()), true},
		{"ID3v2 then one frame before ID3v1", tagtest.ID3v2(100, false), 1, tagtest.ID3v1(), true},
		{"ID3v2 then two frames before zero padding", tagtest.ID3v2(100, false), 2, make([]byte, 300), true},
		{"one frame before Lyrics3v2 and ID3v1", nil, 1, slices.Concat(tagtest.Lyrics3v2(5), tagtest.ID3v1()), true},
		{"one frame before an appended ID3v2", nil, 1, tagtest.ID3v2(100, true), true},
		{"eight leading tags then one frame", slices.Repeat(tagtest.ID3v2(0, false), 8), 1, nil, true},
		// Guard rows, passing before and after the rule.
		{"one frame before zero padding", nil, 1, make([]byte, 300), false},
		{"ID3v2 and junk then one frame", slices.Concat(tagtest.ID3v2(100, false), tagtest.Filler(500)), 1, nil, false},
		{"one frame before two stray bytes", nil, 1, []byte{0xFF, 0xFB}, false},
		{"nine leading tags then two frames before ID3v1", slices.Repeat(tagtest.ID3v2(0, false), 9), 2, tagtest.ID3v1(), false},
		{"one frame after junk before ID3v1", tagtest.Filler(500), 1, tagtest.ID3v1(), false},
		{"three frames after junk before zero padding", tagtest.Filler(500), 3, make([]byte, 300), false},
		{"ID3v2 header that covers the input", coveringID3v2, 2, tagtest.ID3v1(), false},
		{"Layer II frames before ID3v1", nil, 0, tagtest.ID3v1(), false}, // n 0: two crafted Layer II frames
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			frames := data[:steps[tt.n].pos]
			if tt.n == 0 {
				frames = layer2(2)
			}
			input := slices.Concat(tt.prefix, frames, tt.trailer)
			got := walkFrames(t, input)

			if !tt.decodes {
				if len(got) != 1 || got[0].n != 0 || got[0].info.Layer != 0 || got[0].info.FrameBytes != len(input) {
					t.Fatalf("walk made %d calls, first n=%d %+v; want one call, n=0, Layer 0, FrameBytes %d",
						len(got), got[0].n, got[0].info, len(input))
				}
				return
			}

			want := walkFrames(t, frames)
			want[0].info.FrameOffset += len(tt.prefix)
			want[0].info.FrameBytes += len(tt.prefix)
			wantCalls := len(want)
			if len(tt.trailer) > 0 {
				wantCalls++
			}
			if len(got) != wantCalls {
				t.Fatalf("walk made %d calls (first n=%d %+v), want %d", len(got), got[0].n, got[0].info, wantCalls)
			}
			for i, w := range want {
				g := got[i]
				if g.n != w.n || g.info != w.info || !slices.Equal(g.samples, w.samples) {
					t.Fatalf("call %d: got n=%d %+v, want n=%d %+v (samples equal: %v)",
						i, g.n, g.info, w.n, w.info, slices.Equal(g.samples, w.samples))
				}
			}
			if len(tt.trailer) > 0 {
				end := got[len(want)]
				if end.n != 0 || end.info.Layer != 0 || end.info.FrameBytes != len(tt.trailer) || end.info.FrameOffset != 0 {
					t.Fatalf("trailer call: n=%d %+v, want n=0, Layer 0, FrameBytes %d, FrameOffset 0",
						end.n, end.info, len(tt.trailer))
				}
			}
		})
	}
}

// TestDecodeFrameManyShortRunsLinear loops DecodeFrame over one large buffer
// of short runs separated by tags or junk, none of which minimp3 confirms. The
// cold-start rule must supply only the first run; the miss after it then
// consumes the rest, as minimp3's miss does, instead of advancing one run per
// call while every miss rescans the remainder. The call count stands in for
// the work, since each miss is one linear scan.
func TestDecodeFrameManyShortRunsLinear(t *testing.T) {
	data, err := os.ReadFile(sine44s32Fixture)
	if err != nil {
		t.Fatal(err)
	}
	steps := walkFrames(t, data)
	// Two MPEG-1 Layer III frames: 128 kbps, 44.1 kHz, no padding, 417 bytes
	// each with a zero body.
	l3 := make([]byte, 2*417)
	copy(l3, []byte{0xFF, 0xFB, 0x90, 0x64})
	copy(l3[417:], []byte{0xFF, 0xFB, 0x90, 0x64})
	// Ten MPEG-2 Layer III frames, 8 kbps at 24 kHz, 24 bytes each, whose side
	// information is invalid, so the decoder drops its cached header after
	// each one; then an empty ID3v2 tag.
	bad := make([]byte, 24)
	copy(bad, []byte{0xFF, 0xF3, 0x14, 0x00, 0xFF, 0xFB, 0x00})
	badRun := slices.Repeat(bad, 10)
	pcm := make([]float32, 1152*2)
	if n, fi, err := mp3.NewDecoder().DecodeFrame(bad, pcm); err != nil || n != 0 || fi.Layer != 3 {
		t.Fatalf("precondition: one invalid frame alone gives n=%d %+v, %v; want n=0, Layer 3", n, fi, err)
	}

	tests := []struct {
		name   string
		unit   []byte
		frames int // frames decoded from the first run
		calls  int // at most
	}{
		{"one-frame runs at tags", slices.Concat(data[:steps[1].pos], tagtest.ID3v1()), 1, 2},
		{"two-frame runs at tags", slices.Concat(l3, tagtest.ID3v1()), 2, 3},
		{"two-frame runs after junk", slices.Concat(tagtest.Filler(50), data[:steps[2].pos], tagtest.ID3v1()), 2, 3},
		{"runs of frames with invalid side info", slices.Concat(badRun, tagtest.ID3v2(0, false)), 0, 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var input []byte
			for len(input) < 64<<10 {
				input = append(input, tt.unit...)
			}
			got := walkFrames(t, input)
			if len(got) > tt.calls || len(decodedFrames(got)) != tt.frames {
				t.Fatalf("walk made %d calls and decoded %d frames; want at most %d calls and %d frames",
					len(got), len(decodedFrames(got)), tt.calls, tt.frames)
			}
			if tt.frames == 0 && (got[0].n != 0 || got[0].info.Layer != 3) {
				t.Fatalf("first call: n=%d %+v, want n=0, Layer 3", got[0].n, got[0].info)
			}
		})
	}
}

// TestDecodeFrameColdStartReopens drives one Decoder over buffers in turn.
// After the cold-start rule supplied the first short stream, the second finds
// it closed; the long stream's first frame, which minimp3 finds on its own
// after losing sync, opens it again, as does a stream it finds after skipped
// bytes while a header is cached, and Reset.
func TestDecodeFrameColdStartReopens(t *testing.T) {
	data, err := os.ReadFile(sine44s32Fixture)
	if err != nil {
		t.Fatal(err)
	}
	steps := walkFrames(t, data)
	short := slices.Concat(data[:steps[2].pos], tagtest.ID3v1())
	long := slices.Concat(data, tagtest.ID3v1())
	// A single frame after a leading tag ends the buffer, so the header stays
	// cached; the next buffer's stream is then found after skipped junk.
	tagged := slices.Concat(tagtest.ID3v2(100, false), data[:steps[1].pos])
	junkLong := slices.Concat(tagtest.Filler(500), long)

	d := mp3.NewDecoder()
	for i, c := range []struct {
		in    []byte
		reset bool // Reset d before this buffer
		want  int
	}{
		{short, false, 2},
		{short, false, 0},
		{long, false, len(steps)},
		{short, false, 2},
		{short, false, 0},
		{short, true, 2},
		{tagged, true, 1},
		{junkLong, false, len(steps)},
		{short, false, 2},
	} {
		if c.reset {
			d.Reset()
		}
		if got := len(decodedFrames(walkFramesWith(t, d, c.in))); got != c.want {
			t.Fatalf("buffer %d: decoded %d frames, want %d", i, got, c.want)
		}
	}
}

// TestDecodeFrameKeepsFrameBeforeJunk inserts junk at a frame boundary in the
// middle of a stream. The frame before the junk is intact and continues the
// stream, so it must decode exactly as in the clean stream; the decoder then
// resyncs past the junk and ends on the clean stream's last frame.
func TestDecodeFrameKeepsFrameBeforeJunk(t *testing.T) {
	data, err := os.ReadFile(sine44s128Fixture)
	if err != nil {
		t.Fatal(err)
	}
	cleanSteps := walkFrames(t, data)
	clean := decodedFrames(cleanSteps)
	if len(clean) != len(cleanSteps) {
		t.Fatalf("precondition: every call of the clean walk decodes a frame (%d of %d)", len(clean), len(cleanSteps))
	}
	k := len(cleanSteps) / 2 // the junk goes before frame k
	at := cleanSteps[k].pos

	// Deterministic junk with no valid frame header: 0xFF appears only before
	// 0x06, which is not a header's second byte.
	junk := make([]byte, 500)
	for i := range junk {
		junk[i] = byte(i*7 + 1)
	}
	spliced := slices.Concat(data[:at], junk, data[at:])
	got := decodedFrames(walkFrames(t, spliced))

	if len(got) < k {
		t.Fatalf("decoded %d frames, want at least the %d before the junk", len(got), k)
	}
	for i := range k {
		if !slices.Equal(got[i], clean[i]) {
			t.Fatalf("frame %d of the %d before the junk differs from the clean decode", i, k)
		}
	}
	if !slices.Equal(got[len(got)-1], clean[len(clean)-1]) {
		t.Fatal("last decoded frame differs from the clean stream's last frame")
	}
}

// TestDecodeFrameFreeFormatSplice appends a second free-format stream with
// the same header bytes but another frame size. The frame size latched from
// the first stream is stale there, larger or smaller than the second stream's,
// so the in-sync rule must not size the second stream's first frame with it:
// the public decoder has to agree with the minimp3 port on the whole buffer,
// and in a pcm-sized window at the splice it must not report the first
// stream's frame size.
func TestDecodeFrameFreeFormatSplice(t *testing.T) {
	data, err := os.ReadFile(sine44sFree168Fixture)
	if err != nil {
		t.Fatal(err)
	}
	steps := walkFrames(t, data)
	lastPos := steps[len(steps)-1].pos
	hdr := bytes.Clone(data[lastPos : lastPos+4])
	hdr[2] &^= 0x02 // clear the padding bit

	// silentFrames returns count free-format frames of size bytes: the header,
	// then zeros, which decode as silence (zero side info).
	silentFrames := func(size, count int) []byte {
		frame := append(bytes.Clone(hdr), make([]byte, size-4)...)
		return bytes.Repeat(frame, count)
	}

	tests := []struct {
		name   string
		first  []byte // the first stream, at least 11 frames so it confirms
		second []byte // the spliced stream
	}{
		{"larger 626", data, silentFrames(626, 12)},
		{"larger 1500", data, silentFrames(1500, 12)},
		// The headers of three 200-byte frames, at 0, 200 and 400, lie before
		// the end of the first stream's stale 548-byte frame.
		{"smaller 200", data, silentFrames(200, 3)},
		// In a 2880-byte window at the splice only the second stream's headers
		// at 0 and 1500 are in view, both inside the stale 1600-byte frame.
		{"smaller 1500 after 1600", silentFrames(1600, 12), silentFrames(1500, 3)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			first := walkFrames(t, tt.first)
			staleSize := first[len(first)-1].info.FrameBytes
			b := slices.Concat(tt.first, tt.second)

			// (a) The whole-buffer walk equals the port's walk.
			pub := mp3.NewDecoder()
			port := dec.NewDecoder()
			pubPCM := make([]float32, 1152*2)
			portPCM := make([]float32, 1152*2)
			for pos := 0; pos < len(b); {
				n, fi, err := pub.DecodeFrame(b[pos:], pubPCM)
				if err != nil {
					t.Fatalf("DecodeFrame at %d: %v", pos, err)
				}
				var di dec.FrameInfo
				pn := port.DecodeFrame(b[pos:], portPCM, &di)
				if n != pn || fi.FrameBytes != di.FrameBytes || fi.FrameOffset != di.FrameOffset ||
					!slices.Equal(pubPCM[:n*fi.Channels], portPCM[:pn*di.Channels]) {
					t.Fatalf("at %d: public n=%d FrameBytes=%d FrameOffset=%d, port n=%d FrameBytes=%d FrameOffset=%d",
						pos, n, fi.FrameBytes, fi.FrameOffset, pn, di.FrameBytes, di.FrameOffset)
				}
				if fi.FrameBytes == 0 {
					break
				}
				pos += fi.FrameBytes
			}

			// (b) At the splice, a window of at most 2880 bytes (pcm's steady
			// read size) must not be sized with the first stream's frame size.
			d := mp3.NewDecoder()
			splice := len(tt.first)
			for pos := 0; pos < splice; {
				_, fi, err := d.DecodeFrame(b[pos:], pubPCM)
				if err != nil {
					t.Fatalf("DecodeFrame at %d: %v", pos, err)
				}
				pos += fi.FrameBytes
			}
			_, fi, err := d.DecodeFrame(b[splice:min(splice+2880, len(b))], pubPCM)
			if err != nil {
				t.Fatalf("DecodeFrame at the splice: %v", err)
			}
			if fi.FrameBytes == staleSize {
				t.Fatalf("window at the splice: FrameBytes = %d, the first stream's stale frame size", fi.FrameBytes)
			}
		})
	}
}

// TestDecoderResetByteIdentity: Reset between decoding two files must
// produce output identical to using two fresh Decoders, mirroring go-aac's
// TestEncoderResetByteIdentity convention.
//
// The free-format case exercises the Reset()-clears-freeFormatBytes path
// airtight: a free-format stream latches a sticky per-stream frame size in
// Decoder.freeFormatBytes (see internal/dec), so a Reset that failed to
// clear it would carry the first stream's size into the second decode and
// desync it.
func TestDecoderResetByteIdentity(t *testing.T) {
	cases := []struct {
		name string
		path string
	}{
		{"cbr", sine48m128Fixture},
		{"freeFormat", sine44sFree168Fixture},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			data, err := os.ReadFile(tc.path)
			if err != nil {
				t.Fatal(err)
			}

			fresh := mp3.NewDecoder()
			want, _ := decodeAll(t, fresh, data)

			// Prime reused with a full decode so it carries stream state, then
			// reset it and decode the same file again.
			reused := mp3.NewDecoder()
			decodeAll(t, reused, data)
			reused.Reset()

			got, _ := decodeAll(t, reused, data)

			if len(got) != len(want) {
				t.Fatalf("post-Reset decode length = %d, want %d", len(got), len(want))
			}
			for i := range want {
				if got[i] != want[i] {
					t.Fatalf("post-Reset decode differs at sample %d: got %v, want %v", i, got[i], want[i])
				}
			}
		})
	}
}
