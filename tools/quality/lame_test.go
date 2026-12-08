package main

import (
	"context"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	mp3 "github.com/tphakala/go-mp3"
	"github.com/tphakala/go-mp3/internal/quality"
)

func TestPerceptualScoreCache(t *testing.T) {
	dir, cacheDir := t.TempDir(), t.TempDir()
	bin := writeFakeBin(t, dir, "visqol", `if [ "$1" = --version ]; then echo "$VERSION"; exit 0; fi
echo x >> calls
echo "MOS-LQO: $(wc -l < calls).375"`)
	for _, step := range []struct {
		version, ref, deg string
		calls             int
	}{
		{"v1", "a", "b", 1},
		{"v1", "a", "b", 1}, // same score, no process
		{"v1", "a", "c", 2},
		{"v1", "d", "c", 3},
		{"v2", "d", "c", 4},
		{"visqol", "d", "c", 5},
		{"visqol", "d", "c", 5}, // the digest identifies a build that prints only its name
	} {
		t.Setenv("VERSION", step.version)
		for wav, contents := range map[string]string{"ref.wav": step.ref, "deg.wav": step.deg} {
			if err := os.WriteFile(filepath.Join(dir, wav), []byte(contents), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		tl := tools{scorers: &scorers{visqol: bin}}
		if err := tl.enableCache(t.Context(), cacheDir); err != nil {
			t.Fatal(err)
		}
		score, err := runVisqol(t.Context(), tl, dir, "ref.wav", "deg.wav", 48000)
		if want := float64(step.calls) + 0.375; err != nil || score != want {
			t.Fatalf("%+v: score %v, want %v, err %v", step, score, want, err)
		}
	}
}

func TestScoreCacheUnusableDir(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := (&scorers{}).enableCache(t.Context(), filepath.Join(file, "cache")); err == nil {
		t.Fatal("enableCache under a regular file: want an error")
	}
}

// TestFirstVersionLineLeakedChild: a --version probe that times out while a
// child it spawned still holds stdout must return, not wait for the child.
// The score cache probes user-supplied scorer wrappers this way at setup.
func TestFirstVersionLineLeakedChild(t *testing.T) {
	bin := writeFakeBin(t, t.TempDir(), "scorer", "sleep 60 &\nexec sleep 60")
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	done := make(chan string, 1)
	go func() { done <- firstVersionLine(ctx, bin, "--version") }()
	select {
	case got := <-done:
		if got != unknownVersion {
			t.Fatalf("version %q, want %q", got, unknownVersion)
		}
	case <-time.After(toolWaitDelay + 10*time.Second):
		t.Fatal("firstVersionLine blocked on a child holding stdout")
	}
}

// TestProbeOutputLeakedChildAfterExit: a setup probe or a tool run whose
// binary prints its answer and exits 0, leaving a child that still holds
// stdout, keeps that answer. The child writes in a loop, so it dies of
// SIGPIPE within about a second of the pipe closing.
func TestProbeOutputLeakedChildAfterExit(t *testing.T) {
	bin := writeFakeBin(t, t.TempDir(), "tool", "echo v1\n(while echo; do sleep 1; done) &")
	runDir := t.TempDir()
	type result struct {
		version, out string
		err          error
	}
	done := make(chan result, 1)
	go func() {
		version := firstVersionLine(t.Context(), bin, "--version")
		out, err := runTool(t.Context(), runDir, bin)
		done <- result{version, out, err}
	}()
	select {
	case r := <-done:
		if r.version != "v1" {
			t.Fatalf("version %q, want v1", r.version)
		}
		if r.err != nil || len(r.out) < 3 || r.out[:3] != "v1\n" {
			t.Fatalf("runTool output %q, err %v; want v1 and no error", r.out, r.err)
		}
	case <-time.After(time.Minute):
		t.Fatal("a leaked child holding stdout blocked the probe or the tool run")
	}
}

// TestScoreCacheUnwritableDir: an existing cache directory the process
// cannot write is a setup error, not a cache that silently stores nothing.
func TestScoreCacheUnwritableDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("directory mode bits do not stop writes on Windows")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if f, err := os.CreateTemp(dir, "probe"); err == nil {
		_ = f.Close()
		_ = os.Remove(f.Name())
		t.Skip("mode bits do not stop this user writing (root)")
	}
	if err := (&scorers{}).enableCache(t.Context(), dir); err == nil {
		t.Fatal("enableCache on an unwritable directory: want an error")
	}
}

// requireLame skips (or, under MP3_REQUIRE_LAME=1, fails) when the lame
// binary is missing: the MP3_REQUIRE_COMPAT convention of the compat gate.
func requireLame(t *testing.T) string {
	t.Helper()
	path, err := exec.LookPath("lame")
	if err != nil {
		if os.Getenv("MP3_REQUIRE_LAME") != "" {
			t.Fatalf("lame not found on PATH and MP3_REQUIRE_LAME=1: %v", err)
		}
		t.Skipf("lame not found on PATH (set MP3_REQUIRE_LAME=1 to require it): %v", err)
	}
	return path
}

// caseRef builds a program's reference via the same genRef the grid uses, for
// tests that drive runCase directly rather than through buildJobs.
func caseRef(spec caseSpec) [][]float64 {
	return genRef(spec.Program, spec.SampleRate, spec.Seconds)
}

// lameTools is a tools value whose reference is the given lame binary, with no
// external perceptual tools.
func lameTools(lame string) tools {
	return tools{ref: refEncoder{kind: refLameBinary, bin: lame}}
}

// TestQualityHarnessLame runs one real case end to end: both encoders, pcm
// decode, alignment, metrics. It pins the two alignment facts the harness
// relies on (go-mp3's tagless stream lands at mp3.TotalDelay; LAME's tagged
// stream is gapless-trimmed by pcm to lag 0) and sanity-bounds the metrics.
func TestQualityHarnessLame(t *testing.T) {
	lame := requireLame(t)
	tl := lameTools(lame)
	prog, ok := quality.ProgramByName("tone-click")
	if !ok {
		t.Fatal("tone-click program missing")
	}
	spec := caseSpec{Program: prog, SampleRate: 44100, Kbps: 128, Seconds: 2}
	res, err := runCase(t.Context(), tl, t.TempDir(), spec, caseRef(spec), false, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if res.GoMP3.Lag != mp3.TotalDelay {
		t.Fatalf("go-mp3 lag = %d, want mp3.TotalDelay %d", res.GoMP3.Lag, mp3.TotalDelay)
	}
	if res.LAME.Lag != 0 {
		t.Fatalf("lame lag = %d, want 0 (pcm gapless trim of the LAME tag)", res.LAME.Lag)
	}
	for _, r := range []encoderResult{res.GoMP3, res.LAME} {
		if r.Bytes < 1000 {
			t.Fatalf("%s: stream only %d bytes", r.Name, r.Bytes)
		}
		if r.Metrics.SNR < 5 || r.Metrics.SNR > quality.SNRCap {
			t.Fatalf("%s: SNR %v out of sane range", r.Name, r.Metrics.SNR)
		}
		if math.IsNaN(r.Metrics.LSD) || r.Metrics.LSD <= 0 {
			t.Fatalf("%s: LSD %v", r.Name, r.Metrics.LSD)
		}
		if r.Metrics.PreEchoN == 0 || math.IsNaN(r.Metrics.PreEcho) {
			t.Fatalf("%s: tone-click produced no pre-echo events", r.Name)
		}
		if r.Metrics.Bandwidth < 10000 {
			t.Fatalf("%s: bandwidth %v Hz, want the tone-click bursts' full band", r.Name, r.Metrics.Bandwidth)
		}
		if !math.IsNaN(r.MOS) || !math.IsNaN(r.ODG) {
			t.Fatalf("%s: external metrics must be NaN without tools", r.Name)
		}
	}
	if res.Channels != 1 || res.SampleRate != 44100 || res.Kbps != 128 {
		t.Fatalf("case metadata mismatch: %+v", res)
	}
}

// TestQualityHarnessStereoShortTail: a stereo program whose length is not a
// whole number of frames exercises the short final frame and the two-channel
// alignment path.
func TestQualityHarnessStereoShortTail(t *testing.T) {
	lame := requireLame(t)
	prog, ok := quality.ProgramByName("stereo-decorrelated")
	if !ok {
		t.Fatal("stereo-decorrelated program missing")
	}
	// 1 s at 44.1 kHz is 38.28 frames: the last go-mp3 frame is short.
	spec := caseSpec{Program: prog, SampleRate: 44100, Kbps: 192, Seconds: 1}
	res, err := runCase(t.Context(), lameTools(lame), t.TempDir(), spec, caseRef(spec), false, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if res.Channels != 2 || res.GoMP3.Lag != mp3.TotalDelay || res.LAME.Lag != 0 {
		t.Fatalf("stereo case: channels=%d lags=%d/%d", res.Channels, res.GoMP3.Lag, res.LAME.Lag)
	}
	if res.GoMP3.Metrics.SNR < 5 || res.LAME.Metrics.SNR < 5 {
		t.Fatalf("stereo SNRs %v / %v implausibly low", res.GoMP3.Metrics.SNR, res.LAME.Metrics.SNR)
	}
}

// TestQualityHarnessLameKeepsRate runs a stereo case at 64 kbps, where the lame
// binary lowers the sample rate on its own unless passed --resample
// (LAME 4.0 writes 44.1 kHz stereo at 64 kbps as 24 kHz). The reference must
// come back at the case's rate, gapless-trimmed to lag 0: without the flag the
// case fails in measure, and without measure's rate check it would score a
// misaligned stream with a negative SNR.
func TestQualityHarnessLameKeepsRate(t *testing.T) {
	lame := requireLame(t)
	prog, ok := quality.ProgramByName("stereo-wide")
	if !ok {
		t.Fatal("stereo-wide program missing")
	}
	spec := caseSpec{Program: prog, SampleRate: 44100, Kbps: 64, Seconds: 1}
	res, err := runCase(t.Context(), lameTools(lame), t.TempDir(), spec, caseRef(spec), false, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if snr := res.LAME.Metrics.SNR; res.LAME.Lag != 0 || math.IsNaN(snr) || snr < 5 {
		t.Fatalf("lame lag %d, SNR %v, want lag 0 and an SNR of at least 5 dB", res.LAME.Lag, snr)
	}
}

// TestDetectToolsMissing: bogus explicit paths are reported as absent
// rather than crashing later.
func TestDetectToolsMissing(t *testing.T) {
	tl, lame := detectTools("/nonexistent/lame", "/nonexistent/visqol", "/nonexistent/peaq")
	if lame != "" || tl.visqol != "" || tl.peaq != "" {
		t.Fatalf("expected empty paths, got lame=%q %+v", lame, tl)
	}
}

// TestLameVersion: an empty or unresolvable lame path yields unknownVersion
// rather than an error or a crash (the provenance line degrades gracefully).
func TestLameVersion(t *testing.T) {
	if v := lameVersion(t.Context(), ""); v != unknownVersion {
		t.Fatalf("empty lame path: %q, want %q", v, unknownVersion)
	}
	if v := lameVersion(t.Context(), "/nonexistent-lame-binary-xyz"); v != unknownVersion {
		t.Fatalf("bogus lame path: %q, want %q", v, unknownVersion)
	}
}

// TestTo48k covers the two branches that need no ffmpeg: a 48 kHz input is
// returned unchanged, and a non-48 kHz rate with ffmpeg absent is an error
// rather than a silent skip that would hand a scorer an unresampled file.
func TestTo48k(t *testing.T) {
	if out, err := to48k(t.Context(), tools{}, t.TempDir(), "x.wav", 48000); err != nil || out != "x.wav" {
		t.Fatalf("48 kHz bypass: out=%q err=%v", out, err)
	}
	if _, err := to48k(t.Context(), tools{}, t.TempDir(), "x.wav", 44100); err == nil {
		t.Fatal("44.1 kHz without ffmpeg must error")
	}
}

func TestParseLast(t *testing.T) {
	v, err := parseLast(mosRe, "ViSQOL conformance version: 300\nAudio mode\nMOS-LQO:\t\t4.44909\n", "visqol")
	if err != nil || math.Abs(v-4.44909) > 1e-9 {
		t.Fatalf("MOS parse: %v, %v", v, err)
	}
	v, err = parseLast(odgRe, "Objective Difference Grade: -1.113\nDistortion Index: 0.766\n", "peaq")
	if err != nil || math.Abs(v-(-1.113)) > 1e-9 {
		t.Fatalf("ODG parse: %v, %v", v, err)
	}
	v, err = parseLast(odgRe, "Objective Difference Grade: -nan\nDistortion Index: nan\n", "peaq")
	if err != nil || !math.IsNaN(v) {
		t.Fatalf("ODG -nan must parse to NaN without error: %v, %v", v, err)
	}
	if _, err := parseLast(odgRe, "something went wrong", "peaq"); err == nil {
		t.Fatal("missing result line must error")
	}
}

func TestAlignTrim(t *testing.T) {
	ref := [][]float64{make([]float64, 5000), make([]float64, 5000)}
	seed := uint64(9)
	for i := range ref[0] {
		seed = seed*6364136223846793005 + 1442695040888963407
		ref[0][i] = float64(seed>>11)/float64(1<<53) - 0.5
		ref[1][i] = -ref[0][i]
	}
	deg := [][]float64{make([]float64, 6200), make([]float64, 6200)}
	// An arbitrary lag, deliberately not mp3.TotalDelay: this is a unit test
	// of the trim arithmetic, not of the encoder's delay.
	const testLag = 733
	copy(deg[0][testLag:], ref[0])
	copy(deg[1][testLag:], ref[1])
	r, d, lag := alignTrim(ref, deg, alignMinLag, alignMaxLag)
	if lag != testLag || len(r[0]) != 5000 || len(d[1]) != 5000 {
		t.Fatalf("lag=%d lens=%d/%d", lag, len(r[0]), len(d[1]))
	}
	if quality.SNR(r[1], d[1]) != quality.SNRCap {
		t.Fatal("aligned second channel must be identical")
	}
	lead := [][]float64{ref[0][20:], ref[1][20:]}
	r, d, lag = alignTrim(ref, lead, alignMinLag, alignMaxLag)
	if lag != -20 || len(r[0]) != 4980 || quality.SNR(r[0], d[0]) != quality.SNRCap {
		t.Fatalf("negative lag: lag=%d len=%d", lag, len(r[0]))
	}
}
