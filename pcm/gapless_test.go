package pcm

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
	"testing"
	"testing/iotest"

	mp3 "github.com/tphakala/go-mp3"
	"github.com/tphakala/go-mp3/internal/tag/tagtest"
)

// TestGaplessTrim is the Task 3 conformance gate. It decodes a real
// LAME-encoded fixture (a Xing/Info tag frame carrying a LAME extension with
// encoder delay and padding, followed by 1 kHz-tone audio) through the full
// pcm.Decoder and requires the emitted sample count, per channel, to equal the
// ISO reference .pcm exactly. Phase 0+1's frame-API conformance documented a
// 4608-sample (2 stereo frame) gap on this vector: 1 tag frame the raw walk
// emitted plus the LAME gapless delay+padding it did not trim. pcm.Decoder
// already excludes the tag frame (Task 2); gapless trim (this task) closes the
// remaining delay+padding, so the gap must be zero.
//
// The .bit and its .pcm reference are gitignored conformance material, fetched
// by scripts/fetch-vectors.sh; both honor the MP3_REQUIRE_DUMPS convention
// (skip when absent locally, hard-fail under MP3_REQUIRE_DUMPS in CI).
func TestGaplessTrim(t *testing.T) {
	const stem = "l3-nonstandard-sin1k0db_lame_vbrtag"
	raw := readVectorFixture(t, stem+".bit")
	ref := readVectorFixture(t, stem+".pcm")

	d, err := NewDecoder(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("NewDecoder: %v", err)
	}
	channels := d.Info().Channels
	if channels != 2 {
		t.Fatalf("fixture channels = %d, want 2", channels)
	}

	out, err := io.ReadAll(d)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}

	// The reference is interleaved 16-bit signed PCM: 2 bytes/sample.
	const bytesPerSample = 2
	refPerChannel := len(ref) / bytesPerSample / channels
	gotPerChannel := len(out) / bytesPerSample / channels

	if gotPerChannel != refPerChannel {
		t.Errorf("emitted %d samples/channel, want %d (reference); discrepancy %d",
			gotPerChannel, refPerChannel, gotPerChannel-refPerChannel)
	}

	// The T2 invariant survives gapless: Info().TotalSamples equals the emitted
	// per-channel count (both now post-gapless).
	if got := d.Info().TotalSamples; got != uint64(gotPerChannel) {
		t.Errorf("Info().TotalSamples = %d, want %d (== emitted samples/channel)", got, gotPerChannel)
	}
}

// TestGaplessDelayAndPadding pins the delay+padding math on a fixture whose
// total IS known (its Info tag carries a frame count), so both the head trim
// and the tail trim apply. sine48m_128.mp3: 85 audio frames * 1152 = 97920
// samples/channel pre-trim; LAME delay 576, padding 1344; emitted = 97920 -
// 576 - 1344 = 96000. The padding (1344) exceeds one frame (1152), so the tail
// trim spans the last two frames, exercising the multi-frame tail boundary.
func TestGaplessDelayAndPadding(t *testing.T) {
	raw := readFixture(t, sine48mono128)
	d, err := NewDecoder(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("NewDecoder: %v", err)
	}

	if got := d.Info().EncoderDelay; got != sine48mDelay {
		t.Errorf("Info().EncoderDelay = %d, want %d", got, sine48mDelay)
	}
	if got := d.Info().EncoderPadding; got != sine48mPadding {
		t.Errorf("Info().EncoderPadding = %d, want %d", got, sine48mPadding)
	}
	if got := d.Info().TotalSamples; got != uint64(sine48mSamples) {
		t.Errorf("Info().TotalSamples = %d, want %d", got, sine48mSamples)
	}

	out, err := io.ReadAll(d)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	gotSamples := len(out) / bytesPerS16Sample // mono
	if gotSamples != sine48mSamples {
		t.Errorf("emitted %d samples/channel, want %d (97920 - %d delay - %d padding)",
			gotSamples, sine48mSamples, sine48mDelay, sine48mPadding)
	}
	if uint64(gotSamples) != d.Info().TotalSamples {
		t.Errorf("emitted %d != Info().TotalSamples %d (post-gapless invariant)", gotSamples, d.Info().TotalSamples)
	}
}

// TestGaplessHeadOnlyTrim covers the branch where the total length is unknown:
// only the head is trimmed, the tail is left intact, and TotalSamples stays 0.
// It takes the sine48m fixture, zeroes the Info tag's frame count (so no total
// can be derived), and feeds it through a non-seeker (a bufio.Reader, which is
// not an io.Seeker) so the CBR byte-length fallback cannot supply one either.
// The LAME delay is still parsed and head-trimmed (delay 576 plus the
// standard 529-sample decoder delay); all 85 audio frames decode, so emitted
// = 85*1152 - 576 - 529 = 96815 samples/channel.
func TestGaplessHeadOnlyTrim(t *testing.T) {
	mod := zeroInfoFrameCount(t, readFixture(t, sine48mono128))

	// bufio.Reader is not an io.Seeker, so the decoder cannot measure the
	// stream length: TotalSamples stays unknown (0), and only the head trims.
	r := bufio.NewReader(bytes.NewReader(mod))
	d, err := NewDecoder(r)
	if err != nil {
		t.Fatalf("NewDecoder: %v", err)
	}
	if got := d.Info().EncoderDelay; got != sine48mDelay {
		t.Errorf("Info().EncoderDelay = %d, want %d", got, sine48mDelay)
	}
	if got := d.Info().TotalSamples; got != 0 {
		t.Errorf("Info().TotalSamples = %d, want 0 (unknown: no frame count, non-seekable)", got)
	}

	out, err := io.ReadAll(d)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	const wantSamples = 85*1152 - sine48mDelay - lameDecoderDelay // head trim only
	gotSamples := len(out) / bytesPerS16Sample                    // mono
	if gotSamples != wantSamples {
		t.Errorf("emitted %d samples/channel, want %d (head trim only)", gotSamples, wantSamples)
	}
}

// retagLAMEMagic clones a LAME-encoded fixture whose Info frame starts at byte
// 0 and overwrites the 4-byte encoder magic of its LAME extension, so the
// stream looks like the same tag written by another encoder.
func retagLAMEMagic(t *testing.T, raw []byte, magic string) []byte {
	t.Helper()
	if len(magic) != lameMagicLen {
		t.Fatalf("magic %q is not %d bytes", magic, lameMagicLen)
	}
	const sampleRate, channels = 48000, 1 // sine48m_128.mp3
	xh, ok := parseXing(raw, sampleRate, channels)
	if !ok {
		t.Fatal("fixture has no Xing/Info tag at byte 0; test assumption is stale")
	}
	at := xh.lameStart
	if at+lameMagicLen > len(raw) || string(raw[at:at+lameMagicLen]) != "LAME" {
		t.Fatal("fixture has no LAME magic at lameStart; test assumption is stale")
	}
	mod := bytes.Clone(raw)
	copy(mod[at:], magic)
	return mod
}

// TestGaplessFFmpegLavcTag decodes the sine48m fixture with its encoder magic
// rewritten to the strings ffmpeg writes (Lavc, Lavf): the trim must be the
// one the LAME-tagged original gets, byte for byte. A magic ffmpeg rejects
// (GOGO) leaves the stream untrimmed.
func TestGaplessFFmpegLavcTag(t *testing.T) {
	orig := readFixture(t, sine48mono128)
	want := decodeAllBytes(t, bytes.NewReader(orig))

	for _, magic := range []string{"Lavc", "Lavf"} {
		t.Run(magic, func(t *testing.T) {
			d, err := NewDecoder(bytes.NewReader(retagLAMEMagic(t, orig, magic)))
			if err != nil {
				t.Fatalf("NewDecoder: %v", err)
			}
			if got := d.Info().EncoderDelay; got != sine48mDelay {
				t.Errorf("Info().EncoderDelay = %d, want %d", got, sine48mDelay)
			}
			if got := d.Info().EncoderPadding; got != sine48mPadding {
				t.Errorf("Info().EncoderPadding = %d, want %d", got, sine48mPadding)
			}
			if got := d.Info().TotalSamples; got != uint64(sine48mSamples) {
				t.Errorf("Info().TotalSamples = %d, want %d", got, sine48mSamples)
			}
			out, err := io.ReadAll(d)
			if err != nil {
				t.Fatalf("ReadAll: %v", err)
			}
			if got := len(out) / bytesPerS16Sample; got != sine48mSamples {
				t.Errorf("emitted %d samples/channel, want %d", got, sine48mSamples)
			}
			if !bytes.Equal(out, want) {
				t.Error("output differs from the LAME-tagged original's output")
			}
		})
	}

	t.Run("GOGO untrimmed", func(t *testing.T) {
		const untrimmed = 85 * 1152
		d, err := NewDecoder(bytes.NewReader(retagLAMEMagic(t, orig, "GOGO")))
		if err != nil {
			t.Fatalf("NewDecoder: %v", err)
		}
		if got := d.Info().EncoderDelay; got != 0 {
			t.Errorf("Info().EncoderDelay = %d, want 0", got)
		}
		if got := d.Info().TotalSamples; got != untrimmed {
			t.Errorf("Info().TotalSamples = %d, want %d", got, untrimmed)
		}
		out, err := io.ReadAll(d)
		if err != nil {
			t.Fatalf("ReadAll: %v", err)
		}
		if got := len(out) / bytesPerS16Sample; got != untrimmed {
			t.Errorf("emitted %d samples/channel, want %d", got, untrimmed)
		}
	})
}

// zeroInfoFrameCount clones an Info-tagged fixture and zeroes the tag's 4-byte
// frame-count field, so parseXing reports frames = 0 while the flag stays set
// and every later field, including the LAME extension carrying the encoder
// delay, keeps its position. The result is a stream whose length cannot be
// derived from the tag, which is how the tests reach the unknown-length paths.
func zeroInfoFrameCount(t *testing.T, raw []byte) []byte {
	t.Helper()
	return setInfoFrameCount(t, raw, 0)
}

// setLAMEWindow clones a LAME-tagged stream and rewrites the encoder delay and
// padding of its LAME extension (two 12-bit fields).
func setLAMEWindow(t *testing.T, raw []byte, delay, padding int) []byte {
	t.Helper()
	mod := bytes.Clone(raw)
	info := bytes.Index(mod, []byte("Info"))
	lame := bytes.Index(mod[max(info, 0):], []byte("LAME"))
	if info < 0 || lame < 0 {
		t.Fatal("stream has no Info tag with a LAME extension; test assumption is stale")
	}
	p := info + lame + lameDelayOffset
	mod[p] = byte(delay >> 4)
	mod[p+1] = byte(delay&0xF)<<4 | byte(padding>>8)
	mod[p+2] = byte(padding)
	return mod
}

// setInfoFrameCount clones an Info-tagged stream and writes frames into the
// tag's 4-byte frame-count field (the first field after the 4-byte magic and
// 4-byte flags word), leaving every other field in place.
func setInfoFrameCount(t *testing.T, raw []byte, frames uint32) []byte {
	t.Helper()
	mod := bytes.Clone(raw)
	idx := bytes.Index(mod, []byte("Info"))
	if idx < 0 {
		t.Fatal("stream has no Info tag; test assumption is stale")
	}
	framesOff := idx + xingMagicLen + xingFlagsLen
	if framesOff+xingFieldLen > len(mod) {
		t.Fatal("Info tag is truncated before its frame-count field; test assumption is stale")
	}
	binary.BigEndian.PutUint32(mod[framesOff:], frames)
	return mod
}

// TestGaplessTrims pins the trim arithmetic directly, including the clamp
// that keeps the tail non-negative. The clamp had no test: removing it left
// the whole package green, while a real LAME stream whose padding is under
// the decoder delay would have produced a huge unsigned tail, a gaplessEnd
// of 0, and a decoder that emitted nothing at all.
//
// The expectations are literal, derived from the ITU convention (head =
// delay + 529, tail = padding - 529, floored at zero), not from the
// production constant: a test written in terms of lameDecoderDelay tracks
// any value the constant is given and so pins nothing.
func TestGaplessTrims(t *testing.T) {
	for _, c := range []struct{ delay, padding, wantHead, wantTail int }{
		{576, 1344, 1105, 815}, // the sine48m fixture
		{576, 1000, 1105, 471},
		{576, 529, 1105, 0},      // exactly the decoder delay: nothing left to trim
		{576, 100, 1105, 0},      // below it: clamps, never goes negative
		{0, 0, 529, 0},           // no tag values at all
		{4095, 4095, 4624, 3566}, // the 12-bit field maxima
	} {
		head, tail := gaplessTrims(c.delay, c.padding)
		if head != c.wantHead || tail != c.wantTail {
			t.Errorf("gaplessTrims(%d, %d) = (%d, %d), want (%d, %d)",
				c.delay, c.padding, head, tail, c.wantHead, c.wantTail)
		}
	}
}

// TestGaplessHeadOnlyTrimSeekable is the seekable sibling of
// TestGaplessHeadOnlyTrim. With no frame count in the tag but a seekable
// source, the byte-length fallback supplies TotalSamples, and that estimate
// has to lose the head trim too: it counts frames, and the head-trimmed
// samples are never emitted. Before the fallback subtracted gaplessStart,
// TotalSamples over-reported by the full 1105 while the invariant
// "emitted == TotalSamples" claimed otherwise.
func TestGaplessHeadOnlyTrimSeekable(t *testing.T) {
	mod := zeroInfoFrameCount(t, readFixture(t, sine48mono128))

	d, err := NewDecoder(bytes.NewReader(mod))
	if err != nil {
		t.Fatalf("NewDecoder: %v", err)
	}
	if got := d.Info().EncoderDelay; got != sine48mDelay {
		t.Errorf("Info().EncoderDelay = %d, want %d", got, sine48mDelay)
	}

	out, err := io.ReadAll(d)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	gotSamples := uint64(len(out) / bytesPerS16Sample) // mono
	const wantSamples = 85*1152 - sine48mDelay - lameDecoderDelay
	if gotSamples != wantSamples {
		t.Errorf("emitted %d samples/channel, want %d (head trim only)", gotSamples, wantSamples)
	}
	if got := d.Info().TotalSamples; got != gotSamples {
		t.Errorf("Info().TotalSamples = %d, want %d (== emitted); the CBR byte-length "+
			"fallback must also lose the head trim", got, gotSamples)
	}
}

// encodeClip encodes a mono sine as a 128 kbps stream with an Info/LAME tag.
func encodeClip(t *testing.T, samples, freq, rate int) []byte {
	t.Helper()
	var b bytes.Buffer
	cfg := Config{SampleRate: rate, Channels: 1, Bitrate: 128000}
	if err := EncodeInterleaved(&b, cfg, genSineS16(samples, 1, freq, rate)); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// assertSeekMatchesRead seeks d to target and requires it to land at
// min(target, the stream length) and to read exactly what a Read of the whole
// stream (want, mono S16) emits from there.
func assertSeekMatchesRead(t *testing.T, d *Decoder, target int64, want []byte) {
	t.Helper()
	length := int64(len(want) / bytesPerS16Sample)
	wantAt := min(target, length)
	landed, err := d.SeekToSample(target)
	if err != nil || landed != wantAt {
		t.Fatalf("SeekToSample(%d) = (%d, %v), want (%d, nil)", target, landed, err, wantAt)
	}
	rest, err := readAllFromDecoder(d)
	if err != nil {
		t.Fatalf("Read after SeekToSample(%d): %v", target, err)
	}
	if !bytes.Equal(rest, want[wantAt*bytesPerS16Sample:]) {
		t.Fatalf("Read after SeekToSample(%d) emitted %d bytes, want the %d bytes Read emits from there",
			target, len(rest), len(want)-int(wantAt)*bytesPerS16Sample)
	}
}

// TestConcatenatedTaggedClips joins clips that each carry an Info/LAME tag. The
// first clip's frame count and gapless window describe the first clip only, so
// when a frame of the same sample rate begins right where its counted frames end
// the later clips play too, with the first clip's head trim and no tail trim:
// the count 0 decode of the same bytes, which has the head trim and no stop.
// A clip of another sample rate there leaves the stream ending at the first
// clip's gapless end. Read and SeekToSample must agree on every source.
func TestConcatenatedTaggedClips(t *testing.T) {
	a := encodeClip(t, 44100, 440, 44100)
	b := encodeClip(t, 30870, 880, 44100)
	c := encodeClip(t, 24000, 660, 48000)
	bAudio := b[frameOffsets(t, b)[1]:] // B without its Info frame
	// A padding under the 529-sample decoder delay leaves no tail trim, so
	// the first clip's window ends exactly where its counted frames do.
	aNoTail := setLAMEWindow(t, a, mp3.EncoderDelay, 0)
	// 320 kbps frames are about 1044 bytes, and a padding of 3500 puts the
	// tail trim 2971 samples before the count end, so the check for a clip
	// after the counted frames steps over two of them and then needs the
	// next clip's whole first frame: 2 * 1044 + 1044 bytes, past the 2880-byte
	// steady decode window.
	wideClip := func(samples, freq int) []byte {
		var buf bytes.Buffer
		cfg := Config{SampleRate: 44100, Channels: 1, Bitrate: 320000}
		if err := EncodeInterleaved(&buf, cfg, genSineS16(samples, 1, freq, 44100)); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	wideA := setLAMEWindow(t, wideClip(44100, 440), mp3.EncoderDelay, 3500)
	var stereoBuf bytes.Buffer
	stereoCfg := Config{SampleRate: 44100, Channels: 2, Bitrate: 128000}
	if err := EncodeInterleaved(&stereoBuf, stereoCfg, genSineS16(30870, 2, 880, 44100)); err != nil {
		t.Fatal(err)
	}
	stereoB := stereoBuf.Bytes() // played downmixed into the first clip's mono
	wideB := wideClip(30870, 880)

	tests := []struct {
		name        string
		first, rest []byte
		// runsOn marks the rows where the later clip plays after the first
		// clip's gapless end.
		runsOn bool
	}{
		{"tagged clip follows", a, b, true},
		{"tagless clip follows", a, bAudio, true},
		{"tagged clip follows a window without a tail trim", aNoTail, b, true},
		{"clip at another sample rate follows", a, c, false},
		{"clip with another channel count follows", a, stereoB, true},
		{"320 kbps frames, tail trim spanning two of them", wideA, wideB, true},
	}
	for _, tc := range tests {
		stream := slices.Concat(tc.first, tc.rest)
		want := decodeBytes(t, tc.first)
		total := int64(len(want) / bytesPerS16Sample)
		if tc.runsOn {
			want = decodeBytes(t, slices.Concat(setInfoFrameCount(t, tc.first, 0), tc.rest))
		}
		length := int64(len(want) / bytesPerS16Sample)
		targets := []int64{total - 10, total, total + 500, length - 5, length, length + 1000}
		for _, kind := range readerKinds {
			t.Run(tc.name+"/"+kind.name, func(t *testing.T) {
				d, err := NewDecoder(kind.wrap(stream))
				if err != nil {
					t.Fatal(err)
				}
				// TotalSamples is the first clip's playable count taken at
				// construction, also when Read plays on past it.
				if got := int64(d.Info().TotalSamples); got != total {
					t.Errorf("Info().TotalSamples = %d, want %d (the first clip's count)", got, total)
				}
				got, err := readAllFromDecoder(d)
				if err != nil {
					t.Fatalf("Read: %v", err)
				}
				if !bytes.Equal(got, want) {
					t.Fatalf("Read emitted %d bytes, want the %d bytes of the same stream without a frame count", len(got), len(want))
				}
				// Whatever size the source hands out its bytes in, the same
				// bytes decode the same way.
				trickle, err := NewDecoder(iotest.OneByteReader(bytes.NewReader(stream)))
				if err != nil {
					t.Fatal(err)
				}
				if got, err := readAllFromDecoder(trickle); err != nil || !bytes.Equal(got, want) {
					t.Fatalf("Read from a one-byte source: %d bytes, err %v; want the %d bytes a whole source gives", len(got), err, len(want))
				}
				if !kind.seekable {
					return
				}
				// A fresh decoder settles whether the stream runs on by walking
				// the frame headers; the decoder that has read to the end settled
				// it while reading.
				for _, target := range targets {
					fresh, err := NewDecoder(kind.wrap(stream))
					if err != nil {
						t.Fatal(err)
					}
					assertSeekMatchesRead(t, fresh, target, want)
				}
				for _, target := range targets {
					assertSeekMatchesRead(t, d, target, want)
				}
			})
		}
	}
}

// lameRenamed returns tagged with the LAME extension's magic overwritten, so the
// frame count stays and no gapless window is armed.
func lameRenamed(tagged []byte) []byte {
	out := bytes.Clone(tagged)
	info := bytes.Index(out, []byte("Info"))
	copy(out[info+bytes.Index(out[info:], []byte("LAME")):], "XXXX")
	return out
}

// TestFormatChangeEndsRead joins a stream and frames of another sample rate.
// Without a frame count, or inside the counted frames, Read emits everything
// the first part holds and then returns an error wrapping mp3.ErrUnsupported,
// again on every later call. After the counted frames the other rate is a clean
// end, whether the counted frames end the stream or a clip of the same sample
// rate ran on. SeekToSample treats the change as the end of the stream: a seek
// past it lands where Read stops, and a seek before it reads on to that stop.
func TestFormatChangeEndsRead(t *testing.T) {
	sine := plainCBRFrames(t, sine44s128)
	untagged := sine[:frameOffsets(t, sine)[20]]
	other := plainCBRFrames(t, sine48mono128) // 48 kHz mono
	tagged := readFixture(t, sine44s128)
	runOn := slices.Concat(setInfoFrameCount(t, tagged, 0), tagged) // the two clips played through

	starts := frameStarts(tagged)
	cut := lameRenamed(tagged)[:starts[40]] // the frame count says more frames than the stream holds
	tests := []struct {
		name    string
		stream  []byte
		want    []byte // what Read emits before it stops
		wantErr bool
	}{
		{"no frame count", slices.Concat(untagged, other), decodeBytes(t, untagged), true},
		{"inside the counted frames", slices.Concat(cut, other), decodeBytes(t, cut), true},
		{"after a frame count without a window", slices.Concat(lameRenamed(tagged), other), decodeBytes(t, lameRenamed(tagged)), false},
		{"after clips that ran on", slices.Concat(tagged, tagged, other), decodeBytes(t, runOn), false},
	}
	for _, tc := range tests {
		for _, kind := range readerKinds {
			t.Run(tc.name+"/"+kind.name, func(t *testing.T) {
				d, err := NewDecoder(kind.wrap(tc.stream))
				if err != nil {
					t.Fatal(err)
				}
				info := d.Info()
				got, err := readAllFromDecoder(d)
				if !bytes.Equal(got, tc.want) {
					t.Fatalf("Read emitted %d bytes, want the %d bytes before the change", len(got), len(tc.want))
				}
				if tc.wantErr {
					if !errors.Is(err, mp3.ErrUnsupported) ||
						!strings.Contains(err.Error(), "44100") || !strings.Contains(err.Error(), "48000") {
						t.Fatalf("Read ended with %v, want an error wrapping mp3.ErrUnsupported that names both rates", err)
					}
					if _, again := d.Read(make([]byte, 16)); !errors.Is(again, mp3.ErrUnsupported) {
						t.Fatalf("Read after the error = %v, want the same error", again)
					}
				} else if err != nil {
					t.Fatalf("Read ended with %v, want a clean end", err)
				}
				if d.Info() != info {
					t.Fatalf("Info changed from %+v to %+v", info, d.Info())
				}
				if kind.seekable {
					assertSeekAtFormatChange(t, func() io.Reader { return kind.wrap(tc.stream) }, tc.want, info.Channels, tc.wantErr)
				}
			})
		}
	}
}

// assertSeekAtFormatChange checks SeekToSample on a stream that Read ends at a
// change of sample rate after the samples in want (S16, channels interleaved):
// a seek to or past the change lands there with a clean end after it, and a seek
// shortly before it reads on to the end of want and then into the error when
// wantErr is set.
func assertSeekAtFormatChange(t *testing.T, newSource func() io.Reader, want []byte, channels int, wantErr bool) {
	t.Helper()
	perChannel := int64(len(want) / bytesPerS16Sample / channels)
	for _, target := range []int64{perChannel + 1000, math.MaxInt64} {
		sd, err := NewDecoder(newSource())
		if err != nil {
			t.Fatal(err)
		}
		if landed, err := sd.SeekToSample(target); err != nil || landed != perChannel {
			t.Fatalf("SeekToSample(%d) = (%d, %v), want (%d, nil), where Read stops", target, landed, err, perChannel)
		}
		if rest, err := readAllFromDecoder(sd); err != nil || len(rest) != 0 {
			t.Fatalf("Read after SeekToSample(%d) = %d bytes, err %v; want a clean end", target, len(rest), err)
		}
	}
	sd, err := NewDecoder(newSource())
	if err != nil {
		t.Fatal(err)
	}
	before := perChannel - 100
	if landed, err := sd.SeekToSample(before); err != nil || landed != before {
		t.Fatalf("SeekToSample(%d) = (%d, %v)", before, landed, err)
	}
	rest, err := readAllFromDecoder(sd)
	if !bytes.Equal(rest, want[before*int64(channels)*bytesPerS16Sample:]) {
		t.Fatalf("Read after the seek emitted %d bytes, want the last 100 samples (%d bytes)", len(rest), len(want)-int(before)*channels*bytesPerS16Sample)
	}
	if wantErr != (err != nil) || (err != nil && !errors.Is(err, mp3.ErrUnsupported)) {
		t.Fatalf("Read after the seek ended with %v, want the format change error: %v", err, wantErr)
	}
}

// encodeDistinctStereo encodes a tagless 44.1 kHz stereo stream whose channels
// carry different tones at different levels, so a downmix that takes one channel
// or weights them differently from (L+R)*0.5 gives other samples.
func encodeDistinctStereo(t *testing.T, samples int) []byte {
	t.Helper()
	pcm := make([]byte, samples*2*bytesPerS16Sample)
	for i := range samples {
		l := 0.5 * math.Sin(2*math.Pi*440*float64(i)/44100)
		r := 0.25 * math.Sin(2*math.Pi*1000*float64(i)/44100)
		binary.LittleEndian.PutUint16(pcm[i*4:], uint16(int16(math.Round(l*32768))))
		binary.LittleEndian.PutUint16(pcm[i*4+2:], uint16(int16(math.Round(r*32768))))
	}
	var b bytes.Buffer
	cfg := Config{SampleRate: 44100, Channels: 2, Bitrate: 128000, OmitGaplessTag: true}
	if err := EncodeInterleaved(&b, cfg, pcm); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// requireDistinctChannels fails the test unless the stereo stream differs
// between its channels, since an average cannot be told from one channel when
// they are equal.
func requireDistinctChannels(t *testing.T, stereo []byte) {
	t.Helper()
	samples, _, _ := readAllFloat32(t, bytes.NewReader(stereo))
	for i := 0; i+1 < len(samples); i += 2 {
		if samples[i] != samples[i+1] {
			return
		}
	}
	t.Fatal("precondition: the stereo frames have identical channels")
}

// TestChannelChangeConverts joins mono and stereo frames of one sample rate.
// Info reports the first audio frame's channel count and every later frame is
// converted to it: a mono frame in a stereo stream goes to both channels, and
// a stereo frame in a mono stream becomes (L+R)*0.5. The ground truth is the
// frame API decoding the same bytes in sequence (the frame decoder does not
// reset at a change of mode, since internal/dec/header.go:51 hdrCompare leaves
// the mode bits out, so the first frames after the change differ from a decode
// of the second part alone), with the conversion applied to its output. A seek into the converted frames must
// land on what Read emits there.
func TestChannelChangeConverts(t *testing.T) {
	stereoAll := encodeDistinctStereo(t, 25*1152)
	stereo := stereoAll[:frameOffsets(t, stereoAll)[20]]
	monoAll := plainCBRFrames(t, fixturesDir+"/chirp44m_128.mp3")
	mono := monoAll[:frameOffsets(t, monoAll)[60]]
	tests := []struct {
		name        string
		first, rest []byte
		channels    int
	}{
		{"mono frames in a stereo stream", stereo, mono, 2},
		{"stereo frames in a mono stream", mono, stereo, 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			stream := slices.Concat(tc.first, tc.rest)
			want, channels, rateChanged := decodeFramesViaFrameAPI(t, stream)
			if channels != tc.channels || rateChanged {
				t.Fatalf("precondition: the frame API reads %d channels, rate change %v; want %d, none", channels, rateChanged, tc.channels)
			}
			head, _, _ := readAllFloat32(t, bytes.NewReader(tc.first))
			if tc.channels == 1 {
				requireDistinctChannels(t, tc.rest)
			}
			if tc.channels == 2 {
				// A mono frame goes to both channels, exactly.
				for i := len(head); i+1 < len(want); i += 2 {
					if want[i] != want[i+1] {
						t.Fatalf("precondition: converted mono sample %d has L %v, R %v", i/2, want[i], want[i+1])
					}
				}
			}
			d, err := NewDecoder(bytes.NewReader(stream), WithF32())
			if err != nil {
				t.Fatal(err)
			}
			if got := d.Info().Channels; got != tc.channels {
				t.Fatalf("Info().Channels = %d, want %d", got, tc.channels)
			}
			out, err := io.ReadAll(d)
			if err != nil {
				t.Fatalf("Read: %v", err)
			}
			assertF32Equal(t, float32BytesFromLE(t, out), want, "converted stream")
			if got := d.Info().Channels; got != tc.channels {
				t.Fatalf("Info().Channels after Read = %d, want %d", got, tc.channels)
			}

			// Seeks before, at and well inside the converted frames, and past the
			// end, land on what Read emits from there.
			total := int64(len(want) / tc.channels)
			changeAt := int64(len(head) / tc.channels)
			for _, target := range []int64{changeAt - 1000, changeAt, changeAt + 1, changeAt + 7000, total - 1, total + 100} {
				sd, err := NewDecoder(bytes.NewReader(stream), WithF32())
				if err != nil {
					t.Fatal(err)
				}
				landed, err := sd.SeekToSample(target)
				if err != nil || landed != min(target, total) {
					t.Fatalf("SeekToSample(%d) = (%d, %v), want (%d, nil)", target, landed, err, min(target, total))
				}
				rest, err := io.ReadAll(sd)
				if err != nil {
					t.Fatalf("Read after SeekToSample(%d): %v", target, err)
				}
				assertF32Equal(t, float32BytesFromLE(t, rest), want[landed*int64(tc.channels):], fmt.Sprintf("seek to %d", target))
			}
		})
	}
}

// TestResetClearsRunOnDecision reuses one Decoder across a stream that runs on
// past its counted frames and one that does not, in both orders. Whether a
// frame follows the count is decided once per Reset, so a decision left over
// from the previous stream would end the clips short or skip the clamp.
func TestResetClearsRunOnDecision(t *testing.T) {
	a := encodeClip(t, 44100, 440, 44100)
	b := encodeClip(t, 30870, 880, 44100)
	joined := slices.Concat(a, b)
	alone := decodeBytes(t, a)
	total := int64(len(alone) / bytesPerS16Sample)
	wantJoined := decodeBytes(t, slices.Concat(setInfoFrameCount(t, a, 0), b))

	t.Run("stream that runs on, then one that does not", func(t *testing.T) {
		d, err := NewDecoder(bytes.NewReader(joined))
		if err != nil {
			t.Fatal(err)
		}
		if got, err := readAllFromDecoder(d); err != nil || !bytes.Equal(got, wantJoined) {
			t.Fatalf("first stream: %d bytes, err %v; want the %d bytes of the joined clips", len(got), err, len(wantJoined))
		}
		if err := d.Reset(bytes.NewReader(a)); err != nil {
			t.Fatal(err)
		}
		// Nothing follows the counted frames of a, so a seek past them clamps
		// at its count, before any Read could decide.
		if landed, err := d.SeekToSample(total + 500); err != nil || landed != total {
			t.Fatalf("SeekToSample(%d) after Reset = (%d, %v), want (%d, nil)", total+500, landed, err, total)
		}
		if rest, err := readAllFromDecoder(d); err != nil || len(rest) != 0 {
			t.Fatalf("Read after the clamped seek = %d bytes, err %v; want a clean end", len(rest), err)
		}
	})
	t.Run("stream that does not run on, then one that does", func(t *testing.T) {
		d, err := NewDecoder(bytes.NewReader(a))
		if err != nil {
			t.Fatal(err)
		}
		if got, err := readAllFromDecoder(d); err != nil || !bytes.Equal(got, alone) {
			t.Fatalf("first stream: %d bytes, err %v; want the %d bytes of the clip", len(got), err, len(alone))
		}
		if err := d.Reset(bytes.NewReader(joined)); err != nil {
			t.Fatal(err)
		}
		if got, err := readAllFromDecoder(d); err != nil || !bytes.Equal(got, wantJoined) {
			t.Fatalf("second stream: %d bytes, err %v; want the %d bytes of the joined clips", len(got), err, len(wantJoined))
		}
	})
}

// TestRunOnDecidedBeforeSourceError reads clips joined back to back from a
// source that fails right after its last byte, close enough behind the first
// clip's count that the read-ahead meets the failure with the second clip
// already buffered. The buffered bytes decide: the second clip plays, and the
// failure is reported after it.
func TestRunOnDecidedBeforeSourceError(t *testing.T) {
	a := encodeClip(t, 44100, 440, 44100)
	errSource := errors.New("source failed")

	t.Run("second clip buffered", func(t *testing.T) {
		short := encodeClip(t, 2000, 880, 44100) // a few frames, all buffered when the source fails
		want := decodeBytes(t, slices.Concat(setInfoFrameCount(t, a, 0), short))
		d, err := NewDecoder(errAtEOFReader{bytes.NewReader(slices.Concat(a, short)), errSource})
		if err != nil {
			t.Fatalf("NewDecoder: %v", err)
		}
		got, err := readAllFromDecoder(d)
		if !errors.Is(err, errSource) {
			t.Errorf("Read ended with %v, want the source's error", err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("Read emitted %d bytes before the error, want the %d bytes of the joined clips", len(got), len(want))
		}
	})
	t.Run("count end not in view", func(t *testing.T) {
		// The source fails once, 100 bytes into the clip behind the count: fewer
		// than a frame of it is in view, so nothing can be decided from the
		// buffer. The audio up to the window's end is emitted and then the
		// failure is reported. Nothing is remembered as decided, so a seek past
		// the count walks the headers (the source reads again) and lands where
		// a read of the whole stream ends.
		// The first clip is longer than the decoder's 64 KiB source buffer, so
		// the failure is met while reading on, after the decoder was built.
		long := encodeClip(t, 8*44100, 440, 44100)
		short := encodeClip(t, 2000, 880, 44100)
		joined := slices.Concat(long, short)
		wantJoined := decodeBytes(t, slices.Concat(setInfoFrameCount(t, long, 0), short))
		src := &failOnceSeeker{Reader: bytes.NewReader(joined), failAt: int64(len(long)) + 100, err: errSource}
		d, err := NewDecoder(src)
		if err != nil {
			t.Fatalf("NewDecoder: %v", err)
		}
		src.armed = true
		got, err := readAllFromDecoder(d)
		if !errors.Is(err, errSource) {
			t.Fatalf("Read ended with %v, want the source's error", err)
		}
		if want := decodeBytes(t, long); !bytes.Equal(got, want) {
			t.Fatalf("Read emitted %d bytes before the error, want the %d bytes up to the end of the window", len(got), len(want))
		}
		wantEnd := int64(len(wantJoined) / bytesPerS16Sample)
		if landed, err := d.SeekToSample(wantEnd + 1000); err != nil || landed != wantEnd {
			t.Fatalf("SeekToSample past the count = (%d, %v), want (%d, nil), where a read of the whole stream ends", landed, err, wantEnd)
		}
	})
}

// failOnceSeeker is a seekable source that, once armed, fails the first read
// that starts at or after failAt with err, and reads normally from then on, as
// a source with a transient failure does. Reads before failAt stop there.
type failOnceSeeker struct {
	*bytes.Reader
	failAt int64
	err    error
	armed  bool
	failed bool
}

func (f *failOnceSeeker) Read(p []byte) (int, error) {
	pos := f.Size() - int64(f.Len())
	if f.armed && !f.failed {
		if pos >= f.failAt {
			f.failed = true
			return 0, f.err
		}
		p = p[:min(int64(len(p)), f.failAt-pos)]
	}
	return f.Reader.Read(p)
}

// TestSeekLoneFrameOfAnotherRate: a single frame of another sample rate inside
// a counted stream that relies on the bit reservoir decodes to no samples, so
// Read drops it and plays on, here into a clip of the stream's rate that
// follows the counted frames. A seek past the count ends at that frame but must
// not record that no clip follows, so a later Read from the start emits what a
// fresh Read of the same bytes does.
func TestSeekLoneFrameOfAnotherRate(t *testing.T) {
	a := encodeClip(t, 44100, 440, 44100)
	b := encodeClip(t, 30870, 880, 44100)
	c := encodeClip(t, 24000, 660, 48000)
	ao, co := frameOffsets(t, a), frameOffsets(t, c)
	lone := c[co[5]:co[6]]
	stream := slices.Concat(a[:ao[20]], lone, a[ao[20]:], b)
	fresh := decodeBytes(t, stream)
	d, err := NewDecoder(bytes.NewReader(stream))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.SeekToSample(math.MaxInt64); err != nil {
		t.Fatal(err)
	}
	if _, err := d.SeekToSample(0); err != nil {
		t.Fatal(err)
	}
	got, err := readAllFromDecoder(d)
	if err != nil {
		t.Fatalf("Read after the seeks: %v", err)
	}
	if !bytes.Equal(got, fresh) {
		t.Fatalf("Read after a seek past the count emitted %d bytes, a fresh Read %d", len(got), len(fresh))
	}
}

// TestSeekRateRunEndsWhereReadEnds: a run of frames of another sample rate
// inside the counted frames ends Read when a frame of it decodes to samples
// (with the rate change error), or when it reaches the end of the source or
// the trailing tags (cleanly, when Read skips it as trailing junk), however
// short the run. A seek past the count lands where Read ends, short of the
// count.
func TestSeekRateRunEndsWhereReadEnds(t *testing.T) {
	a := encodeClip(t, 44100, 440, 44100)
	c := encodeClip(t, 24000, 660, 48000)
	ao, co := frameOffsets(t, a), frameOffsets(t, c)
	atEnd := slices.Concat(a[:ao[len(ao)-3]], c[co[5]:co[8]])
	inside := func(run []byte) []byte { return slices.Concat(a[:ao[20]], run, a[ao[20]:]) }
	for _, tc := range []struct {
		name   string
		stream []byte
	}{
		{"run reaches the end of the source", atEnd},
		{"run reaches the trailing tag", slices.Concat(atEnd, tagtest.ID3v1())},
		{"three frames inside", inside(c[co[5]:co[8]])},
		{"nine frames inside, past the steady decode window", inside(c[co[5]:co[14]])},
		{"lone frame inside that needs no bit reservoir", inside(c[co[1]:co[2]])},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, err := NewDecoder(bytes.NewReader(tc.stream))
			if err != nil {
				t.Fatal(err)
			}
			total := int64(d.Info().TotalSamples)
			var emitted int64
			buf := make([]byte, 4096)
			for {
				n, err := d.Read(buf)
				emitted += int64(n / bytesPerS16Sample)
				if err != nil {
					if !errors.Is(err, io.EOF) && !errors.Is(err, mp3.ErrUnsupported) {
						t.Fatalf("Read: %v", err)
					}
					break
				}
			}
			if emitted >= total {
				t.Fatalf("precondition: Read emitted %d samples, want fewer than the count %d", emitted, total)
			}
			seeker, err := NewDecoder(bytes.NewReader(tc.stream))
			if err != nil {
				t.Fatal(err)
			}
			got, err := seeker.SeekToSample(math.MaxInt64)
			if err != nil {
				t.Fatal(err)
			}
			if got != emitted {
				t.Fatalf("SeekToSample(MaxInt64) = %d, want %d, where Read ends", got, emitted)
			}
		})
	}
}
