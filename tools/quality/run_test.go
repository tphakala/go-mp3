package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tphakala/go-mp3/internal/quality"
)

// TestRunGridSetupError needs no external tools: a work directory that is
// actually a regular file makes every per-case MkdirAll fail (ENOTDIR) before
// any encoding, which runGrid must surface as a setup-class error, not a
// per-case failure count.
func TestRunGridSetupError(t *testing.T) {
	notADir := filepath.Join(t.TempDir(), "iamafile")
	if err := os.WriteFile(notADir, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	o := &options{
		rates:    []int{44100},
		bitrates: []int{128},
		jobs:     2,
		seconds:  1,
		programs: []quality.Program{{Name: "z", Channels: 1, Gen: func(_, n int) [][]float64 { return [][]float64{make([]float64, n)} }}},
	}
	rep := &report{}
	failed, err := runGrid(t.Context(), tools{}, o, notADir, rep, io.Discard)
	if err == nil {
		t.Fatal("runGrid returned nil error when the work directory is a file")
	}
	if failed != 0 || len(rep.Cases) != 0 {
		t.Fatalf("a setup error must not report cases: failed=%d cases=%d", failed, len(rep.Cases))
	}
}

// TestRunGridCancelled needs no external tools: an already-cancelled context
// makes runGrid dispatch nothing and produce no cases, which is what lets run()
// skip the report write and exit non-zero instead of overwriting a prior report
// with a truncated one.
func TestRunGridCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	o := &options{
		rates:    []int{44100},
		bitrates: []int{128},
		jobs:     2,
		seconds:  1,
		programs: []quality.Program{{Name: "a", Channels: 1, Gen: func(_, n int) [][]float64 { return [][]float64{make([]float64, n)} }}},
	}
	rep := &report{}
	failed, err := runGrid(ctx, tools{}, o, t.TempDir(), rep, io.Discard)
	if err != nil {
		t.Fatalf("a cancelled grid is not a setup error: %v", err)
	}
	if failed != 0 || len(rep.Cases) != 0 {
		t.Fatalf("a cancelled grid must produce no cases: failed=%d cases=%d", failed, len(rep.Cases))
	}
}

// TestRunGridEmptyIsSetupError: a run where every program is skipped (here the
// only program is pinned to a rate the run does not request) must be a setup
// error, not a silent 0-case success that writes empty reports and exits 0.
func TestRunGridEmptyIsSetupError(t *testing.T) {
	o := &options{
		rates:    []int{44100},
		bitrates: []int{128},
		jobs:     2,
		seconds:  1,
		programs: []quality.Program{{Name: "p48", Channels: 1, SampleRate: 48000, Gen: func(_, n int) [][]float64 { return [][]float64{make([]float64, n)} }}},
	}
	rep := &report{}
	if _, err := runGrid(t.Context(), tools{}, o, t.TempDir(), rep, io.Discard); err == nil {
		t.Fatal("an all-skipped grid must be a setup error, not a silent 0-case success")
	}
	if len(rep.Cases) != 0 {
		t.Fatalf("empty grid must produce no cases, got %d", len(rep.Cases))
	}
}

// TestRunGridOrderAndReclaim exercises the concurrent path end to end: it pins
// that rep.Cases lands in deterministic grid order (program-major, then
// bitrate) regardless of which worker finishes first, that all cases succeed,
// and that the per-case dir reclaim honors the -work/-keep gate. Needs lame.
func TestRunGridOrderAndReclaim(t *testing.T) {
	lame := requireLame(t)
	progs := make([]quality.Program, 0, 2)
	for _, name := range []string{progMultitone, progToneClick} {
		p, ok := quality.ProgramByName(name)
		if !ok {
			t.Fatalf("program %q missing", name)
		}
		progs = append(progs, p)
	}
	newOpts := func(jobs int, work string) *options {
		return &options{rates: []int{44100}, bitrates: []int{128, 192}, programs: progs, seconds: 1, jobs: jobs, work: work}
	}
	runIt := func(o *options, workDir string) []caseResult {
		rep := &report{}
		failed, err := runGrid(t.Context(), lameTools(lame), o, workDir, rep, io.Discard)
		if err != nil {
			t.Fatalf("runGrid: %v", err)
		}
		if failed != 0 {
			t.Fatalf("runGrid reported %d failed cases", failed)
		}
		return rep.Cases
	}

	// A throwaway temp tree (o.work == "") at -jobs 4: order must be the grid
	// order even though workers finish out of order, and each case dir must be
	// reclaimed as it completes.
	autoDir := t.TempDir()
	cases := runIt(newOpts(4, ""), autoDir)
	want := []struct {
		program string
		kbps    int
	}{{progMultitone, 128}, {progMultitone, 192}, {progToneClick, 128}, {progToneClick, 192}}
	if len(cases) != len(want) {
		t.Fatalf("got %d cases, want %d", len(cases), len(want))
	}
	for i, w := range want {
		if cases[i].Program != w.program || cases[i].Kbps != w.kbps {
			t.Fatalf("case %d = %s/%d, want %s/%d (order must be deterministic under -jobs>1)", i, cases[i].Program, cases[i].Kbps, w.program, w.kbps)
		}
	}
	if entries, err := os.ReadDir(autoDir); err != nil || len(entries) != 0 {
		t.Fatalf("reclaim: temp work dir should be empty after the run, has %d entries (err %v)", len(entries), err)
	}

	// An explicit -work dir must keep its artifacts for inspection (the
	// backward-compatible behavior): reclaim is gated on o.work == "".
	keepDir := t.TempDir()
	_ = runIt(newOpts(2, keepDir), keepDir)
	kept, err := os.ReadDir(keepDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(kept) != len(want) {
		t.Fatalf("explicit -work must keep %d case dirs, found %d", len(want), len(kept))
	}
}

// TestMeasureRejectsRateMismatch needs no external tools: a stream at 32 kHz
// measured against a 44.1 kHz case must fail the case, not be aligned and
// scored as if it were at the case's rate. A reference producer that lowers the
// rate on its own (the lame binary can at low bitrates unless passed
// --resample) yields exactly such a stream.
func TestMeasureRejectsRateMismatch(t *testing.T) {
	prog, ok := quality.ProgramByName("stereo-wide")
	if !ok {
		t.Fatal("stereo-wide program missing")
	}
	const seconds, kbps = 1, 64
	stream, err := encodeGoMP3(genRef(prog, 32000, seconds), 32000, kbps)
	if err != nil {
		t.Fatal(err)
	}
	ref := genRef(prog, 44100, seconds)
	_, err = measure(t.Context(), tools{}, t.TempDir(), "lame", "lame", ref, stream, 44100, false, io.Discard)
	if err == nil {
		t.Fatal("a 32 kHz stream measured against a 44.1 kHz case was scored, want the case to fail")
	}
	if !strings.Contains(err.Error(), "32000 Hz") || !strings.Contains(err.Error(), "44100 Hz") {
		t.Fatalf("error does not name both rates: %v", err)
	}
}

// TestMeasureResamplesOnce: at a rate other than 48 kHz the two scorers share
// one resample of each WAV and both get the 48 kHz files; without a scorer
// nothing is resampled, and without ffmpeg the scores stay NaN with a warning
// and the case still succeeds.
func TestMeasureResamplesOnce(t *testing.T) {
	prog, ok := quality.ProgramByName(progToneClick)
	if !ok {
		t.Fatal("program missing")
	}
	const rate, kbps = 44100, 128
	ref := genRef(prog, rate, 1)
	stream, err := encodeGoMP3(ref, rate, kbps)
	if err != nil {
		t.Fatal(err)
	}
	bins := t.TempDir()
	// $5 is the input and $8 the output of to48k's command line.
	ffmpeg := writeFakeBin(t, bins, "ffmpeg", `echo x >> calls; cp "$5" "$8"`)
	// The scorers answer only for the resampled reference and decode, in order.
	t.Setenv("PAIR48", "gomp3-ref-aligned-48k.wav gomp3-aligned-48k.wav")
	visqol := writeFakeBin(t, bins, "visqol", `[ "$2 $4" = "$PAIR48" ] && echo "MOS-LQO: 4.25"`)
	peaq := writeFakeBin(t, bins, "peaq-odg", `[ "$2 $3" = "$PAIR48" ] && echo "Objective Difference Grade: -0.5"`)
	for _, c := range []struct {
		name         string
		ffmpeg       string
		visqol, peaq string
		calls        int
		mos, odg     float64
		warning      string
	}{
		{"both scorers", ffmpeg, visqol, peaq, 2, 4.25, -0.5, ""},
		{"no scorer", ffmpeg, "", "", 0, math.NaN(), math.NaN(), ""},
		{"no ffmpeg", "", visqol, peaq, 0, math.NaN(), math.NaN(), "needs ffmpeg"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			tl := tools{ffmpeg: c.ffmpeg, scorers: &scorers{visqol: c.visqol, peaq: c.peaq}}
			var log bytes.Buffer
			r, err := measure(t.Context(), tl, dir, "go-mp3", "gomp3", ref, stream, rate, false, &log)
			if err != nil {
				t.Fatal(err)
			}
			calls, _ := os.ReadFile(filepath.Join(dir, "calls"))
			if n := strings.Count(string(calls), "\n"); n != c.calls {
				t.Errorf("ffmpeg ran %d times, want %d", n, c.calls)
			}
			if fmtMetric(r.MOS) != fmtMetric(c.mos) || fmtMetric(r.ODG) != fmtMetric(c.odg) {
				t.Errorf("MOS %v ODG %v, want %v and %v", r.MOS, r.ODG, c.mos, c.odg)
			}
			if got := log.String(); (c.warning == "") != (got == "") || !strings.Contains(got, c.warning) {
				t.Errorf("log %q, want %q", got, c.warning)
			}
		})
	}
}

// TestRunBand drives run() with fake scorers over a 1 kHz and a 22 kHz tone:
// the WAVs the scorers read lose the 22 kHz one by default and keep it with
// -band 0. The cases, their Go-native metrics included, are the same either way.
func TestRunBand(t *testing.T) {
	const rate, low, high = 48000, 1000.0, 22000.0
	bins, corpus := t.TempDir(), t.TempDir()
	// $8 is the output of refEncoder.encode's lame command line.
	lame := writeFakeBin(t, bins, "lame", `cp "$REF_MP3" "$8"`)
	visqol := writeFakeBin(t, bins, "visqol", `echo "MOS-LQO: 4.25"`)
	peaq := writeFakeBin(t, bins, "peaq-odg", `echo "Objective Difference Grade: -0.5"`)
	x := make([]float64, rate)
	for i := range x {
		ti := 2 * math.Pi * float64(i) / rate
		x[i] = 0.3*math.Sin(low*ti) + 0.3*math.Sin(high*ti)
	}
	ref := [][]float64{x}
	if err := writeWAVFile(filepath.Join(corpus, "tones.wav"), rate, ref); err != nil {
		t.Fatal(err)
	}
	stream, err := encodeGoMP3(ref, rate, 320)
	if err != nil {
		t.Fatal(err)
	}
	refMP3 := filepath.Join(bins, "ref.mp3")
	if err := os.WriteFile(refMP3, stream, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REF_MP3", refMP3)

	var cases [2]string
	for i, c := range []struct {
		flags []string
		band  int
		text  string
		top   float64 // the highest tone the scorers get
	}{
		{nil, 20000, "up to 20 kHz", low},
		{[]string{"-band=0"}, 0, "full", high},
	} {
		outDir, work := t.TempDir(), t.TempDir()
		args := gridArgs("1", outDir, "-lame="+lame, "-visqol="+visqol, "-peaq="+peaq, "-corpus="+corpus, "-work="+work)
		args = append(append(args, "-programs=none", "-rates=48000", "-bitrates=320"), c.flags...)
		var errbuf bytes.Buffer
		if code := run(t.Context(), args, &errbuf); code != exitOK {
			t.Fatalf("%q: run() exit %d, want exitOK; stderr:\n%s", c.flags, code, errbuf.String())
		}
		for _, name := range []string{"gomp3-ref-aligned", "gomp3-aligned", "lame-ref-aligned", "lame-aligned"} {
			p, err := wavProgram(filepath.Join(work, "001-tones-48000-320", name+".wav"), []int{rate})
			if err != nil {
				t.Fatal(err)
			}
			if bw := quality.Bandwidth(p.Gen(rate, 0)[0], rate); math.Abs(bw-c.top) > 200 {
				t.Errorf("%q: %s reaches %g Hz, want about %g", c.flags, name, bw, c.top)
			}
		}
		md, err := os.ReadFile(filepath.Join(outDir, "report.md"))
		if err != nil {
			t.Fatal(err)
		}
		if want := "- Band of MOS and ODG: " + c.text + "\n"; !strings.Contains(string(md), want) {
			t.Errorf("%q: markdown lacks %q", c.flags, want)
		}
		b, err := os.ReadFile(filepath.Join(outDir, jsonName))
		if err != nil {
			t.Fatal(err)
		}
		var rep struct {
			BandHz int             `json:"band_hz"`
			Cases  json.RawMessage `json:"cases"`
		}
		if err := json.Unmarshal(b, &rep); err != nil {
			t.Fatal(err)
		}
		if rep.BandHz != c.band {
			t.Errorf("%q: json band_hz %v, want %d", c.flags, rep.BandHz, c.band)
		}
		cases[i] = string(rep.Cases)
	}
	if cases[0] != cases[1] {
		t.Errorf("-band changed the cases:\n%s\nwith -band 0:\n%s", cases[0], cases[1])
	}
}

// setInterruptGrace changes the wait for a cancellation until the test ends.
func setInterruptGrace(t *testing.T, d time.Duration) {
	t.Helper()
	old := interruptGrace
	interruptGrace = d
	t.Cleanup(func() { interruptGrace = old })
}

// TestInterruptPendingAtDeadline: a cancellation that has arrived counts even
// when the wait is over at the same moment.
func TestInterruptPendingAtDeadline(t *testing.T) {
	setInterruptGrace(t, 0)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for range 100 { // select picks at random between two ready cases
		if !interruptPending(ctx) {
			t.Fatal("a cancelled context reads as not interrupted")
		}
	}
}

// cancelOnFailure is a log sink that cancels a run shortly after a case failed.
type cancelOnFailure struct {
	bytes.Buffer
	cancel context.CancelFunc
}

func (w *cancelOnFailure) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte("FAILED")) {
		time.AfterFunc(20*time.Millisecond, w.cancel)
	}
	return w.Buffer.Write(p)
}

// TestInterruptedLastCaseKeepsReport: a Ctrl-C that kills the last case's
// encoder leaves the previous report in place. The terminal signals the encoder
// too, so here the grid is over before ctx is cancelled.
func TestInterruptedLastCaseKeepsReport(t *testing.T) {
	fakeLame := writeFakeBin(t, t.TempDir(), "lame", "exit 1")
	t.Setenv("PATH", t.TempDir())
	outDir := t.TempDir()
	path := filepath.Join(outDir, "report.md")
	const old = "previous report"
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	setInterruptGrace(t, time.Minute) // the cancel must land in it, however slow the host
	errw := &cancelOnFailure{cancel: cancel}
	if code := run(ctx, gridArgs("1", outDir, "-reference=lame", "-lame="+fakeLame), errw); code != exitInterrupted {
		t.Errorf("run() exit %d, want exitInterrupted %d; stderr:\n%s", code, exitInterrupted, errw.String())
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != old {
		t.Errorf("report holds %q (err %v), want the previous one", b, err)
	}
}

// TestRunUnwritableReportStopsBeforeGrid: a report path that cannot be written,
// here a directory, or that would overwrite the other report or a corpus file,
// is a setup error before any case runs, also when it is a directory only
// because the run itself creates it. The fake lame marks a case that did run.
func TestRunUnwritableReportStopsBeforeGrid(t *testing.T) {
	fakeLame := writeFakeBin(t, t.TempDir(), "lame", "echo FAKE-LAME >&2; exit 1")
	t.Setenv("PATH", t.TempDir())
	dir := t.TempDir()
	in := func(name string) string { return filepath.Join(dir, name) }
	// link leads to the new file d through a linked directory, alias to the
	// existing file old.
	for name, target := range map[string]string{"self": ".", "link": "self/d", "alias": "old"} {
		if err := os.Symlink(target, in(name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(in("old"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	corpus := t.TempDir()
	wav := filepath.Join(corpus, "a.wav")
	if err := writeWAVFile(wav, 44100, [][]float64{make([]float64, 44100)}); err != nil {
		t.Fatal(err)
	}
	const isDir = "is a directory"
	for _, c := range []struct {
		name  string
		flags []string
		want  string
	}{
		{"existing directory at -out", []string{flagOut, t.TempDir()}, isDir},
		{"existing directory at -json", []string{flagJSON, t.TempDir()}, isDir},
		{"-out is the directory of -json", []string{flagOut, in("a"), flagJSON, in("a/report.json")}, isDir},
		{"-out is -work", []string{flagOut, in("b"), "-work", in("b")}, isDir},
		{"-json is -score-cache", []string{flagJSON, in("c"), "-score-cache", in("c")}, isDir},
		{"-json is a link to -out, both new", []string{flagOut, in("d"), flagJSON, in("link")}, "same file"},
		{"-json is a link to -out, an existing file", []string{flagOut, in("old"), flagJSON, in("alias")}, "same file"},
		{"-out is the second case's directory", []string{"-bitrates=128,192", "-jobs=1", "-work", in("e"), flagOut, in("e/002-tone-click-44100-192")}, "case directory"},
		{"-out is a corpus file", []string{"-corpus", corpus, flagOut, wav}, "corpus file"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var errbuf bytes.Buffer
			code := run(t.Context(), append(gridArgs("1", t.TempDir(), "-reference=lame", "-lame="+fakeLame), c.flags...), &errbuf)
			if code != exitSetup || strings.Contains(errbuf.String(), "FAKE-LAME") {
				t.Fatalf("run() exit %d, want exitSetup %d before any case; stderr:\n%s", code, exitSetup, errbuf.String())
			}
			if !strings.Contains(errbuf.String(), c.want) {
				t.Errorf("stderr %q, want it to say %q", errbuf.String(), c.want)
			}
		})
	}
}

// TestRunCreatesReportDirectories: each report's missing directory is created,
// as the default paths need in a fresh checkout.
func TestRunCreatesReportDirectories(t *testing.T) {
	fakeLame := writeFakeBin(t, t.TempDir(), "lame", "exit 1")
	t.Setenv("PATH", t.TempDir())
	dir := t.TempDir()
	out, jsonOut := filepath.Join(dir, "a", "b", "report.md"), filepath.Join(dir, "c", jsonName)
	var errbuf bytes.Buffer
	args := append(gridArgs("1", dir, "-reference=lame", "-lame="+fakeLame), flagOut, out, flagJSON, jsonOut)
	if code := run(t.Context(), args, &errbuf); code != exitCases {
		t.Fatalf("run() exit %d, want exitCases %d; stderr:\n%s", code, exitCases, errbuf.String())
	}
	for _, path := range []string{out, jsonOut} {
		if _, err := os.Stat(path); err != nil {
			t.Error(err)
		}
	}
}
