package enc

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"

	"github.com/tphakala/go-mp3/internal/testsignal"
)

// burst is one LCG-noise burst of a burstProgram: n samples at amplitude amp
// starting at sample off of frame, on channel ch, or on every channel with
// independent samples when ch is burstEach.
type burst struct {
	frame, ch, off, n int
	amp               float32
}

const burstEach = -1

// burstProgram builds nFrames frames of nch-channel planar input: LCG noise at
// amplitude floor (silence when floor is 0) with the listed bursts written over
// it. Golden-input discipline: stored LCG values and one float32 multiply per
// sample, no libm. The draw order is part of the frozen goldens: the floor is
// drawn first, frame by frame and channel by channel, then the bursts in list
// order (channel by channel for burstEach), all from the one seed.
func burstProgram(seed uint64, nch, nFrames int, floor float32, bursts []burst) [][][]float32 {
	out := make([][][]float32, nFrames)
	for f := range out {
		out[f] = make([][]float32, nch)
		for ch := range nch {
			buf := make([]float32, 1152)
			if floor != 0 {
				for i := range buf {
					buf[i] = float32(testsignal.LCGSigned(&seed)) * floor
				}
			}
			out[f][ch] = buf
		}
	}
	for _, b := range bursts {
		for ch := range nch {
			if b.ch != burstEach && b.ch != ch {
				continue
			}
			for i := b.off; i < b.off+b.n; i++ {
				out[b.frame][ch][i] = float32(testsignal.LCGSigned(&seed)) * b.amp
			}
		}
	}
	return out
}

// shortShapesProgram is a 17-frame stereo program over a quiet noise floor
// whose bursts give the window state machine (blockTypeFor) these short-run
// input shapes: a burst in the first frame, bursts in two consecutive frames,
// a burst on channel 0 only and one on channel 1 only, and, from frame 10 on,
// identical channels with a single burst and then two consecutive ones.
func shortShapesProgram() [][][]float32 {
	const identicalFrom = 10
	p := burstProgram(777, 2, 17, 0.015625, []burst{
		{0, burstEach, 256, 150, 0.875},
		{2, burstEach, 400, 300, 0.875},
		{3, burstEach, 400, 300, 0.875},
		{6, 0, 400, 300, 0.875},
		{8, 1, 400, 300, 0.875},
		{11, 0, 400, 300, 0.875},
		{13, 0, 400, 300, 0.875},
		{14, 0, 400, 300, 0.875},
	})
	for f := identicalFrom; f < len(p); f++ {
		copy(p[f][1], p[f][0])
	}
	return p
}

// clickTrainProgram is silence with a full-scale burst of clickLen samples at
// the start of every granule after the first, independent per channel.
func clickTrainProgram(nch, nFrames int) [][][]float32 {
	const clickLen = 96
	bursts := make([]burst, 0, 2*nFrames)
	for pos := 576; pos+clickLen <= nFrames*1152; pos += 576 {
		bursts = append(bursts, burst{pos / 1152, burstEach, pos % 1152, clickLen, 1.0})
	}
	return burstProgram(5, nch, nFrames, 0, bursts)
}

// transientProgram is nFrames frames of transientSamples: a burst in the first
// 192 samples of every frame and silence elsewhere. The samples come from
// transientSamples (bench_test.go), so a change there moves the hashes of the
// transient rows.
func transientProgram(nch, nFrames int) [][][]float32 {
	seed := uint64(1)
	p := make([][][]float32, nFrames)
	for f := range p {
		p[f] = transientSamples(&seed, nch, 0.8)
	}
	return p
}

// shortPathShape counts, over the coded frames of one encode, the block-type
// shapes the short-path goldens exist to pin.
type shortPathShape struct {
	shortGC int // granule-channels coded as short blocks
	mixed   int // granules whose two channels have different block types
	msShort int // M/S frames holding a short granule
}

// observe adds the frame e coded last.
func (s *shortPathShape) observe(e *Encoder) {
	shortBefore := s.shortGC
	for g := range 2 {
		for ch := range e.nch {
			if e.bt[g][ch] == blockShort {
				s.shortGC++
			}
		}
		if e.nch == 2 && e.bt[g][0] != e.bt[g][1] {
			s.mixed++
		}
	}
	if e.msFrame && s.shortGC > shortBefore {
		s.msShort++
	}
}

// TestEncodeGoldenShortPaths freezes sha256(full encoded stream, drained) for
// programs that drive short-block granules through the allocator: stereo
// short runs, channels with different block types, M/S frames holding short
// granules, short runs that continue or stay short one more granule (the
// blockTypeFor bridge), an attack in the first frame, and bitrates from 32 to
// 320 kbps across the three sample rates. Never re-freeze on an arm64/amd64
// mismatch (a determinism bug to fix).
//
// Each row also asserts the block-type shapes it exists for, read from the
// encoder after every coded frame, so a re-frozen hash cannot hide a program
// that stopped reaching them. The frame coded from the last input is coded
// inside the drain call and is not observed; no shape depends on it.
func TestEncodeGoldenShortPaths(t *testing.T) {
	cases := []struct {
		name   string
		cfg    Config
		frames [][][]float32
		// need holds the least count of each shape the row must reach. Every
		// row must also code a short granule, whatever need.shortGC says.
		wantHex string
		need    shortPathShape
	}{
		{"44100_2ch_128kbps_shapes", Config{SampleRate: 44100, Channels: 2, BitrateKbps: 128}, shortShapesProgram(),
			"574f66e84be2b1b948ed4bfdd13731f443b708dee3d16be00ce356837caa5c80", shortPathShape{mixed: 1, msShort: 1}},
		{"48000_2ch_32kbps_shapes", Config{SampleRate: 48000, Channels: 2, BitrateKbps: 32}, shortShapesProgram(),
			"956f34fc361f7da83cffd12b78618f0b983d5dbf69a52350026e8a7044f34502", shortPathShape{mixed: 1, msShort: 1}},
		{"32000_2ch_64kbps_shapes", Config{SampleRate: 32000, Channels: 2, BitrateKbps: 64}, shortShapesProgram(),
			"6fee3dee403727d4073015bf032b6b49f021bb308a48ae521a9d30648ae62bb9", shortPathShape{mixed: 1, msShort: 1}},
		{"48000_2ch_320kbps_clicks", Config{SampleRate: 48000, Channels: 2, BitrateKbps: 320}, clickTrainProgram(2, 8),
			"14590e06bf717e30a73f00f38bd0bfcc1837f00e86817342bc5e3df726503be5", shortPathShape{msShort: 1}},
		{"44100_1ch_320kbps_clicks", Config{SampleRate: 44100, Channels: 1, BitrateKbps: 320}, clickTrainProgram(1, 8),
			"48cf96f94e27c4c481f7841ac8bc0c07dfbb03ff4f55d086021d2c06d5993be4", shortPathShape{}},
		{"48000_2ch_32kbps_transient", Config{SampleRate: 48000, Channels: 2, BitrateKbps: 32}, transientProgram(2, 8),
			"2201bd5d98093a131eaf1f639401842946b90dffad82c0607efff1ab9f804e51", shortPathShape{msShort: 1}},
		{"44100_1ch_64kbps_transient", Config{SampleRate: 44100, Channels: 1, BitrateKbps: 64}, transientProgram(1, 8),
			"475efeaae6ce53b0b066116e2aafde653a3e953ef6e59c102dc6a3908da79860", shortPathShape{}},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := mustEncoder(t, c.cfg)
			var stream []byte
			var shape shortPathShape
			for f, fr := range c.frames {
				coded := e.frames
				var err error
				stream, err = e.EncodeFrame(stream, fr)
				if err != nil {
					t.Fatalf("frame %d: EncodeFrame: %v", f, err)
				}
				if e.frames == coded+1 {
					shape.observe(e)
				}
			}
			stream, err := e.EncodeFrame(stream, nil) // drain
			if err != nil {
				t.Fatalf("drain: EncodeFrame: %v", err)
			}

			sum := sha256.Sum256(stream)
			if got := hex.EncodeToString(sum[:]); got != c.wantHex {
				t.Errorf("sha256 = %s, want %s", got, c.wantHex)
			}
			t.Logf("shape: %+v", shape)
			if shape.shortGC == 0 {
				t.Errorf("no short granule coded: the row no longer reaches the short-block path")
			}
			if shape.mixed < c.need.mixed {
				t.Errorf("no granule with mismatched channel block types")
			}
			if shape.msShort < c.need.msShort {
				t.Errorf("no M/S frame with a short granule")
			}
		})
	}
}
