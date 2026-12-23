package dec_test

import (
	"math"
	"testing"

	"github.com/tphakala/go-mp3/internal/enc"
	"github.com/tphakala/go-mp3/internal/testsignal"
)

// TestEncoderPreEcho bounds the coding noise 5 to 20 ms before loud onsets in a
// quiet noise floor, relative to that floor. It measures 7.5 dB. With the
// psychoacoustic model and the attack detector looking 529 samples past the
// samples the MDCT codes, thresholds and short blocks came a granule early and
// it was 21.5 dB.
func TestEncoderPreEcho(t *testing.T) {
	const (
		sampleRate, kbps = 44100, 128
		onsets           = 32
		spacing          = 9*576 + 576/onsets // a new phase within the granule every time
		burst            = 2048
		nFrames          = (onsets+1)*spacing/1152 + 1
	)
	seed := uint64(0x9E37)
	in := make([]float32, nFrames*1152)
	for i := range in {
		in[i] = float32(testsignal.LCGSigned(&seed)) * 0.001
	}
	for k := 1; k <= onsets; k++ {
		for i := range burst {
			in[k*spacing+i] = float32(testsignal.LCGSigned(&seed)) * 0.5 * float32(burst-i) / burst
		}
	}

	e, err := enc.New(enc.Config{SampleRate: sampleRate, Channels: 1, BitrateKbps: kbps})
	if err != nil {
		t.Fatal(err)
	}
	var stream []byte
	for f := range nFrames {
		if stream, err = e.EncodeFrame(stream, [][]float32{in[f*1152:][:1152]}); err != nil {
			t.Fatal(err)
		}
	}
	if stream, err = e.EncodeFrame(stream, nil); err != nil {
		t.Fatal(err)
	}
	out := decodeStream(t, stream, sampleRate, kbps, 1, nFrames+1)

	var noise, floor float64
	for k := 1; k <= onsets; k++ {
		for i := k*spacing - sampleRate*20/1000; i < k*spacing-sampleRate*5/1000; i++ {
			x := float64(in[i])
			d := float64(out[i+enc.ChainDelay]) - x
			noise += d * d
			floor += x * x
		}
	}
	db := 10 * math.Log10(noise/floor)
	t.Logf("noise 5 to 20 ms before the onsets: %.1f dB relative to the floor", db)
	if !(db <= 14) {
		t.Errorf("noise 5 to 20 ms before the onsets is %.1f dB relative to the floor, want at most 14", db)
	}
}
