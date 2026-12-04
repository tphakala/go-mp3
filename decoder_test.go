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
// cases hand a reset decoder a short stream minimp3 cannot confirm, so every
// measured call decodes its first frame through the cold-start rule: a single
// frame before an ID3v1 tag or before zero padding (the side information and
// CRC checks), and two frames after junk (the scan after minimp3 missed).
func TestDecodeFrameSteadyStateAllocs(t *testing.T) {
	tests := []struct {
		name      string
		path      string
		keptFrame bool
		// cold, when set, builds the input from the fixture's frame offsets
		// (fixtureFrames), and d is Reset before every measured call.
		cold func(data []byte, offs []int) []byte
	}{
		{"fast path", sine44s128Fixture, false, nil},
		{"kept last frame", sine44s128Fixture, true, nil},
		{"kept last frame free format", sine44sFree168Fixture, true, nil},
		{"cold start before a tag", sine44s32Fixture, false, func(data []byte, offs []int) []byte {
			return slices.Concat(data[:offs[1]], tagtest.ID3v1())
		}},
		{"cold start of a CRC frame before zero padding", "testdata/fixtures/short44s_128crc.mp3", false, func(data []byte, offs []int) []byte {
			return slices.Concat(data[offs[1]:offs[2]], make([]byte, 300))
		}},
		{"cold start after junk", sine44s32Fixture, false, func(data []byte, offs []int) []byte {
			return slices.Concat(tagtest.Filler(50), data[:offs[2]], tagtest.ID3v1())
		}},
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
			if tt.cold != nil {
				_, offs := fixtureFrames(t, tt.path)
				input = tt.cold(data, offs)
			}

			if _, _, err := d.DecodeFrame(input, pcm); err != nil { // warmup
				t.Fatalf("warmup DecodeFrame: %v", err)
			}

			avg := testing.AllocsPerRun(50, func() {
				if tt.cold != nil {
					d.Reset()
				}
				n, info, err := d.DecodeFrame(input, pcm)
				if err != nil {
					t.Fatalf("DecodeFrame: %v", err)
				}
				if tt.keptFrame && (n == 0 || info.FrameBytes != wantFrameBytes) {
					t.Fatalf("kept frame: n=%d FrameBytes=%d, want n>0 and FrameBytes=%d", n, info.FrameBytes, wantFrameBytes)
				}
				if tt.cold != nil && n == 0 {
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
func walkFrames(tb testing.TB, data []byte) []walkStep {
	tb.Helper()
	return walkFramesWith(tb, mp3.NewDecoder(), data)
}

// walkFramesWith is walkFrames with the caller's Decoder, whose state carries
// over from earlier buffers as it does for a streaming caller.
func walkFramesWith(tb testing.TB, d *mp3.Decoder, data []byte) []walkStep {
	tb.Helper()
	pcm := make([]float32, 1152*2)
	var steps []walkStep
	for pos := 0; pos < len(data); {
		n, fi, err := d.DecodeFrame(data[pos:], pcm)
		if err != nil {
			tb.Fatalf("DecodeFrame at pos %d: %v", pos, err)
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

// fixtureFrames reads a fixture and returns its bytes and the offset of every
// frame a walk over it finds, followed by len(data), so frames i to j-1 are
// data[offs[i]:offs[j]].
func fixtureFrames(tb testing.TB, path string) (data []byte, offs []int) {
	tb.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		tb.Fatal(err)
	}
	for _, s := range walkFrames(tb, data) {
		if s.info.Layer != 0 {
			offs = append(offs, s.pos+s.info.FrameOffset)
		}
	}
	return data, append(offs, len(data))
}

// TestDecodeFrameShortStreamBeforeTrailer checks the cold-start rule on short
// streams: with no cached header, minimp3 confirms a frame only by a chain of
// following headers, so 10 or fewer frames followed by a tag or junk decode to
// nothing without the rule. The decoding rows must walk exactly like the bare
// frames (the first call shifted by the prefix) and then consume the trailer
// in one Layer 0 call. The guard rows are shapes the rule must not accept, so
// the walk is a single Layer 0 call.
func TestDecodeFrameShortStreamBeforeTrailer(t *testing.T) {
	data, offs := fixtureFrames(t, sine44s32Fixture)
	if len(offs) != 59 || offs[1] != 144 || walkFrames(t, data)[0].n != 576 {
		t.Fatalf("precondition: %d frames, frame 1 at %d; want 58 frames of 144 bytes, 576 samples", len(offs)-1, offs[1])
	}
	const (
		sine11m  = "testdata/fixtures/sine11m_32.mp3"      // MPEG-2.5 11.025 kHz mono, Info frame first
		crc44s   = "testdata/fixtures/short44s_128crc.mp3" // MPEG-1 joint stereo, CRC, Info frame first
		crc11m   = "testdata/fixtures/short11m_32crc.mp3"  // MPEG-2.5 mono, CRC, Info frame first
		paddingN = 300
	)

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

	// An MPEG-2 Layer III frame, 8 kbps at 24 kHz, 24 bytes, whose side
	// information is invalid: alone it is consumed as Layer 3 with no samples.
	badSideInfo := make([]byte, 24)
	copy(badSideInfo, []byte{0xFF, 0xF3, 0x14, 0x00, 0xFF, 0xFB, 0x00})
	if n, fi, err := mp3.NewDecoder().DecodeFrame(badSideInfo, pcm); err != nil || n != 0 || fi.Layer != 3 {
		t.Fatalf("precondition: the invalid frame alone gives n=%d %+v, %v; want n=0, Layer 3", n, fi, err)
	}
	// The first audio frame of the MPEG-1 CRC fixture with its CRC word
	// changed: alone it still decodes, so only the CRC check rejects it.
	// cut returns frames from to from+n-1 of the fixture at path.
	cut := func(path string, from, n int) []byte {
		src, srcOffs := fixtureFrames(t, path)
		return src[srcOffs[from]:srcOffs[from+n]]
	}
	badCRC := bytes.Clone(cut(crc44s, 1, 1))
	badCRC[5] ^= 0x01
	if n, _, err := mp3.NewDecoder().DecodeFrame(badCRC, pcm); err != nil || n == 0 {
		t.Fatalf("precondition: the frame with a wrong CRC alone gives n=%d, %v; want samples", n, err)
	}
	// Frame 1 of sine44s_32 continues frame 0's main data, so alone it
	// decodes to nothing.
	if n, _, _ := mp3.NewDecoder().DecodeFrame(data[offs[1]:offs[2]], pcm); n != 0 {
		t.Fatalf("precondition: frame 1 of %s alone gives n=%d, want 0", sine44s32Fixture, n)
	}

	tests := []struct {
		name    string
		frames  []byte
		prefix  []byte
		trailer []byte
		decodes bool
	}{
		{name: "one frame before ID3v1", frames: data[:offs[1]], trailer: tagtest.ID3v1(), decodes: true},
		{name: "ten frames before APEv2 and ID3v1", frames: data[:offs[10]], trailer: append(tagtest.APEv2(5, true), tagtest.ID3v1()...), decodes: true},
		{name: "two frames before zero padding", frames: data[:offs[2]], trailer: make([]byte, paddingN), decodes: true},
		{name: "two frames after junk before ID3v1", frames: data[:offs[2]], prefix: tagtest.Filler(500), trailer: tagtest.ID3v1(), decodes: true},
		{name: "Lyrics3v1 then one frame before ID3v1", frames: data[:offs[1]], prefix: tagtest.Lyrics3v1(), trailer: tagtest.ID3v1(), decodes: true},
		{name: "ID3v2 then one frame", frames: data[:offs[1]], prefix: tagtest.ID3v2(100, false), decodes: true},
		{name: "ID3v2 then one frame before ID3v1", frames: data[:offs[1]], prefix: tagtest.ID3v2(100, false), trailer: tagtest.ID3v1(), decodes: true},
		{name: "ID3v2 then two frames before zero padding", frames: data[:offs[2]], prefix: tagtest.ID3v2(100, false), trailer: make([]byte, paddingN), decodes: true},
		{name: "one frame before Lyrics3v2 and ID3v1", frames: data[:offs[1]], trailer: slices.Concat(tagtest.Lyrics3v2(5), tagtest.ID3v1()), decodes: true},
		{name: "one frame before an appended ID3v2", frames: data[:offs[1]], trailer: tagtest.ID3v2(100, true), decodes: true},
		{name: "eight leading tags then one frame", frames: data[:offs[1]], prefix: slices.Repeat(tagtest.ID3v2(0, false), 8), decodes: true},
		{name: "one frame before zero padding", frames: data[:offs[1]], trailer: make([]byte, paddingN), decodes: true},
		{name: "one frame before two stray bytes", frames: data[:offs[1]], trailer: []byte{0xFF, 0xFB}, decodes: true},
		{name: "one frame after junk before ID3v1", frames: data[:offs[1]], prefix: tagtest.Filler(500), trailer: tagtest.ID3v1(), decodes: true},
		{name: "ID3v2 and junk then one frame", frames: data[:offs[1]], prefix: slices.Concat(tagtest.ID3v2(100, false), tagtest.Filler(500)), decodes: true},
		{name: "MPEG-2.5: one frame before zero padding", frames: cut(sine11m, 1, 1), trailer: make([]byte, paddingN), decodes: true},
		{name: "MPEG-2.5: three frames before ID3v1", frames: cut(sine11m, 1, 3), trailer: tagtest.ID3v1(), decodes: true},
		{name: "CRC, MPEG-1 stereo: one frame before zero padding", frames: cut(crc44s, 1, 1), trailer: make([]byte, paddingN), decodes: true},
		{name: "CRC, MPEG-2.5 mono: one frame before zero padding", frames: cut(crc11m, 1, 1), trailer: make([]byte, paddingN), decodes: true},
		{name: "CRC, MPEG-2.5: three frames before ID3v1", frames: cut(crc11m, 1, 3), trailer: tagtest.ID3v1(), decodes: true},
		// Guard rows.
		{name: "one frame needing earlier data before ID3v1", frames: data[offs[1]:offs[2]], trailer: tagtest.ID3v1()},
		{name: "one frame with invalid side info before zero padding", frames: badSideInfo, trailer: make([]byte, paddingN)},
		{name: "CRC frame with a wrong CRC before zero padding", frames: badCRC, trailer: make([]byte, paddingN)},
		{name: "CRC frame with a wrong CRC after junk before ID3v1", frames: badCRC, prefix: tagtest.Filler(500), trailer: tagtest.ID3v1()},
		{name: "one frame after junk before junk", frames: data[:offs[1]], prefix: tagtest.Filler(500), trailer: tagtest.Filler(paddingN)},
		{name: "nine leading tags then two frames before ID3v1", frames: data[:offs[2]], prefix: slices.Repeat(tagtest.ID3v2(0, false), 9), trailer: tagtest.ID3v1()},
		{name: "three frames after junk before zero padding", frames: data[:offs[3]], prefix: tagtest.Filler(500), trailer: make([]byte, paddingN)},
		{name: "ID3v2 header that covers the input", frames: data[:offs[2]], prefix: coveringID3v2, trailer: tagtest.ID3v1()},
		{name: "Layer II frames before ID3v1", frames: layer2(2), trailer: tagtest.ID3v1()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			input := slices.Concat(tt.prefix, tt.frames, tt.trailer)
			got := walkFrames(t, input)

			if !tt.decodes {
				if len(got) != 1 || got[0].n != 0 || got[0].info.Layer != 0 || got[0].info.FrameBytes != len(input) {
					t.Fatalf("walk made %d calls, first n=%d %+v; want one call, n=0, Layer 0, FrameBytes %d",
						len(got), got[0].n, got[0].info, len(input))
				}
				return
			}

			assertShortStreamWalk(t, got, tt.frames, tt.prefix, tt.trailer)
		})
	}
}

// assertShortStreamWalk checks that got, the walk over prefix, frames and
// trailer, decodes exactly like the walk over frames alone, with the first call
// shifted by the prefix, and then consumes the trailer in one Layer 0 call.
func assertShortStreamWalk(t *testing.T, got []walkStep, frames, prefix, trailer []byte) {
	t.Helper()
	want := walkFrames(t, frames)
	if want[0].n == 0 {
		t.Fatalf("precondition: the first frame alone gives n=0 %+v, want samples", want[0].info)
	}
	want[0].info.FrameOffset += len(prefix)
	want[0].info.FrameBytes += len(prefix)
	wantCalls := len(want)
	if len(trailer) > 0 {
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
	if len(trailer) > 0 {
		end := got[len(want)]
		if end.n != 0 || end.info.Layer != 0 || end.info.FrameBytes != len(trailer) || end.info.FrameOffset != 0 {
			t.Fatalf("trailer call: n=%d %+v, want n=0, Layer 0, FrameBytes %d, FrameOffset 0",
				end.n, end.info, len(trailer))
		}
	}
}

// TestDecodeFrameConcatenatedStreams walks buffers made of short streams and
// longer ones back to back. Each part must decode exactly as it decodes alone,
// in order and sample for sample: a short stream at the start of data or after
// a tag is neither dropped after another short stream nor skipped in front of
// a stream minimp3 can confirm, and it decodes from a cleared state even when
// it has the format of the stream before it.
func TestDecodeFrameConcatenatedStreams(t *testing.T) {
	s128, s128Offs := fixtureFrames(t, sine44s128Fixture)
	chirp, chirpOffs := fixtureFrames(t, "testdata/fixtures/chirp44m_128.mp3")
	s48, s48Offs := fixtureFrames(t, sine48m128Fixture)
	s32, s32Offs := fixtureFrames(t, sine44s32Fixture)

	aBare := s128[s128Offs[1]:s128Offs[4]]
	a := slices.Concat(aBare, tagtest.ID3v1())
	// b has a's version and sample rate, so without clearing the state its
	// first frame would continue a's stream.
	b := slices.Concat(chirp[chirpOffs[1]:chirpOffs[4]], tagtest.ID3v1())
	// bd starts with a frame that needs earlier main data.
	bd := slices.Concat(chirp[chirpOffs[20]:chirpOffs[23]], tagtest.ID3v1())
	if n := len(decodedFrames(walkFrames(t, bd))); n >= 3 {
		t.Fatalf("precondition: frames 20 to 22 of the chirp alone decode %d frames, want fewer than 3", n)
	}
	c := s48[s48Offs[1]:s48Offs[4]]
	long := s128[s128Offs[1]:]
	tagged := slices.Concat(tagtest.ID3v2(100, false), s32[:s32Offs[1]], tagtest.ID3v1())
	padded := slices.Concat(s32[:s32Offs[1]], make([]byte, 300))
	junk := tagtest.Filler(200)
	g := slices.Concat(s128[s128Offs[10]:s128Offs[13]], tagtest.ID3v1())

	tests := []struct {
		name  string
		parts [][]byte
	}{
		{"short streams of two formats", [][]byte{a, b}},
		{"short streams of two formats, reversed", [][]byte{b, a}},
		{"one short stream three times", [][]byte{a, a, a}},
		{"short stream needing earlier data between two", [][]byte{a, bd, a}},
		{"untagged short stream before another format", [][]byte{aBare, c}},
		{"short stream before a long one", [][]byte{a, long}},
		{"tagged single frame before a long stream", [][]byte{tagged, long}},
		{"single frame and padding before a long stream", [][]byte{padded, long}},
		{"short stream, junk, short stream", [][]byte{aBare, junk, g}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var want [][]float32
			for i, p := range tt.parts {
				alone := decodedFrames(walkFrames(t, p))
				if len(alone) == 0 && !bytes.Equal(p, junk) {
					t.Fatalf("precondition: part %d alone decodes no frame", i)
				}
				want = append(want, alone...)
			}
			got := decodedFrames(walkFrames(t, slices.Concat(tt.parts...)))
			if len(got) != len(want) {
				t.Fatalf("decoded %d frames, want %d (each part alone)", len(got), len(want))
			}
			for i := range want {
				if !slices.Equal(got[i], want[i]) {
					t.Fatalf("frame %d differs from the frame its part decodes alone", i)
				}
			}
		})
	}
}

// TestDecodeFrameManyShortRunsLinear loops DecodeFrame over one large buffer
// of short runs separated by tags or junk, none of which minimp3 confirms. A
// run at a tag is supplied before minimp3 searches and without a scan, so
// every frame decodes at one call per frame. A run after junk is found only by
// a scan of the rest after minimp3 missed, which is taken once: the miss after
// it then consumes the rest, as minimp3's miss does, instead of advancing one
// run per call while every miss rescans the remainder. The call count stands
// in for the work.
func TestDecodeFrameManyShortRunsLinear(t *testing.T) {
	data, offs := fixtureFrames(t, sine44s32Fixture)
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
		name     string
		unit     []byte
		perUnit  int  // frames in each unit
		allUnits bool // every unit decodes, at one call per frame plus the last tag; else only the first
		calls    int  // at most, when only the first unit decodes
	}{
		{"one-frame runs at tags", slices.Concat(data[:offs[1]], tagtest.ID3v1()), 1, true, 0},
		{"two-frame runs at tags", slices.Concat(l3, tagtest.ID3v1()), 2, true, 0},
		{"two-frame runs after junk", slices.Concat(tagtest.Filler(50), data[:offs[2]], tagtest.ID3v1()), 2, false, 3},
		// The first nine frames of two runs are supplied as a chain; the tenth
		// of each is a single frame and fails the side information check.
		{"runs of frames with invalid side info", slices.Concat(badRun, tagtest.ID3v2(0, false)), 0, false, 21},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var input []byte
			for len(input) < 64<<10 {
				input = append(input, tt.unit...)
			}
			got := walkFrames(t, input)
			frames, calls := tt.perUnit, tt.calls
			if tt.allUnits {
				frames = tt.perUnit * len(input) / len(tt.unit)
				calls = frames + 1
			}
			if len(got) > calls || len(decodedFrames(got)) != frames {
				t.Fatalf("walk made %d calls and decoded %d frames; want at most %d calls and %d frames",
					len(got), len(decodedFrames(got)), calls, frames)
			}
			if frames == 0 && (got[0].n != 0 || got[0].info.Layer != 3) {
				t.Fatalf("first call: n=%d %+v, want n=0, Layer 3", got[0].n, got[0].info)
			}
		})
	}
}

// TestDecodeFrameColdStartReopens drives one Decoder over buffers in turn. The
// scan for a run after junk is taken once until minimp3 finds a frame by its
// own search, or Reset; a run at the start of data is decoded whatever the
// scan's state, but after a call that found no frame only when data begins
// with a tag, since data may then start anywhere, unless that call's data
// began with a frame cut short (TestDecodeFrameAppendAndRetry). A run minimp3 confirms by
// itself at the start of data is left to it, so its search allows the scan
// again.
func TestDecodeFrameColdStartReopens(t *testing.T) {
	data, offs := fixtureFrames(t, sine44s32Fixture)
	short := slices.Concat(data[:offs[2]], tagtest.ID3v1())
	junkShort := slices.Concat(tagtest.Filler(500), short)
	tagShort := slices.Concat(tagtest.ID3v1(), short)
	long := slices.Concat(data, tagtest.ID3v1())
	padded := slices.Concat(data[:offs[1]], make([]byte, 300))
	junkOne := slices.Concat(tagtest.Filler(500), data[:offs[1]])
	other, otherOffs := fixtureFrames(t, sine44s128Fixture)

	d := mp3.NewDecoder()
	for i, c := range []struct {
		in    []byte
		reset bool // Reset d before this buffer
		want  int
	}{
		{tagtest.Filler(200), false, 0},             // a miss; the scan is still allowed
		{padded, false, 0},                          // after a miss, no single frame that ends in junk
		{slices.Concat(junkShort, short), false, 4}, // the scan, then the run at the start of data
		{junkShort, false, 0},                       // the run at the start of data did not allow the scan again
		{short, false, 0},                           // after a miss, a run at the start of data needs a tag
		{padded, false, 0},                          // a complete frame that ends in junk is still a miss after which data may start anywhere
		{short, false, 0},                           // so a run at the start of data still needs a tag
		{tagShort, false, 2},                        // which this one has
		{long, false, len(offs) - 1},                // minimp3's own search allows the scan again
		{junkShort, false, 2},
		// The scan was used and the last call missed, so a run at the start
		// of data needs a leading tag the lead step can step over: a Lyrics3
		// tag is searched for its end marker within 16 KiB only.
		{slices.Concat(tagtest.Lyrics3v2(16341), short), false, 0}, // a 16,385-byte tag
		{slices.Concat(tagtest.Lyrics3v2(16340), short), false, 2}, // a 16,384-byte tag
		{padded, true, 1},     // Reset forgets the miss
		{junkShort, false, 2}, // Reset allowed the scan again, and the run at the start of data kept it allowed
		// After the scan supplied a frame that ends the buffer, minimp3
		// confirms each next buffer at the start of data on its own: five
		// frames that chain to the end, two frames and two stray bytes, one
		// frame that fills data.
		{junkOne, true, 1},
		{other[otherOffs[1]:otherOffs[6]], false, 5},
		{junkShort, false, 2},
		{junkOne, true, 1},
		{slices.Concat(other[otherOffs[1]:otherOffs[3]], []byte{0, 0}), false, 2},
		{junkShort, false, 2},
		{junkOne, true, 1},
		{other[otherOffs[1]:otherOffs[2]], false, 1},
		{junkShort, false, 2},
	} {
		if c.reset {
			d.Reset()
		}
		if got := len(decodedFrames(walkFramesWith(t, d, c.in))); got != c.want {
			t.Fatalf("buffer %d: decoded %d frames, want %d", i, got, c.want)
		}
	}
}

// TestDecodeFrameAppendAndRetry checks a streaming caller that appends to a
// buffer after a call that found no frame and retries at the same position.
// The first call's data begins with a frame cut short, so the miss does not
// say that data may start anywhere: the walk over the full buffer of each row below must decode
// the same frames, sample for sample, as a new Decoder's walk over it. The rows
// are a lone frame before junk and before two stray bytes (too few for a
// header), and, with the search step already used, two frames before junk and
// one before a tag, which only the lead step can still supply; no row has the search step as the retry's only route.
func TestDecodeFrameAppendAndRetry(t *testing.T) {
	const cut = 100 // of the 144 bytes of a frame of sine44s_32
	data, offs := fixtureFrames(t, sine44s32Fixture)
	one, two := data[:offs[1]], data[:offs[2]]
	scanUsed := slices.Concat(tagtest.Filler(500), two, tagtest.ID3v1())

	tests := []struct {
		name     string
		scanUsed bool // walk scanUsed on the Decoder first
		full     []byte
	}{
		{"one frame before junk", false, slices.Concat(one, tagtest.Filler(50))},
		{"one frame before two stray bytes", false, slices.Concat(one, []byte{0xFF, 0xFB})},
		{"two frames before junk, search step used", true, slices.Concat(two, tagtest.Filler(50))},
		{"one frame before ID3v1, search step used", true, slices.Concat(one, tagtest.ID3v1())},
	}
	pcm := make([]float32, 1152*2)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			want := decodedFrames(walkFrames(t, tt.full))
			if len(want) == 0 {
				t.Fatal("precondition: a new Decoder decodes no frame of the full buffer")
			}
			d := mp3.NewDecoder()
			if tt.scanUsed {
				if got := len(decodedFrames(walkFramesWith(t, d, scanUsed))); got != 2 {
					t.Fatalf("precondition: the walk that uses the search step decoded %d frames, want 2", got)
				}
			}
			n, fi, err := d.DecodeFrame(tt.full[:cut], pcm)
			if err != nil || n != 0 || fi.Layer != 0 || fi.FrameBytes != cut {
				t.Fatalf("precondition: the cut frame gives n=%d %+v, %v; want n=0, Layer 0, FrameBytes %d", n, fi, err, cut)
			}

			got := decodedFrames(walkFramesWith(t, d, tt.full))
			if len(got) != len(want) {
				t.Fatalf("the retry decoded %d frames, want %d (a new Decoder's walk)", len(got), len(want))
			}
			for i := range want {
				if !slices.Equal(got[i], want[i]) {
					t.Fatalf("frame %d of the retry differs from a new Decoder's", i)
				}
			}
		})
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
