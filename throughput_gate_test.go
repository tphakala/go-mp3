package mp3_test

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"testing"
	"time"

	mp3 "github.com/tphakala/go-mp3"
	"github.com/tphakala/go-mp3/internal/quality"
	"github.com/tphakala/go-mp3/internal/testsignal"
)

// The throughput gate measures encode speed as a realtime factor (seconds of
// audio per second of wall time) on a few deterministic programs and fails
// when one falls under its floor. An encoder slower than realtime cannot keep
// up with live capture, and nothing else in CI measures speed: the test suite
// uses short clips under a long timeout and the quality gate measures quality
// only. It runs in its own CI step (MP3_THROUGHPUT_GATE=1, `go test . -run
// TestThroughputGate -p 1`) so no other package's tests compete for CPU.

const (
	throughputAudioSeconds = 3
	// throughputAttempts is the number of tries per program; a program passes
	// when any attempt meets its floor, which damps shared-runner noise.
	throughputAttempts = 2
)

// Realtime-factor floors, chosen from measurements of the exhaustive coder on
// real hardware at main (95f79ed), 3 s programs, run one at a time (nuc7: amd64; rpi5:
// Cortex-A76 arm64):
//
//	program      nuc7    rpi5
//	tonal        21.9x   12.0x
//	tone+noise    0.38x   0.16x
//	transient     1.21x   0.54x
//	noise 32k     0.33x   0.13x
//
// A healthy encoder should keep at least 2x margin over a floor on a noisy
// 2-vCPU runner, and the known-slow programs should miss their floor by at
// least 2x:
//   - floorTonal: 3x leaves 4x margin to rpi5 (12x) and 7x to nuc7.
//   - floorDense: 1x is the live-capture bound (slower than realtime cannot
//     keep up). Tone+noise and noise miss it by 2.6x or more on nuc7 and 6x
//     or more on rpi5.
//   - floorTransient: 2.5x. Transient is the lightest dense program (1.21x on
//     nuc7), so a 1x floor would pass there. 2.5x misses by 2.1x on nuc7 and
//     4.6x on rpi5. The healthy-encoder margin for it is NOT MEASURED, since
//     no healthy build exists to measure; tonal is the only program known to
//     run well above its floor.
const (
	floorTonal     = 3.0
	floorDense     = 1.0
	floorTransient = 2.5
)

type throughputProgram struct {
	name string
	cfg  mp3.EncoderConfig // Coder left zero: the gate runs every program under each coder
	// gen returns planar samples for n frames per channel.
	gen   func(sampleRate, nSamples int) [][]float32
	floor float64
}

func throughputPrograms() []throughputProgram {
	stereo128k := mp3.EncoderConfig{SampleRate: 44100, Channels: 2, Bitrate: 128000}
	return []throughputProgram{
		{
			name:  "tonal_stereo_128k_44100",
			cfg:   stereo128k,
			gen:   genTonal,
			floor: floorTonal,
		},
		{
			name:  "tone_noise_stereo_128k_44100",
			cfg:   stereo128k,
			gen:   genToneNoise,
			floor: floorDense,
		},
		{
			name:  "transient_stereo_128k_44100",
			cfg:   stereo128k,
			gen:   genTransient,
			floor: floorTransient,
		},
		{
			name:  "noise_stereo_32k_48000",
			cfg:   mp3.EncoderConfig{SampleRate: 48000, Channels: 2, Bitrate: 32000},
			gen:   genNoise,
			floor: floorDense,
		},
		{
			// Dense mono at a low rate: the rate loop dominates, as on loud
			// mono recordings.
			name:  "pink_noise_mono_64k_48000",
			cfg:   mp3.EncoderConfig{SampleRate: 48000, Channels: 1, Bitrate: 64000},
			gen:   genPinkNoise,
			floor: floorDense,
		},
	}
}

func f64to32(x []float64) []float32 {
	out := make([]float32, len(x))
	for i, v := range x {
		out[i] = float32(v)
	}
	return out
}

func genTonal(sr, n int) [][]float32 {
	return [][]float32{
		f64to32(testsignal.MultiTone(sr, n, 0, 0.5)),
		f64to32(testsignal.MultiTone(sr, n, 0.7, 0.5)),
	}
}

func genToneNoise(sr, n int) [][]float32 {
	out := genTonal(sr, n)
	seed := uint64(0x70E01E)
	for _, ch := range out {
		for i := range ch {
			ch[i] += float32(testsignal.LCGSigned(&seed) * 0.02)
		}
	}
	return out
}

func genTransient(sr, n int) [][]float32 {
	l := testsignal.ToneClick(sr, n, testsignal.ClickPeriodFrames, testsignal.ClickBurstFrames)
	r := testsignal.ToneClick(sr, n, testsignal.ClickPeriodFrames, testsignal.ClickBurstFrames)
	return [][]float32{l, r}
}

func genPinkNoise(sr, n int) [][]float32 {
	p, ok := quality.ProgramByName("pink-noise")
	if !ok || p.Channels != 1 {
		panic("throughput gate: the pink-noise program is missing or not mono")
	}
	return [][]float32{f64to32(p.Gen(sr, n)[0])}
}

func genNoise(_, n int) [][]float32 {
	l, r := testsignal.DecorrelatedNoise(n)
	return [][]float32{l, r}
}

// encodeWithin encodes planar samples frame by frame, then drains the encoder
// (the nil call that codes the frame held back for lookahead and flushes the
// stream), and aborts as soon as budget is exceeded. It returns the frames
// finished within budget, the total and the elapsed time; done equals total
// only when every frame, drain included, finished within budget.
func encodeWithin(cfg mp3.EncoderConfig, samples [][]float32, budget time.Duration) (done, total int, elapsed time.Duration, err error) {
	enc, err := mp3.NewEncoder(cfg)
	if err != nil {
		return 0, 0, 0, err
	}
	n := len(samples[0])
	total = (n + mp3.FrameSize - 1) / mp3.FrameSize
	var dst []byte
	chunk := make([][]float32, len(samples))
	start := time.Now()
	for f := range total {
		lo, hi := f*mp3.FrameSize, min((f+1)*mp3.FrameSize, n)
		for c := range samples {
			chunk[c] = samples[c][lo:hi]
		}
		if dst, err = enc.EncodeFrame(dst[:0], chunk); err != nil {
			return done, total, time.Since(start), err
		}
		if elapsed = time.Since(start); elapsed > budget {
			return done, total, elapsed, nil
		}
		done++
	}
	// The encoder holds the last frame for lookahead; only the drain codes it,
	// so its cost belongs inside the timed region.
	// A failed or over-budget drain leaves the held frame uncoded, so it does
	// not count as done.
	if _, err = enc.EncodeFrame(dst[:0], nil); err != nil {
		return max(done-1, 0), total, time.Since(start), err
	}
	if elapsed = time.Since(start); elapsed > budget {
		return max(done-1, 0), total, elapsed, nil
	}
	return done, total, elapsed, nil
}

func TestThroughputGate(t *testing.T) {
	if os.Getenv("MP3_THROUGHPUT_GATE") == "" {
		t.Skip("set MP3_THROUGHPUT_GATE=1 to run the encoder throughput gate")
	}
	for _, p := range throughputPrograms() {
		for _, c := range testCoders {
			name := p.name + "_" + c.name
			t.Run(name, func(t *testing.T) {
				cfg := p.cfg
				cfg.Coder = c.coder
				n := throughputAudioSeconds * cfg.SampleRate
				samples := p.gen(cfg.SampleRate, n)
				// Budget is the wall time a floor-speed encoder would need, so a
				// failing program costs about that long instead of its full run.
				budget := time.Duration(float64(throughputAudioSeconds) / p.floor * float64(time.Second))
				var last string
				for attempt := 1; attempt <= throughputAttempts; attempt++ {
					done, total, elapsed, err := encodeWithin(cfg, samples, budget)
					if err != nil {
						t.Fatalf("encode: %v", err)
					}
					if done == total {
						t.Logf("%s: attempt %d: %d frames in %v, realtime factor %.2fx (floor %.2fx)",
							name, attempt, total, elapsed.Round(time.Millisecond),
							throughputAudioSeconds/elapsed.Seconds(), p.floor)
						return
					}
					last = fmt.Sprintf("%s: attempt %d aborted: %d of %d frames encoded in %v, over the %v budget for the %.2fx realtime floor",
						name, attempt, done, total, elapsed.Round(time.Millisecond), budget.Round(time.Millisecond), p.floor)
					t.Log(last)
				}
				t.Errorf("encoder below the realtime floor on every attempt: %s", last)
			})
		}
	}
}

// fastSpeedupSeconds is the length of the programs TestThroughputGateCoderSpeedup
// encodes. They are longer than the gate's 3 s programs because the comparison
// is a ratio of two short times, which a pause on a shared runner distorts.
const fastSpeedupSeconds = 10

// fastSpeedupPrograms are the dense programs TestThroughputGateCoderSpeedup
// compares the coders on, each with the least ratio of CoderExhaustive's encode
// time to CoderFast's it accepts: the rate loop is most of their cost. The
// ratios are a tripwire for the fast coder losing its advantage on dense input,
// set well under the 2.5x to 10.9x the arm64 development host measured across
// these programs on 10 s encodes (two runs on a busy host, the lowest ratio on
// the transient program), with room for a shared runner and for amd64,
// which is NOT MEASURED; they are not the speed claim the README makes.
var fastSpeedupPrograms = []struct {
	name       string
	minSpeedup float64
}{
	{"tone_noise_stereo_128k_44100", 1.7},
	{"transient_stereo_128k_44100", 1.3},
	{"pink_noise_mono_64k_48000", 1.7},
}

// TestThroughputGateCoderSpeedup requires CoderFast to encode each program in
// fastSpeedupPrograms at least its minSpeedup times faster than CoderExhaustive.
// Each coder encodes the whole program, the two alternate, and the best of two
// runs per coder is compared, which damps shared-runner noise.
func TestThroughputGateCoderSpeedup(t *testing.T) {
	if os.Getenv("MP3_THROUGHPUT_GATE") == "" {
		t.Skip("set MP3_THROUGHPUT_GATE=1 to run the encoder throughput gate")
	}
	all := throughputPrograms()
	for _, fp := range fastSpeedupPrograms {
		t.Run(fp.name, func(t *testing.T) {
			i := slices.IndexFunc(all, func(p throughputProgram) bool { return p.name == fp.name })
			if i < 0 {
				t.Fatalf("no throughput program named %s", fp.name)
			}
			p := all[i]
			samples := p.gen(p.cfg.SampleRate, fastSpeedupSeconds*p.cfg.SampleRate)
			best := map[mp3.Coder]time.Duration{}
			for range 2 {
				for _, c := range testCoders {
					cfg := p.cfg
					cfg.Coder = c.coder
					done, total, elapsed, err := encodeWithin(cfg, samples, time.Hour)
					if err != nil || done != total {
						t.Fatalf("%s: encoded %d of %d frames: %v", c.name, done, total, err)
					}
					if b, ok := best[c.coder]; !ok || elapsed < b {
						best[c.coder] = elapsed
					}
				}
			}
			speedup := best[mp3.CoderExhaustive].Seconds() / best[mp3.CoderFast].Seconds()
			t.Logf("%s: exhaustive %v, fast %v, speedup %.2fx (floor %.2fx)", fp.name,
				best[mp3.CoderExhaustive].Round(time.Millisecond), best[mp3.CoderFast].Round(time.Millisecond), speedup, fp.minSpeedup)
			if speedup < fp.minSpeedup {
				t.Errorf("CoderFast is %.2fx faster than CoderExhaustive on %s, want at least %.2fx", speedup, fp.name, fp.minSpeedup)
			}
		})
	}
}

// throughputGateActivationRe matches the ci.yml step that runs the gate: a
// `- run:` line naming TestThroughputGate directly followed by an env block
// that sets MP3_THROUGHPUT_GATE to 1. Tying the env to that run line means
// the guard also fails when the env moves to another step or job (the gate
// would then time the encoder next to other tests) or when the run line stops
// selecting the gate. It assumes the run and env keys are adjacent, in that
// order; update it if the step is reshaped.
var throughputGateActivationRe = regexp.MustCompile(
	`(?m)^[ \t]*- run:[^\n]*TestThroughputGate[^\n]*\n[ \t]*env:[ \t\r]*\n[ \t]*MP3_THROUGHPUT_GATE:[ \t]*['"]?1['"]?[ \t\r]*$`)

// TestThroughputGateActivatedInCI fails when ci.yml stops setting
// MP3_THROUGHPUT_GATE=1, which would leave TestThroughputGate skipping in CI.
func TestThroughputGateActivatedInCI(t *testing.T) {
	path := filepath.Join(".github", "workflows", "ci.yml")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if !throughputGateActivationRe.Match(b) {
		t.Fatalf("%s no longer sets MP3_THROUGHPUT_GATE=1 on the step that runs TestThroughputGate: the encoder throughput gate "+
			"(TestThroughputGate) would silently skip in CI. Restore the env, or update "+
			"throughputGateActivationRe if the activation intentionally moved.", path)
	}
}

// TestEncodeWithinCountsOverBudgetFrameAsAbort pins that a frame finishing
// after the budget is not counted as done, so a run whose final frame crosses
// the budget is reported as aborted rather than complete.
func TestEncodeWithinCountsOverBudgetFrameAsAbort(t *testing.T) {
	cfg := mp3.EncoderConfig{SampleRate: 44100, Channels: 2, Bitrate: 128000}
	samples := genTonal(cfg.SampleRate, mp3.FrameSize) // one frame, so the first frame is the last
	done, total, _, err := encodeWithin(cfg, samples, time.Nanosecond)
	if err != nil {
		t.Fatalf("encodeWithin: %v", err)
	}
	if total != 1 || done != 0 {
		t.Fatalf("done/total = %d/%d for a single frame over a 1ns budget, want 0/1", done, total)
	}
}

func TestThroughputGateActivationRe(t *testing.T) {
	cases := []struct {
		name, yml string
		want      bool
	}{
		{"gate step", "      - run: go test . -run 'TestThroughputGate' -count=1\n        env:\n          MP3_THROUGHPUT_GATE: '1'\n", true},
		{"env moved to the main step", "      - run: go test ./... -timeout 20m\n        env:\n          MP3_THROUGHPUT_GATE: '1'\n", false},
		{"gate step run line no longer selects the gate", "      - run: go test . -run 'TestOther' -count=1\n        env:\n          MP3_THROUGHPUT_GATE: '1'\n", false},
		{"gate step lost its env", "      - run: go test . -run 'TestThroughputGate' -count=1\n      - run: go vet ./...\n", false},
		{"step commented out", "      # - run: go test . -run 'TestThroughputGate'\n      #   env:\n      #     MP3_THROUGHPUT_GATE: '1'\n", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := throughputGateActivationRe.MatchString(c.yml); got != c.want {
				t.Fatalf("match = %v, want %v for:\n%s", got, c.want, c.yml)
			}
		})
	}
}
