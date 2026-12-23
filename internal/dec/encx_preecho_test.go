package dec_test

import (
	"math"
	"testing"

	"github.com/tphakala/go-mp3/internal/enc"
	"github.com/tphakala/go-mp3/internal/testsignal"
)

// TestEncoderPreEcho bounds the coding noise before loud onsets in a quiet noise floor.
//
// From 5 to 20 ms before them it is measured against that floor: 13.4 dB. With the
// psychoacoustic model and the attack detector looking 529 samples past the
// samples the MDCT codes, thresholds and short blocks come a granule early and
// it is 30.1 dB.
//
// In the last 5 ms it is mostly the noise of the short window that holds the onset. Measured
// against the onset's own first 5 ms it is 26.1 dB lower, and 21.5 dB when that
// window gets the noise of the block's other windows.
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

	// between returns the energy of the noise and of the signal from from to to samples
	// after every onset.
	between := func(from, to int) (noise, signal float64) {
		for k := 1; k <= onsets; k++ {
			for i := k*spacing + from; i < k*spacing+to; i++ {
				x := float64(in[i])
				d := float64(out[i+enc.ChainDelay]) - x
				noise += d * d
				signal += x * x
			}
		}
		return noise, signal
	}
	const ms = sampleRate / 1000
	noise, floor := between(-20*ms, -5*ms)
	early := 10 * math.Log10(noise/floor)
	noise, _ = between(-5*ms, 0)
	_, onset := between(0, 5*ms)
	late := 10 * math.Log10(noise/onset)
	t.Logf("noise 5 to 20 ms before the onsets %.1f dB relative to the floor, in the last 5 ms %.1f dB relative to the onset", early, late)
	if !(early <= 20) {
		t.Errorf("noise 5 to 20 ms before the onsets is %.1f dB relative to the floor, want at most 20", early)
	}
	if !(late <= -24) {
		t.Errorf("noise in the 5 ms before the onsets is %.1f dB relative to them, want at most -24", late)
	}
}
