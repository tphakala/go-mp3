package pcm

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"io"
	"testing"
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
