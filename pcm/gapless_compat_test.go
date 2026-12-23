package pcm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	mp3 "github.com/tphakala/go-mp3"
	"github.com/tphakala/go-mp3/internal/testsignal"
)

// compatCmdTimeout bounds each external decoder invocation so a hung ffmpeg or
// mpg123 child cannot stall the whole test run.
const compatCmdTimeout = 30 * time.Second

// requirePCMCompatBinary resolves name on PATH, or skips (or, under
// MP3_REQUIRE_COMPAT=1, fails). Mirrors the root package's requireCompatBinary
// convention: a missing local binary skips cleanly, while CI, which installs
// both and sets the env, gets a hard failure instead of a silent skip.
func requirePCMCompatBinary(t *testing.T, name string) string {
	t.Helper()
	path, err := exec.LookPath(name)
	if err != nil {
		if os.Getenv("MP3_REQUIRE_COMPAT") != "" {
			t.Fatalf("%s not found on PATH and MP3_REQUIRE_COMPAT=1: %v", name, err)
		}
		t.Skipf("%s not found on PATH (set MP3_REQUIRE_COMPAT=1 to require it): %v", name, err)
	}
	return path
}

// decodeRawS16LE runs an external decoder that emits interleaved little-endian
// S16 on stdout and returns the per-channel sample count together with the raw
// samples. Both current ffmpeg and mpg123 apply the LAME gapless trim.
func decodeRawS16LE(t *testing.T, name string, args []string, channels int) (perCh int, samples []int16) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), compatCmdTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%s decode failed: %v\nstderr:\n%s", name, err, stderr.String())
	}
	return len(out) / 2 / channels, bytesToS16(out)
}

// TestGaplessCompatFfmpegMpg123 is the external cross-check for issue #63: a
// stream carrying the encoder's Xing/Info + LAME tag must decode to EXACTLY the
// input length under both ffmpeg and mpg123 (they honor the encoder delay and
// padding), while the same audio encoded tagless decodes longer (the delay is
// not trimmed). The exact-count assertion is safe for the tagged case because a
// well-formed LAME tag pins the trim to delay+529 in both tools; the tagless
// trim is version-dependent, so it is only asserted to exceed the input.
func TestGaplessCompatFfmpegMpg123(t *testing.T) {
	ffmpeg := requirePCMCompatBinary(t, "ffmpeg")
	mpg123 := requirePCMCompatBinary(t, "mpg123")

	cases := []struct {
		sampleRate, channels, bitrate int
		n                             int // input samples per channel
	}{
		{44100, 2, 128000, mp3.FrameSize*10 + 517},
		{44100, 1, 128000, mp3.FrameSize*7 + 1},
		{48000, 2, 320000, mp3.FrameSize * 6},
		{32000, 1, 64000, mp3.FrameSize*5 + 900},
	}

	dir := t.TempDir()
	for _, tc := range cases {
		name := fmt.Sprintf("sr%d_ch%d_kbps%d", tc.sampleRate, tc.channels, tc.bitrate/1000)
		t.Run(name, func(t *testing.T) {
			cfg := Config{SampleRate: tc.sampleRate, Channels: tc.channels, Bitrate: tc.bitrate}
			pcm := genSineS16(tc.n, tc.channels, 1000, tc.sampleRate)

			taggedPath := filepath.Join(dir, name+"_tagged.mp3")
			taglessPath := filepath.Join(dir, name+"_tagless.mp3")
			writeEncoded(t, taggedPath, cfg, pcm)
			taglessCfg := cfg
			taglessCfg.OmitGaplessTag = true
			writeEncoded(t, taglessPath, taglessCfg, pcm)

			// ffmpeg: tagged decodes to exactly n; tagless decodes longer.
			ffTaggedN, ffSamples := decodeRawS16LE(t, ffmpeg, ffmpegDecodeArgs(taggedPath), tc.channels)
			if ffTaggedN != tc.n {
				t.Errorf("ffmpeg tagged decode = %d samples/ch, want exactly %d", ffTaggedN, tc.n)
			}
			ffTaglessN, _ := decodeRawS16LE(t, ffmpeg, ffmpegDecodeArgs(taglessPath), tc.channels)
			if ffTaglessN <= tc.n {
				t.Errorf("ffmpeg tagless decode = %d samples/ch, want more than %d (delay untrimmed)", ffTaglessN, tc.n)
			}

			// mpg123: same expectation. -s emits raw native-endian S16; only the
			// per-channel sample COUNT is compared here, which is endian-independent,
			// and gapless is applied by default.
			mpTaggedN, _ := decodeRawS16LE(t, mpg123, []string{"-q", "-s", taggedPath}, tc.channels)
			if mpTaggedN != tc.n {
				t.Errorf("mpg123 tagged decode = %d samples/ch, want exactly %d", mpTaggedN, tc.n)
			}
			mpTaglessN, _ := decodeRawS16LE(t, mpg123, []string{"-q", "-s", taglessPath}, tc.channels)
			if mpTaglessN <= tc.n {
				t.Errorf("mpg123 tagless decode = %d samples/ch, want more than %d (delay untrimmed)", mpTaglessN, tc.n)
			}

			// Phase alignment, not just length: the ffmpeg-decoded tagged output
			// must match the input over a guarded interior, which only holds when
			// the head trim landed on the right sample.
			if ffTaggedN == tc.n {
				ref := bytesToS16(pcm)
				guard := mp3.FrameSize * tc.channels
				if len(ref) > 2*guard && len(ffSamples) == len(ref) {
					n := len(ref) - 2*guard
					if snr := snrDB(ref[guard:guard+n], ffSamples[guard:guard+n]); snr < 15 {
						t.Errorf("ffmpeg tagged decode SNR vs input = %.1f dB, want >= 15 (alignment)", snr)
					}
				}
			}
		})
	}
}

// writeEncoded encodes pcm with cfg, writes the MP3 to path and returns it.
func writeEncoded(t *testing.T, path string, cfg Config, pcm []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := EncodeInterleaved(&buf, cfg, pcm); err != nil {
		t.Fatalf("EncodeInterleaved: %v", err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatalf("WriteFile %s: %v", path, err)
	}
	return buf.Bytes()
}

// ffmpegDecodeArgs returns the arguments that make ffmpeg write path's decoded
// audio as raw little-endian S16 on stdout.
func ffmpegDecodeArgs(path string) []string {
	return []string{"-v", "error", "-i", path, "-f", "s16le", "-"}
}

// TestGaplessCompatFfmpegLavcTag is the external cross-check for issue #78: a
// file written by ffmpeg's libmp3lame carries its LAME tag under a Lavc (or
// Lavf) encoder string, and this decoder must trim it to the same length
// ffmpeg does. The magic assertion fails loudly with the bytes found, so a
// future ffmpeg that writes LAME cannot let the test pass vacuously.
func TestGaplessCompatFfmpegLavcTag(t *testing.T) {
	ffmpeg := requirePCMCompatBinary(t, "ffmpeg")

	cases := []struct{ sampleRate, channels int }{
		{48000, 1},
		{44100, 2},
	}
	dir := t.TempDir()
	for _, tc := range cases {
		name := fmt.Sprintf("sr%d_ch%d", tc.sampleRate, tc.channels)
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(dir, name+".mp3")
			ctx, cancel := context.WithTimeout(t.Context(), compatCmdTimeout)
			defer cancel()
			gen := exec.CommandContext(ctx, ffmpeg, "-v", "error",
				"-f", "lavfi", "-i", fmt.Sprintf("sine=frequency=1000:duration=1:sample_rate=%d", tc.sampleRate),
				"-ac", fmt.Sprint(tc.channels), "-c:a", "libmp3lame", "-b:a", "128k", "-y", path)
			if out, err := gen.CombinedOutput(); err != nil {
				t.Fatalf("ffmpeg encode failed: %v\n%s", err, out)
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}

			id3Len, err := skipID3v2(bufio.NewReader(bytes.NewReader(raw)))
			if err != nil {
				t.Fatalf("skipID3v2: %v", err)
			}
			frame := raw[id3Len:]
			xh, ok := parseXing(frame, tc.sampleRate, tc.channels)
			if !ok {
				t.Fatal("ffmpeg output has no Xing/Info tag frame after the ID3v2 tag")
			}
			if xh.lameStart+lameMagicLen > len(frame) {
				t.Fatalf("tag frame ends before the LAME extension (lameStart=%d, len=%d)", xh.lameStart, len(frame))
			}
			magic := string(frame[xh.lameStart : xh.lameStart+lameMagicLen])
			if magic != "Lavc" && magic != "Lavf" {
				t.Fatalf("ffmpeg wrote LAME tag magic %q (% x), want Lavc or Lavf", magic, magic)
			}

			d, err := NewDecoder(bytes.NewReader(raw))
			if err != nil {
				t.Fatalf("NewDecoder: %v", err)
			}
			info := d.Info()
			out, err := io.ReadAll(d)
			if err != nil {
				t.Fatalf("ReadAll: %v", err)
			}
			goN := len(out) / bytesPerS16Sample / tc.channels

			ffN, _ := decodeRawS16LE(t, ffmpeg, ffmpegDecodeArgs(path), tc.channels)

			if info.EncoderDelay <= 0 {
				t.Errorf("Info().EncoderDelay = %d, want > 0 (tag %q not honored)", info.EncoderDelay, magic)
			}
			if goN != ffN {
				t.Errorf("go-mp3 decoded %d samples/ch, ffmpeg %d", goN, ffN)
			}
			if uint64(goN) != info.TotalSamples {
				t.Errorf("go-mp3 decoded %d samples/ch, Info().TotalSamples = %d", goN, info.TotalSamples)
			}
		})
	}
}

// chirpBurstS16 returns nPerCh interleaved stereo S16 samples of two chirps,
// a slowly modulated tone, decaying 2.5 kHz bursts on the left channel and a
// little shared noise. At 48 kHz stereo 64 kbps the encoder, when the fixture
// was made, left frames whose main data was used to the last bit, with a short
// Huffman code ending on it. testdata/fixtures/fill48s_64.mp3 is cut from that
// encode (see the note in scripts/gen-fixtures.sh), so the signal must not
// change, and its chirp slopes do not scale with nPerCh.
func chirpBurstS16(nPerCh, sampleRate int) []byte {
	out := make([]byte, 4*nPerCh)
	seed := uint32(1)
	for i := range nPerCh {
		t := float64(i) / float64(sampleRate)
		seed = seed*1664525 + 1013904223
		noise := (float64(seed>>16)/32768 - 1) * 0.04
		l := 0.35*math.Sin(2*math.Pi*(100*t+395*t*t)) +
			0.15*math.Sin(2*math.Pi*440*t)*math.Sin(2*math.Pi*0.5*t) + noise
		if int(t*4)%2 == 1 {
			l += 0.3 * math.Sin(2*math.Pi*2500*t) * math.Exp(-30*math.Mod(t, 0.25))
		}
		r := 0.3*math.Sin(2*math.Pi*(150*t+292*t*t)) + 0.12*math.Sin(2*math.Pi*660*t) + noise
		binary.LittleEndian.PutUint16(out[4*i:], uint16(int16(l*32767)))
		binary.LittleEndian.PutUint16(out[4*i+2:], uint16(int16(r*32767)))
	}
	return out
}

// switchingStereoS16 returns nPerCh interleaved stereo S16 samples of noise
// that is identical in both channels for two frames, then on the left channel
// alone for two, and so on: the encoder switches between M/S and L/R frames all
// along the stream, and the first audio frame is M/S and the second L/R.
func switchingStereoS16(nPerCh int) []byte {
	out := make([]byte, 4*nPerCh)
	for i, v := range testsignal.IdenticalNoise(nPerCh) {
		s := uint16(int16(v * 32767))
		binary.LittleEndian.PutUint16(out[4*i:], s)
		if i/mp3.FrameSize/2%2 == 0 {
			binary.LittleEndian.PutUint16(out[4*i+2:], s)
		}
	}
	return out
}

// TestGaplessCompatFfmpegModeSwitch: ffmpeg must decode every frame of a stream
// that switches between M/S and L/R frames from its start. It drops leading
// frames until neighboring headers agree, and a change of the mode field is a
// disagreement. How much of the encoder delay ffmpeg trims from a stream
// without a tag depends on its version, but it is less than one frame.
func TestGaplessCompatFfmpegModeSwitch(t *testing.T) {
	ffmpeg := requirePCMCompatBinary(t, "ffmpeg")

	const n = 40 * mp3.FrameSize
	src := switchingStereoS16(n)
	dir := t.TempDir()
	cfg := Config{SampleRate: 44100, Channels: 2, Bitrate: 128000}

	path := filepath.Join(dir, "tagged.mp3")
	writeEncoded(t, path, cfg, src)
	if got, _ := decodeRawS16LE(t, ffmpeg, ffmpegDecodeArgs(path), 2); got != n {
		t.Errorf("tagged stream: ffmpeg decoded %d samples/ch, want %d", got, n)
	}

	cfg.OmitGaplessTag = true
	path = filepath.Join(dir, "tagless.mp3")
	raw := writeEncoded(t, path, cfg, src)
	frames := 0
	for pos := 0; pos < len(raw); frames++ {
		l, ok := frameLength(raw[pos:])
		if !ok {
			t.Fatalf("frame %d: no valid header at byte %d", frames, pos)
		}
		pos += l
	}
	if got, _ := decodeRawS16LE(t, ffmpeg, ffmpegDecodeArgs(path), 2); got <= (frames-1)*mp3.FrameSize {
		t.Errorf("tagless stream: ffmpeg decoded %d samples/ch of %d frames, want more than %d",
			got, frames, (frames-1)*mp3.FrameSize)
	}
}

// TestGaplessCompatFfmpegSampleMatch: go-mp3's decode of its own gapless-tagged
// stream must match ffmpeg's sample by sample, here at 48 kHz stereo 64 kbps,
// where (when this test was added) the encoder left frames whose main data was
// used to the last bit. The frozen pin for that case is
// testdata/fixtures/fill48s_64.mp3; this test covers what the current encoder
// writes.
func TestGaplessCompatFfmpegSampleMatch(t *testing.T) {
	ffmpeg := requirePCMCompatBinary(t, "ffmpeg")

	// maxSampleDiff allows for the two decoders' different float paths.
	const (
		sampleRate    = 48000
		n             = 2 * sampleRate
		maxSampleDiff = 4
	)
	src := chirpBurstS16(n, sampleRate)
	dir := t.TempDir()
	path := filepath.Join(dir, "out.mp3")
	raw := writeEncoded(t, path, Config{SampleRate: sampleRate, Channels: 2, Bitrate: 64000}, src)
	out, _, err := DecodeInterleaved(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("DecodeInterleaved: %v", err)
	}
	goS := bytesToS16(out)
	ffN, ffS := decodeRawS16LE(t, ffmpeg, ffmpegDecodeArgs(path), 2)
	if len(goS) != 2*n || ffN != n {
		t.Fatalf("decoded %d (go-mp3) and %d (ffmpeg) samples/ch, want %d", len(goS)/2, ffN, n)
	}
	maxDiff, first := 0, -1
	for i := range goS {
		d := int(goS[i]) - int(ffS[i])
		d = max(d, -d)
		if d > maxSampleDiff && first < 0 {
			first = i
		}
		maxDiff = max(maxDiff, d)
	}
	if first >= 0 {
		t.Errorf("max |go-mp3 - ffmpeg| = %d LSB, want <= %d; first over at sample %d (frame %d)",
			maxDiff, maxSampleDiff, first, first/2/mp3.FrameSize)
	}
}
