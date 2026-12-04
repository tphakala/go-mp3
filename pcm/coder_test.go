package pcm

import (
	"bytes"
	"encoding/binary"
	"testing"

	mp3 "github.com/tphakala/go-mp3"
	"github.com/tphakala/go-mp3/internal/testsignal"
)

// coderNoiseS16 is n inter-channel samples of full-scale stereo LCG noise as
// interleaved little-endian S16. Noise at this level keeps the rate loop busy,
// so the coders' streams differ.
func coderNoiseS16(n int) []byte {
	seed := uint64(7)
	out := make([]byte, n*2*2)
	for i := range n * 2 {
		v := int16(testsignal.LCGSigned(&seed) * 32767)
		binary.LittleEndian.PutUint16(out[i*2:], uint16(v))
	}
	return out
}

// rootStream encodes pcm with a root encoder, as pcm.Encoder does: whole
// frames through the S16 deinterleave, then the drain.
func rootStream(t *testing.T, cfg mp3.EncoderConfig, pcm []byte) []byte {
	t.Helper()
	e, err := mp3.NewEncoder(cfg)
	if err != nil {
		t.Fatalf("NewEncoder: %v", err)
	}
	planar := [][]float32{make([]float32, mp3.FrameSize), make([]float32, mp3.FrameSize)}
	frameBytes := 2 * cfg.Channels * mp3.FrameSize
	var stream []byte
	for off := 0; off+frameBytes <= len(pcm); off += frameBytes {
		deinterleaveS16(planar, pcm[off:], mp3.FrameSize, cfg.Channels)
		if stream, err = e.EncodeFrame(stream, planar); err != nil {
			t.Fatalf("EncodeFrame: %v", err)
		}
	}
	if stream, err = e.EncodeFrame(stream, nil); err != nil {
		t.Fatalf("drain EncodeFrame: %v", err)
	}
	return stream
}

// TestCoderPlumbingParity requires pcm.Config.Coder to reach the root encoder:
// the one-shot stream after its leading tag frame is the stream a root encoder
// with that coder produces from the same samples, for each named coder, and
// the two coders' streams differ (so a pcm that dropped the field could not
// match both).
func TestCoderPlumbingParity(t *testing.T) {
	const kbps = 128
	pcm := coderNoiseS16(5 * mp3.FrameSize)
	streams := map[mp3.Coder][]byte{}
	for _, coder := range []mp3.Coder{mp3.CoderExhaustive, mp3.CoderFast} {
		var out bytes.Buffer
		cfg := Config{SampleRate: 44100, Channels: 2, Bitrate: kbps * 1000, Coder: coder}
		if err := EncodeInterleaved(&out, cfg, pcm); err != nil {
			t.Fatalf("coder %d: EncodeInterleaved: %v", coder, err)
		}
		tag := infoFrameLen(cfg.SampleRate, kbps)
		want := rootStream(t, mp3.EncoderConfig{SampleRate: 44100, Channels: 2, Bitrate: kbps * 1000, Coder: coder}, pcm)
		if got := out.Bytes()[tag:]; !bytes.Equal(got, want) {
			t.Fatalf("coder %d: the pcm stream after the tag frame differs from the root encoder's (%d bytes, want %d)", coder, len(got), len(want))
		}
		streams[coder] = want
	}
	if bytes.Equal(streams[mp3.CoderExhaustive], streams[mp3.CoderFast]) {
		t.Fatal("the coders produce the same stream: the input no longer separates them")
	}
}

// TestCoderPooledReuse requires a pooled Encoder Reset from one coder to
// another to encode as a fresh Encoder with the new coder does, and to switch
// back the same way.
func TestCoderPooledReuse(t *testing.T) {
	pcm := coderNoiseS16(5 * mp3.FrameSize)
	cfgOf := func(coder mp3.Coder) Config {
		return Config{SampleRate: 44100, Channels: 2, Bitrate: 128000, Coder: coder}
	}
	encode := func(e *Encoder) {
		t.Helper()
		if _, err := e.Write(pcm); err != nil {
			t.Fatalf("Write: %v", err)
		}
		if err := e.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
	}
	fresh := func(coder mp3.Coder) []byte {
		t.Helper()
		var out bytes.Buffer
		e, err := NewEncoder(&out, cfgOf(coder))
		if err != nil {
			t.Fatalf("NewEncoder: %v", err)
		}
		encode(e)
		return out.Bytes()
	}
	wantExhaustive, wantFast := fresh(mp3.CoderExhaustive), fresh(mp3.CoderFast)
	if bytes.Equal(wantExhaustive, wantFast) {
		t.Fatal("the coders produce the same stream: the input no longer separates them")
	}

	var first bytes.Buffer
	e, err := NewEncoder(&first, cfgOf(mp3.CoderExhaustive))
	if err != nil {
		t.Fatalf("NewEncoder: %v", err)
	}
	encode(e)
	for _, step := range []struct {
		coder mp3.Coder
		want  []byte
	}{
		{mp3.CoderFast, wantFast},
		{mp3.CoderExhaustive, wantExhaustive},
	} {
		var out bytes.Buffer
		if err := e.Reset(&out, cfgOf(step.coder)); err != nil {
			t.Fatalf("Reset to coder %d: %v", step.coder, err)
		}
		encode(e)
		if !bytes.Equal(out.Bytes(), step.want) {
			t.Fatalf("after Reset to coder %d the stream differs from a fresh Encoder's", step.coder)
		}
	}
}
