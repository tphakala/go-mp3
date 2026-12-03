package mp3_test

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"slices"
	"testing"

	mp3 "github.com/tphakala/go-mp3"
	"github.com/tphakala/go-mp3/internal/dec"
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
// measured call keeps the frame although no header follows it.
func TestDecodeFrameSteadyStateAllocs(t *testing.T) {
	tests := []struct {
		name      string
		path      string
		keptFrame bool
	}{
		{"fast path", sine44s128Fixture, false},
		{"kept last frame", sine44s128Fixture, true},
		{"kept last frame free format", sine44sFree168Fixture, true},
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
				input = append(bytes.Clone(data[last.pos:]), id3v1Trailer()...)
				wantFrameBytes = last.info.FrameBytes
			}

			if _, _, err := d.DecodeFrame(input, pcm); err != nil { // warmup
				t.Fatalf("warmup DecodeFrame: %v", err)
			}

			avg := testing.AllocsPerRun(50, func() {
				n, info, err := d.DecodeFrame(input, pcm)
				if err != nil {
					t.Fatalf("DecodeFrame: %v", err)
				}
				if tt.keptFrame && (n == 0 || info.FrameBytes != wantFrameBytes) {
					t.Fatalf("kept frame: n=%d FrameBytes=%d, want n>0 and FrameBytes=%d", n, info.FrameBytes, wantFrameBytes)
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
	d := mp3.NewDecoder()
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

// id3v1Trailer returns a 128-byte ID3v1 tag: "TAG" and 125 bytes of fields.
func id3v1Trailer() []byte {
	tag := make([]byte, 128)
	copy(tag, "TAG")
	copy(tag[3:], "Title")
	return tag
}

// apeV2Trailer returns an APEv2 tag with a header and a footer holding one
// text item. Both are 32 bytes: "APETAGEX", version 2000, the tag size (items
// plus footer), the item count and the flags, all little-endian uint32, then
// 8 zero bytes. Bit 31 of the flags says a header is present, bit 29 marks the
// header copy. An item is its value size and flags, the NUL-terminated key and
// the value.
func apeV2Trailer() []byte {
	const value = "Title"
	item := binary.LittleEndian.AppendUint32(nil, uint32(len(value)))
	item = binary.LittleEndian.AppendUint32(item, 0)
	item = append(item, "Title\x00"+value...)

	block := func(flags uint32) []byte {
		b := []byte("APETAGEX")
		b = binary.LittleEndian.AppendUint32(b, 2000)
		b = binary.LittleEndian.AppendUint32(b, uint32(len(item)+32))
		b = binary.LittleEndian.AppendUint32(b, 1)
		b = binary.LittleEndian.AppendUint32(b, flags)
		return append(b, make([]byte, 8)...)
	}
	tag := block(1<<31 | 1<<29)
	tag = append(tag, item...)
	return append(tag, block(1<<31)...)
}

// lyrics3v2Trailer returns a Lyrics3v2 block followed by the ID3v1 tag it
// requires: "LYRICSBEGIN", fields of a 3-letter id, a 5-digit size and the
// data, the 6-digit size of everything from LYRICSBEGIN on, and "LYRICS200".
func lyrics3v2Trailer() []byte {
	body := "LYRICSBEGIN" + "IND00002" + "10" + "LYR00005" + "hello"
	tag := []byte(body + fmt.Sprintf("%06d", len(body)) + "LYRICS200")
	return append(tag, id3v1Trailer()...)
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
		{"id3v1", chirp, id3v1Trailer()},
		{"apev2", chirp, apeV2Trailer()},
		{"apev2 and id3v1", chirp, append(apeV2Trailer(), id3v1Trailer()...)},
		{"lyrics3v2 and id3v1", chirp, lyrics3v2Trailer()},
		{"1 byte", chirp, []byte{0}},
		{"3 bytes", chirp, make([]byte, 3)},
		{"4 bytes", chirp, make([]byte, 4)},
		{"300 zero bytes", chirp, make([]byte, 300)},
		{"free format id3v1", sine44sFree168Fixture, id3v1Trailer()},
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
