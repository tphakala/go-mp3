package enc

import (
	"fmt"
	"math"
	"slices"
	"testing"
)

// changeProgram is one side of a program change; at is a sample by channel and by position
// and time from the program's own start.
type changeProgram struct {
	name string
	kind programKind
	at   func(ch, i int, t float64) float64
}

type programKind int

const (
	varied      programKind = iota
	faint                   // no band is over its threshold
	steadyNoise             // loud, and at a low bitrate a frame of it takes every bit
)

const loudMusic = "loud music"

// changePrograms are the programs TestProgramChanges puts in every order: what takes the
// allocator's state to its ends, and what shows it. The faint ones only come before others.
func changePrograms() []changeProgram {

	coloured := func(ch, i int) (v float64) { // falls by 20 dB to the top
		g := 0.1
		for k := range 16 {
			v += float64(g * whiteAt(ch, i-k))
			g *= 0.82
		}
		return v
	}
	music := func(ch, i int, t float64) float64 {
		v := float64(0.04 * coloured(ch, i))
		for n, f0 := range [3]float64{196, 247, 330} {
			since := math.Mod(t+float64(0.13*float64(n)), 0.4)
			for h := 1; h <= 8; h++ {
				v += float64(0.12 / float64(h) * math.Exp(-since*float64(3+h)) * math.Sin(float64(2*math.Pi*f0*float64(h)*t)+float64(ch*n)))
			}
		}
		return v
	}
	const fade = 0.8 // seconds
	return []changeProgram{
		{"silence", faint, func(int, int, float64) float64 { return 0 }},
		{"1 LSB noise", faint, func(ch, i int, _ float64) float64 { return math.Round(whiteAt(ch, i)) / 32768 }},
		{"quiet noise", faint, func(ch, i int, _ float64) float64 { return 1e-4 * whiteAt(ch, i) }},
		{"loud noise", steadyNoise, func(ch, i int, _ float64) float64 { return 0.5 * whiteAt(ch, i) }},
		{"coloured noise", steadyNoise, func(ch, i int, _ float64) float64 { return coloured(ch, i) }},
		{"steady tone", varied, func(_, _ int, t float64) float64 { return 0.5 * math.Sin(2*math.Pi*1000*t) }},
		{"clicks", varied, func(_, i int, _ float64) float64 { return 0.5 * float64(max(0, 1-i%3001)) }},
		{"bursts", varied, func(ch, i int, _ float64) float64 {
			if i%12000 < 3000 {
				return 0.5 * whiteAt(ch, i)
			}
			return 0
		}},
		{loudMusic, varied, music},
		{"quiet music", varied, func(ch, i int, t float64) float64 { return 0.003 * music(ch, i, t) }},
		{"one channel", varied, func(ch, i int, t float64) float64 { return music(0, i, t) * float64(1-ch) }},
		{"fade out", varied, func(ch, i int, t float64) float64 { return music(ch, i, t) * math.Pow(10, -5*min(1, t/fade)) }},
		{"fade in", varied, func(ch, i int, t float64) float64 { return music(ch, i, t) * math.Pow(10, 5*(min(1, t/fade)-1)) }},
	}
}

// codedFrame is what became of the long granules of one frame (a short granule has
// other bands).
type codedFrame struct {
	ratio         float64 // noise over threshold, summed over the bands
	bands         int
	audible, lost int     // bands with more energy than their threshold, and those of them without a coded line
	fac           float64 // the running factor after the frame
}

// encodeChange encodes lead frames of a and then frames of b, both held as samples by
// channel, and calls each after every coded frame of b, counted from 0.
func encodeChange(t *testing.T, cfg Config, a, b [][]float64, lead, frames int, each func(e *Encoder, frame int)) {
	t.Helper()
	e := mustEncoder(t, cfg)
	encodeFrames(t, e, lead+frames+1, func(ch, i int) float64 {
		if i < lead*1152 {
			return a[ch][i]
		}
		return b[ch][i-lead*1152]
	}, func(frame int) {
		if frame >= lead {
			each(e, frame-lead)
		}
	})
}

// codeFrames encodes lead frames of a and then frames of b, both held as samples by
// channel, and returns what became of the frames of b.
func codeFrames(t *testing.T, cfg Config, a, b [][]float64, lead, frames int) []codedFrame {
	t.Helper()
	out := make([]codedFrame, 0, frames)
	encodeChange(t, cfg, a, b, lead, frames, func(e *Encoder, _ int) {
		f := codedFrame{fac: e.alloc.fac}
		for i := range 2 * e.nch {
			g, ch := i/e.nch, i%e.nch
			gc, xr, xmin := &e.gr[g][ch], &e.xr[g][ch], &e.xminXr[g][ch]
			if gc.lay.short {
				continue
			}
			noise := codedNoise(e, g, ch)
			line := 0
			for b := range gc.lay.nScf {
				energy, coded := 0.0, false
				for end := line + gc.lay.width[b]; line < end; line++ {
					energy += float64(xr[line] * xr[line])
					coded = coded || gc.ix[line] != 0
				}
				f.ratio += noise[b] / xmin[b]
				f.bands++
				if energy > xmin[b] {
					f.audible++
					if !coded {
						f.lost++
					}
				}
			}
		}
		out = append(out, f)
	})
	return out
}

// judge returns the mean noise-to-mask ratio of the frames in dB, where a frame 6 dB below
// its thresholds is as good as one below that, and the share of their audible bands that
// are lost, as if there were at least four a frame: one of a few is no trend.
func judge(frames []codedFrame) (nmr, lost float64) {
	audible := 4 * len(frames)
	n := 0
	for _, f := range frames {
		nmr += max(10*math.Log10(f.ratio/float64(max(f.bands, 1))+1e-9), -6) / float64(len(frames))
		lost += float64(f.lost)
		n += f.audible
	}
	return nmr, lost / float64(max(audible, n))
}

// programSamples returns n samples of p by channel.
func programSamples(p changeProgram, cfg Config, n int) [][]float64 {
	samples := make([][]float64, cfg.Channels)
	for ch := range samples {
		samples[ch] = make([]float64, n)
		for i := range samples[ch] {
			samples[ch][i] = p.at(ch, i, float64(i)/float64(cfg.SampleRate))
		}
	}
	return samples
}

// TestProgramChanges bounds what the state one program leaves in the allocator costs the
// next. From the 12th frame after a change (0.27 s at 48 kHz, 0.45 s at 32 kHz) a program
// is compared with its coding by a new Encoder and by one that codes it all along, and may
// be worse than the worse of them by this much: a mean noise-to-mask ratio 3.5 dB higher,
// and of its bands louder than their threshold a tenth more without a coded line. Below
// 60 kbps a channel, where a frame cannot hold all of them in any order, it may be three
// tenths. The factor may not be at a limit where theirs is not near it, unless a frame holds
// more bits than the fields of its granule-channels: then loud noise takes the
// factor of any Encoder down to its floor, only later when it starts higher.
func TestProgramChanges(t *testing.T) {
	const lead, settled, frames = 40, 12, 24
	programs := changePrograms()
	for _, cfg := range []Config{
		{44100, 1, 32}, {48000, 1, 32}, {32000, 1, 40}, {44100, 2, 32}, {48000, 2, 48}, {44100, 2, 64}, {44100, 2, 96},
		{32000, 1, 64}, {48000, 1, 96}, {48000, 2, 128}, {32000, 2, 128}, {44100, 1, 320}, {48000, 2, 320},
	} {
		t.Run(fmt.Sprintf("%d_%dch_%dkbps", cfg.SampleRate, cfg.Channels, cfg.BitrateKbps), func(t *testing.T) {
			t.Parallel()
			more := 0.1
			if cfg.BitrateKbps/cfg.Channels*44100 < 60*cfg.SampleRate {
				more = 0.3
			}
			unfillable := cfg.BitrateKbps*1000*1152/cfg.SampleRate > 2*cfg.Channels*maxPart23Length
			samples := make([][][]float64, len(programs))
			for p := range programs {
				samples[p] = programSamples(programs[p], cfg, (lead+frames+1)*1152)
			}
			for b := range programs {
				if programs[b].kind == faint {
					continue
				}
				fresh := codeFrames(t, cfg, nil, samples[b], 0, frames)
				along := codeFrames(t, cfg, samples[b], samples[b], lead, frames)
				freshNMR, freshLost := judge(fresh[settled:])
				alongNMR, alongLost := judge(along[settled:])
				for a := range programs {
					if a == b {
						continue
					}
					got := codeFrames(t, cfg, samples[a], samples[b], lead, frames)
					nmr, lost := judge(got[settled:])
					if nmr > max(freshNMR, alongNMR)+3.5 || lost > max(freshLost, alongLost)+more {
						t.Errorf("%s after %s: noise to mask %.1f dB and %.2f of the audible bands lost, of a new encoder %.1f dB and %.2f, all along %.1f dB and %.2f",
							programs[b].name, programs[a].name, nmr, lost, freshNMR, freshLost, alongNMR, alongLost)
					}
					fac, was, all := got[frames-1].fac, fresh[frames-1].fac, along[frames-1].fac
					if fac >= facCeil && max(was, all) < facCeil-30 || fac <= facFloor && min(was, all) > facFloor+30 && !unfillable {
						t.Errorf("%s after %s: the factor is at its limit %v, want %.1f or %.1f", programs[b].name, programs[a].name, fac, was, all)
					}
				}
			}
		})
	}
}

// TestSoundAfterSilence requires noise that follows silence to keep its audible bands from
// the third frame on, at a bitrate that leaves nothing to spare. Its first frame is the first
// one of the stream with a line, and has to find the factor: that of a new stream is
// more than ten gain steps too low, and its presence level loses up to 0.16 of the audible bands.
func TestSoundAfterSilence(t *testing.T) {
	const lead, frames = 40, 12
	for _, p := range changePrograms() {
		if p.kind != steadyNoise {
			continue
		}
		for rate := range srIndexForRate {
			cfg := Config{SampleRate: rate, Channels: 1, BitrateKbps: 32}
			silence := [][]float64{make([]float64, lead*1152)}
			got := codeFrames(t, cfg, silence, programSamples(p, cfg, (frames+1)*1152), lead, frames)
			if _, lost := judge(got[2:]); lost > 0.1 {
				t.Errorf("%s, %d Hz: %.2f of the audible bands are lost", p.name, rate, lost)
			}
		}
	}
}

// TestStarvedFramesStayWhole requires loud programs to keep more than one of a frame's four
// granule-channels coded at bitrates where the reservoir runs empty after a program change.
// The few bands such a frame can afford come and go at one gain step, and in some frames of
// loud noise the running factor asks for a band of one granule-channel alone.
// Up to 30 of a configuration's 1560 frames may be starved, 2 percent, and at most 17 are.
func TestStarvedFramesStayWhole(t *testing.T) {
	const lead, frames, most = 40, 40, 30
	programs := changePrograms()
	for _, kbps := range []int{32, 40} {
		for rate := range srIndexForRate {
			cfg := Config{SampleRate: rate, Channels: 2, BitrateKbps: kbps}
			t.Run(fmt.Sprintf("%d_%dkbps", rate, kbps), func(t *testing.T) {
				t.Parallel()
				alone, pairs := 0, ""
				for _, b := range programs {
					if b.kind != steadyNoise && b.name != loudMusic {
						continue
					}
					after := programSamples(b, cfg, (frames+1)*1152)
					for _, a := range programs {
						if n := loneGranules(t, cfg, programSamples(a, cfg, lead*1152), after, lead, frames); n > 0 {
							alone += n
							pairs += fmt.Sprintf("\n%s after %s: %d", b.name, a.name, n)
						}
					}
				}
				if alone > most {
					t.Errorf("%d frames with at most one granule-channel coded, want at most %d:%s", alone, most, pairs)
				}
			})
		}
	}
}

// TestNoiseAfterLouderNoise requires loud noise to keep more than one granule-channel of a
// frame coded after noise 24 dB louder: that masks it for some frames (loudFade), not for the
// seconds in which the running energy still holds it, which cost 35 of the 199 frames.
func TestNoiseAfterLouderNoise(t *testing.T) {
	const lead, frames, most = 60, 200, 10
	cfg := Config{SampleRate: 48000, Channels: 2, BitrateKbps: 32}
	noise := func(level float64, n int) [][]float64 {
		p := changeProgram{at: func(ch, i int, _ float64) float64 { return level * whiteAt(ch, i) }}
		return programSamples(p, cfg, n*1152)
	}
	if alone := loneGranules(t, cfg, noise(1, lead), noise(0.063, frames+1), lead, frames); alone > most {
		t.Errorf("%d of %d frames with at most one granule-channel coded, want at most %d", alone, frames-1, most)
	}
}

// TestScaleShare bounds the part of a stream's bits that go to scalefactors where they are
// dearest: 0.21 of those of music at 32 kbps stereo, and about half when no frame goes without them.
func TestScaleShare(t *testing.T) {
	cfg := Config{SampleRate: 48000, Channels: 2, BitrateKbps: 32}
	programs := changePrograms()
	music := programs[slices.IndexFunc(programs, func(p changeProgram) bool { return p.name == loudMusic })]
	e := mustEncoder(t, cfg)
	scale, all := 0, 0
	encodeFrames(t, e, 120, func(ch, i int) float64 { return music.at(ch, i, float64(i)/float64(cfg.SampleRate)) }, func(int) {
		for i := range 4 {
			gc := &e.gr[i/2][i%2]
			scale += gc.part2Bits
			all += gc.part23Length
		}
	})
	if share := float64(scale) / float64(all); share > 0.3 {
		t.Errorf("scalefactors take %.2f of the bits, want at most 0.3", share)
	}
}

// loneGranules encodes lead frames of before and then frames of after, and returns in how many
// of these but the first at most one of the four granule-channels is coded.
func loneGranules(t *testing.T, cfg Config, before, after [][]float64, lead, frames int) (alone int) {
	t.Helper()
	encodeChange(t, cfg, before, after, lead, frames, func(e *Encoder, frame int) {
		coded := 0
		for i := range 4 {
			if e.gr[i/2][i%2].ri.bits > 0 {
				coded++
			}
		}
		if frame > 0 && coded < 2 {
			alone++
		}
	})
	return alone
}
