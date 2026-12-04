package pcm

import (
	"bytes"
	"encoding/binary"
	"io"
	"math"
	"testing"

	mp3 "github.com/tphakala/go-mp3"
)

// decodeAllFloat32ViaFrameAPI decodes raw with the low-level frame API,
// skipping the leading Xing/Info tag frame exactly as pcm.Decoder does, and
// returns every real audio sample in order, trimmed to
// [headTrim, total-tailTrim) per channel (pass 0, 0 for no trim; a LAME
// tag's window comes from gapless trims). It never calls pcm.Decoder or
// packOutput, so it is an independent ground truth for TestDecoderF32Output:
// a bug in packOutput's float32 branch cannot also be present here. A frame
// with another channel count than the first audio frame is converted to it and
// the decode ends at the first frame of another sample rate, as pcm.Decoder
// does (see decodeFramesViaFrameAPI).
func decodeAllFloat32ViaFrameAPI(t *testing.T, raw []byte, headTrim, tailTrim int) []float32 {
	t.Helper()
	all, channels, _ := decodeFramesViaFrameAPI(t, raw)
	lo := headTrim * channels
	hi := len(all) - tailTrim*channels
	if lo > hi {
		t.Fatalf("gapless trim window invalid: lo=%d hi=%d (len=%d)", lo, hi, len(all))
	}
	return all[lo:hi]
}

// decodeFramesViaFrameAPI decodes raw frame by frame, skipping the Xing/Info
// tag frame, and returns the samples in the layout of the first frame that
// yields samples. A frame with the other channel count is converted to it, as
// documented for pcm.Decoder: a mono frame goes to both channels, and a stereo
// frame becomes (L+R)*0.5. channels is that first frame's channel count (0 when
// there is none). The decode ends at the first frame with samples that has
// another sample rate, and rateChanged reports that. The conversion is written
// out here rather than taken from the decoder.
func decodeFramesViaFrameAPI(t *testing.T, raw []byte) (all []float32, channels int, rateChanged bool) {
	t.Helper()
	d := mp3.NewDecoder()
	scratch := make([]float32, 1152*2)
	rate := 0
	for pos := 0; pos < len(raw); {
		n, fi, err := d.DecodeFrame(raw[pos:], scratch)
		if err != nil {
			t.Fatalf("DecodeFrame at %d: %v", pos, err)
		}
		if fi.FrameBytes == 0 {
			break
		}
		if n > 0 {
			if channels == 0 {
				channels, rate = fi.Channels, fi.SampleRate
			}
			if fi.SampleRate != rate {
				return all, channels, true
			}
			if _, ok := parseXing(raw[pos:pos+fi.FrameBytes], fi.SampleRate, fi.Channels); !ok {
				for i := range n {
					switch {
					case fi.Channels == channels && channels == 1:
						all = append(all, scratch[i])
					case fi.Channels == channels:
						all = append(all, scratch[2*i], scratch[2*i+1])
					case channels == 2: // a mono frame in a stereo stream
						all = append(all, scratch[i], scratch[i])
					default: // a stereo frame in a mono stream
						all = append(all, (scratch[2*i]+scratch[2*i+1])*0.5)
					}
				}
			}
		}
		pos += fi.FrameBytes
	}
	return all, channels, false
}

// float32BytesFromLE reinterprets interleaved little-endian float32 bytes
// (as WithF32 emits) back into a float32 slice.
func float32BytesFromLE(t *testing.T, b []byte) []float32 {
	t.Helper()
	if len(b)%bytesPerF32Sample != 0 {
		t.Fatalf("byte length %d is not a multiple of %d", len(b), bytesPerF32Sample)
	}
	out := make([]float32, len(b)/bytesPerF32Sample)
	for i := range out {
		out[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[i*bytesPerF32Sample:]))
	}
	return out
}

// TestDecoderF32Output proves WithF32 emits the decoder's native float32
// samples, bit-exact against an independent frame-API decode, and that the
// default (no option) decoder still emits S16, exactly convertF32toS16 of
// those same samples.
func TestDecoderF32Output(t *testing.T) {
	raw := readFixture(t, sine48mono128)
	// Deliberately literal rather than gaplessTrims(sine48mDelay,
	// sine48mPadding): an oracle built from the production helper moves
	// with it, so a wrong decoder-delay adjustment would cancel out on
	// both sides of the comparison and the test would still pass.
	// 576 tag delay + 529 synthesis delay, and 1344 tag padding - 529.
	const headTrim, tailTrim = 1105, 815
	want := decodeAllFloat32ViaFrameAPI(t, raw, headTrim, tailTrim)

	f32d, err := NewDecoder(bytes.NewReader(raw), WithF32())
	if err != nil {
		t.Fatalf("NewDecoder(WithF32): %v", err)
	}
	f32Got, err := io.ReadAll(f32d)
	if err != nil {
		t.Fatalf("ReadAll (f32): %v", err)
	}

	wantBytes := len(want) * bytesPerF32Sample
	if len(f32Got) != wantBytes {
		t.Fatalf("WithF32 output = %d bytes, want %d (%d samples * %d bytes)",
			len(f32Got), wantBytes, len(want), bytesPerF32Sample)
	}

	assertF32Equal(t, float32BytesFromLE(t, f32Got), want, "WithF32 output vs frame-API decode")

	s16d, err := NewDecoder(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("NewDecoder (default): %v", err)
	}
	s16Got, err := io.ReadAll(s16d)
	if err != nil {
		t.Fatalf("ReadAll (default): %v", err)
	}

	if len(s16Got) != len(f32Got)/2 {
		t.Fatalf("default S16 output = %d bytes, want half of WithF32's %d bytes = %d",
			len(s16Got), len(f32Got), len(f32Got)/2)
	}

	wantS16 := make([]int16, len(want))
	convertF32toS16(wantS16, want)
	wantS16Bytes := make([]byte, len(wantS16)*bytesPerS16Sample)
	for i, v := range wantS16 {
		binary.LittleEndian.PutUint16(wantS16Bytes[i*bytesPerS16Sample:], uint16(v))
	}
	if !bytes.Equal(s16Got, wantS16Bytes) {
		t.Fatal("default S16 output does not equal convertF32toS16 of the same frame-API samples")
	}
}
