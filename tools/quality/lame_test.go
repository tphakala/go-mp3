package main

import (
	"bytes"
	"context"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	mp3 "github.com/tphakala/go-mp3"
	"github.com/tphakala/go-mp3/internal/quality"
)

const fakeCountingVisqol = `if [ "$1" = --version ]; then echo "$VERSION"; exit 0; fi
echo x >> calls
echo "MOS-LQO: $(wc -l < calls).375"`

func TestPerceptualScoreCache(t *testing.T) {
	const nameOnly = "visqol" // the version line of a build that prints only its name
	dir, cacheDir := t.TempDir(), t.TempDir()
	prevCalls := 0
	for _, step := range []struct {
		version, ref, deg, build string
		calls                    int
	}{
		{"v1", "a", "b", "1", 1},
		{"v1", "a", "b", "1", 1}, // same score, no process
		{"v1", "a", "c", "1", 2},
		{"v1", "d", "c", "1", 3},
		{"v2", "d", "c", "1", 4},
		{nameOnly, "d", "c", "1", 5},
		{nameOnly, "d", "c", "1", 5}, // same build and inputs, no process
		{nameOnly, "d", "c", "2", 6}, // the digest tells apart builds that print only their name
		{nameOnly, "d", "c", "2", 6},
	} {
		t.Setenv("VERSION", step.version)
		bin := writeFakeBin(t, dir, "visqol", fakeCountingVisqol+"\n# build "+step.build)
		writeWAVs(t, dir, step.ref, step.deg)
		tl := tools{scorers: &scorers{visqol: bin}}
		if err := tl.enableCache(t.Context(), cacheDir); err != nil {
			t.Fatal(err)
		}
		score, err := runVisqol(t.Context(), tl, dir, "ref.wav", "deg.wav")
		if want := float64(step.calls) + 0.375; err != nil || score != want {
			t.Fatalf("%+v: score %v, want %v, err %v", step, score, want, err)
		}
		wantHits := int64(0)
		if step.calls == prevCalls {
			wantHits = 1
		}
		if got := tl.hits.Load(); got != wantHits {
			t.Fatalf("%+v: hits %d, want %d", step, got, wantHits)
		}
		prevCalls = step.calls
	}
}

// TestPerceptualScoreCachePEAQ: the PEAQ scorer is fingerprinted and cached
// like ViSQOL, so a second run on the same inputs reuses its grade.
func TestPerceptualScoreCachePEAQ(t *testing.T) {
	dir, cacheDir := t.TempDir(), t.TempDir()
	bin := writeFakeBin(t, dir, "peaq-odg", `if [ "$1" = --version ]; then echo peaq; exit 0; fi
echo x >> calls
echo "Objective Difference Grade: -$(($(wc -l < calls))).25"`)
	writeWAVs(t, dir, "a", "b")
	for i, wantHits := range []int64{0, 1} {
		tl := tools{scorers: &scorers{peaq: bin}}
		if err := tl.enableCache(t.Context(), cacheDir); err != nil {
			t.Fatal(err)
		}
		score, err := runPEAQ(t.Context(), tl, dir, "ref.wav", "deg.wav")
		if err != nil || score != -1.25 {
			t.Fatalf("run %d: grade %v, err %v; want -1.25 from the first scorer call", i, score, err)
		}
		if got := tl.hits.Load(); got != wantHits {
			t.Fatalf("run %d: hits %d, want %d", i, got, wantHits)
		}
	}
}

// writeWAVs writes ref.wav and deg.wav into dir. The scorers here are fakes,
// so the contents only need to differ when the inputs should.
func writeWAVs(t *testing.T, dir, ref, deg string) {
	t.Helper()
	for wav, contents := range map[string]string{"ref.wav": ref, "deg.wav": deg} {
		if err := os.WriteFile(filepath.Join(dir, wav), []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// cacheEntries lists every file in a cache directory, temp files included.
func cacheEntries(t *testing.T, dir string) []string {
	t.Helper()
	des, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(des))
	for _, de := range des {
		names = append(names, de.Name())
	}
	return names
}

// TestScoreCacheBadEntries: an entry that does not hold a finite score is a
// miss, and the scorer's new score replaces it.
func TestScoreCacheBadEntries(t *testing.T) {
	dir, cacheDir := t.TempDir(), t.TempDir()
	t.Setenv("VERSION", "v1")
	bin := writeFakeBin(t, dir, "visqol", fakeCountingVisqol)
	writeWAVs(t, dir, "a", "b")
	tl := tools{scorers: &scorers{visqol: bin}}
	if err := tl.enableCache(t.Context(), cacheDir); err != nil {
		t.Fatal(err)
	}
	if _, err := runVisqol(t.Context(), tl, dir, "ref.wav", "deg.wav"); err != nil {
		t.Fatal(err)
	}
	names := cacheEntries(t, cacheDir)
	if len(names) != 1 {
		t.Fatalf("cache entries %v, want one", names)
	}
	entry := filepath.Join(cacheDir, names[0])
	for i, bad := range []string{"garbage", "", "NaN", "+Inf"} {
		if err := os.WriteFile(entry, []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		want := float64(i+2) + 0.375
		score, err := runVisqol(t.Context(), tl, dir, "ref.wav", "deg.wav")
		if err != nil || score != want {
			t.Fatalf("entry %q: score %v, want %v from the scorer, err %v", bad, score, want, err)
		}
		if got, ok := loadScore(entry); !ok || got != want {
			t.Fatalf("entry %q: rewritten entry loads as %v (ok %v), want %v", bad, got, ok, want)
		}
	}
	if hits := tl.hits.Load(); hits != 0 {
		t.Fatalf("hits %d, want 0", hits)
	}
}

// TestScoreCacheSkipsNonScores: a scorer that prints nan, or no result line
// at all, has nothing to cache, so the cache directory stays empty and the
// next run asks again.
func TestScoreCacheSkipsNonScores(t *testing.T) {
	for _, c := range []struct {
		name, output string
		wantErr      bool
	}{
		{"nan", "MOS-LQO: nan", false},
		{"no result line", "no score here", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir, cacheDir := t.TempDir(), t.TempDir()
			bin := writeFakeBin(t, dir, "visqol", `if [ "$1" = --version ]; then echo v1; exit 0; fi
echo "`+c.output+`"`)
			writeWAVs(t, dir, "a", "b")
			tl := tools{scorers: &scorers{visqol: bin}}
			if err := tl.enableCache(t.Context(), cacheDir); err != nil {
				t.Fatal(err)
			}
			score, err := runVisqol(t.Context(), tl, dir, "ref.wav", "deg.wav")
			if c.wantErr != (err != nil) || (!c.wantErr && !math.IsNaN(score)) {
				t.Fatalf("score %v, err %v; want an error %v, else NaN", score, err, c.wantErr)
			}
			if names := cacheEntries(t, cacheDir); len(names) != 0 {
				t.Fatalf("cache holds %v, want nothing", names)
			}
		})
	}
}

// TestRunScoreCacheSetupError: a -score-cache directory that cannot be used
// fails setup with exit 2 before any case runs, instead of a run without the
// cache.
func TestRunScoreCacheSetupError(t *testing.T) {
	fakeLame := writeFakeBin(t, t.TempDir(), "lame", "echo FAKE-LAME >&2; exit 1")
	t.Setenv("PATH", t.TempDir()) // no host scorers
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var errbuf bytes.Buffer
	args := gridArgs("1", t.TempDir(), "-reference=lame", "-lame="+fakeLame, "-score-cache="+filepath.Join(file, "cache"))
	if code := run(t.Context(), args, &errbuf); code != exitSetup || !strings.Contains(errbuf.String(), "score cache") {
		t.Fatalf("run() exit %d, want exitSetup %d with a score cache error; stderr:\n%s", code, exitSetup, errbuf.String())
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
	missing := filepath.Join(t.TempDir(), "visqol")
	if err := (&scorers{visqol: missing}).enableCache(t.Context(), t.TempDir()); err == nil {
		t.Fatal("enableCache with an unreadable scorer binary: want an error")
	}
}

// TestQualityHarnessScoreCache drives run() twice with -score-cache and a
// fake ViSQOL: the second run reuses the score of both encoders and its
// report header counts them. Named TestQualityHarness* so the compat job
// runs it.
func TestQualityHarnessScoreCache(t *testing.T) {
	visqol := writeFakeBin(t, t.TempDir(), "visqol", `if [ "$1" = --version ]; then echo v1; exit 0; fi
echo "MOS-LQO: 4.25"`) // first, so its Windows skip comes before the symlinks
	lame, ffmpeg := requireLame(t), requireFFmpeg(t)
	binDir := t.TempDir()
	for name, bin := range map[string]string{"lame": lame, "ffmpeg": ffmpeg} {
		if err := os.Symlink(bin, filepath.Join(binDir, name)); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", binDir) // no host peaq-odg or visqol
	cacheDir := t.TempDir()
	for i, want := range []string{"- Score cache hits: 0\n", "- Score cache hits: 2\n"} {
		outDir := t.TempDir()
		var errbuf bytes.Buffer
		args := gridArgs("1", outDir, "-reference=lame", "-visqol="+visqol, "-score-cache="+cacheDir)
		if code := run(t.Context(), args, &errbuf); code != exitOK {
			t.Fatalf("run %d: exit %d, want exitOK; stderr:\n%s", i, code, errbuf.String())
		}
		md, err := os.ReadFile(filepath.Join(outDir, "report.md"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(md), want) {
			t.Fatalf("run %d: report header lacks %q", i, want)
		}
	}
}

// TestFirstVersionLineLeakedChild: a --version probe that times out while a
// child it spawned still holds stdout must return, not wait for the child.
// The score cache probes user-supplied scorer wrappers this way at setup.
// The child writes in a loop, so it dies of SIGPIPE within about a second of
// the probe closing the pipe (or of the test binary exiting). The deadline
// leaves the shell time to fork the child before the probe kills it.
func TestFirstVersionLineLeakedChild(t *testing.T) {
	bin := writeFakeBin(t, t.TempDir(), "scorer", "(while echo; do sleep 1; done) &\nexec sleep 300")
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	done := make(chan string, 1)
	go func() { done <- firstVersionLine(ctx, bin, "--version") }()
	select {
	case got := <-done:
		if got != unknownVersion {
			t.Fatalf("version %q, want %q", got, unknownVersion)
		}
	case <-time.After(time.Minute):
		t.Fatal("firstVersionLine blocked on a child holding stdout")
	}
}

// TestKilledToolStillFails: a probe or tool run killed at its deadline
// reports an error even though it printed output, so a partial result is
// never taken for a finished one. Its leaked child holds the pipe past the
// kill, as in the exit-0 test below.
func TestKilledToolStillFails(t *testing.T) {
	bin := writeFakeBin(t, t.TempDir(), "tool", "echo v1\n(while echo; do sleep 1; done) &\nexec sleep 300")
	runDir := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	errs := make(chan error, 2)
	go func() { _, err := probeOutput(ctx, bin); errs <- err }()
	go func() { _, err := runTool(ctx, runDir, bin); errs <- err }()
	for range 2 {
		select {
		case err := <-errs:
			if err == nil {
				t.Fatal("a killed probe or tool run returned no error")
			}
		case <-time.After(time.Minute):
			t.Fatal("a killed probe or tool run did not return")
		}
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

// TestScoreCacheUnwritableDir: an existing cache directory the process cannot
// write ends the run as a setup error, not with a cache that silently stores
// nothing.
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
	fakeLame := writeFakeBin(t, t.TempDir(), "lame", "exit 1")
	t.Setenv("PATH", t.TempDir()) // no host scorers
	var errbuf bytes.Buffer
	args := gridArgs("1", t.TempDir(), "-reference=lame", "-lame="+fakeLame, "-score-cache="+dir)
	if code := run(t.Context(), args, &errbuf); code != exitSetup || !strings.Contains(errbuf.String(), "score cache") {
		t.Fatalf("run() exit %d, want exitSetup %d with a score cache error; stderr:\n%s", code, exitSetup, errbuf.String())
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

// TestDetectToolsAbsolute: a relative tool path is resolved once, so the
// version probe (run in the working directory) and each case command (run in
// the case directory) start the same binary.
func TestDetectToolsAbsolute(t *testing.T) {
	dir := t.TempDir()
	bin := writeFakeBin(t, dir, "visqol", "exit 0")
	t.Chdir(dir)
	tl, _ := detectTools("", "./visqol", "")
	if !filepath.IsAbs(tl.visqol) {
		t.Fatalf("visqol path %q, want absolute", tl.visqol)
	}
	want, err := os.Stat(bin)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := os.Stat(tl.visqol); err != nil || !os.SameFile(want, got) {
		t.Fatalf("visqol path %q does not name %s (err %v)", tl.visqol, bin, err)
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
	ch := [][]float64{{0.25, -0.5}}
	if out, err := to48k(t.Context(), tools{}, t.TempDir(), "x", ch, 48000); err != nil || !slices.Equal(out[0], ch[0]) {
		t.Fatalf("48 kHz bypass: out=%v err=%v", out, err)
	}
	if _, err := to48k(t.Context(), tools{}, t.TempDir(), "x", ch, 44100); err == nil {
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
