package main

import (
	"context"
	"io"
	"slices"
	"strings"
	"testing"

	mp3 "github.com/tphakala/go-mp3"
	"github.com/tphakala/go-mp3/internal/quality"
)

func TestDedupInts(t *testing.T) {
	cases := []struct {
		in, want []int
	}{
		{[]int{128, 192, 256, 320}, []int{128, 192, 256, 320}},
		{[]int{128, 128}, []int{128}},
		{[]int{320, 128, 320, 192, 128}, []int{320, 128, 192}}, // first-seen order
		{[]int{44100}, []int{44100}},
	}
	for _, c := range cases {
		got := dedupInts(c.in)
		if !slices.Equal(got, c.want) {
			t.Errorf("dedupInts(%v) = %v, want %v", c.in, got, c.want)
		}
	}
}

func TestSelectProgramsNone(t *testing.T) {
	rates := []int{44100}
	// -programs none with no corpus has nothing to compare: an error, not an
	// empty run that writes a header and no rows.
	if _, err := selectPrograms("none", "", rates); err == nil {
		t.Fatal("selectPrograms(none, no corpus) = nil error, want a no-programs error")
	}
	// Default still yields the full synthetic corpus.
	all, err := selectPrograms("", "", rates)
	if err != nil {
		t.Fatalf("selectPrograms(all): %v", err)
	}
	if len(all) != len(quality.Programs()) {
		t.Fatalf("selectPrograms(all) returned %d programs, want %d", len(all), len(quality.Programs()))
	}
	// An unknown name is still rejected (none is the only special token).
	if _, err := selectPrograms("does-not-exist", "", rates); err == nil {
		t.Fatal("selectPrograms(unknown) = nil error, want unknown-program error")
	}
}

// progMultitone and progToneClick name synthetic programs reused across tests.
const (
	progMultitone = "multitone"
	progToneClick = "tone-click"
)

func TestSelectProgramsDedup(t *testing.T) {
	// A repeated -programs name is collapsed to one, first-seen order kept, so
	// it is not run (and summary-weighted) twice, matching -rates/-bitrates.
	progs, err := selectPrograms("pink-noise,"+progMultitone+",pink-noise", "", []int{44100})
	if err != nil {
		t.Fatal(err)
	}
	if len(progs) != 2 || progs[0].Name != "pink-noise" || progs[1].Name != progMultitone {
		t.Fatalf("dedup produced %d programs %v, want [pink-noise multitone]", len(progs), names(progs))
	}
}

func names(progs []quality.Program) []string {
	out := make([]string, len(progs))
	for i, p := range progs {
		out[i] = p.Name
	}
	return out
}

func TestBuildJobsGridOrderAndSharedRef(t *testing.T) {
	o := &options{
		rates:    []int{44100},
		bitrates: []int{128, 320},
		coders:   []mp3.Coder{mp3.CoderExhaustive},
		programs: []quality.Program{
			{Name: "a", Channels: 1, Gen: func(_, n int) [][]float64 { return [][]float64{make([]float64, n)} }},
			{Name: "b", Channels: 1, Gen: func(_, n int) [][]float64 { return [][]float64{make([]float64, n)} }},
		},
		seconds: 1,
	}
	jobs := buildJobs(t.Context(), o, io.Discard)
	if len(jobs) != 4 {
		t.Fatalf("built %d jobs, want 4 (2 programs x 2 bitrates x 1 coder)", len(jobs))
	}
	// Dense 1-based indices in program-major, then bitrate, order.
	want := []struct {
		idx  int
		name string
		kbps int
	}{
		{1, "a", 128}, {2, "a", 320}, {3, "b", 128}, {4, "b", 320},
	}
	for i, w := range want {
		j := jobs[i]
		if j.spec.Coder != mp3.CoderExhaustive {
			t.Errorf("job %d has coder %s, want exhaustive", i, coderName(j.spec.Coder))
		}
		if j.idx != w.idx || j.spec.Program.Name != w.name || j.spec.Kbps != w.kbps {
			t.Errorf("job %d = {idx %d %s %d}, want {idx %d %s %d}", i, j.idx, j.spec.Program.Name, j.spec.Kbps, w.idx, w.name, w.kbps)
		}
	}
	// The two bitrate cases of program "a" share one reference (generated once
	// per (rate, program)), which is what lets parallel workers read it safely.
	if &jobs[0].ref[0][0] != &jobs[1].ref[0][0] {
		t.Error("program a's two bitrate jobs do not share the same reference backing array")
	}
	if &jobs[0].ref[0][0] == &jobs[2].ref[0][0] {
		t.Error("programs a and b unexpectedly share a reference")
	}
}

// TestBuildJobsCoderInnermost: the coder is the innermost loop, so the coders
// of one (program, bitrate) are adjacent, and every coder case of a program
// shares that program's reference. Two distinct coder values are needed to see
// the order; coderName falls back to the number for the one the tool does not
// know.
func TestBuildJobsCoderInnermost(t *testing.T) {
	other := mp3.Coder(100)
	o := &options{
		rates:    []int{44100},
		bitrates: []int{128, 320},
		coders:   []mp3.Coder{mp3.CoderExhaustive, other},
		programs: []quality.Program{
			{Name: "a", Channels: 1, Gen: func(_, n int) [][]float64 { return [][]float64{make([]float64, n)} }},
			{Name: "b", Channels: 1, Gen: func(_, n int) [][]float64 { return [][]float64{make([]float64, n)} }},
		},
		seconds: 1,
	}
	jobs := buildJobs(t.Context(), o, io.Discard)
	want := []struct {
		name  string
		kbps  int
		coder mp3.Coder
	}{
		{"a", 128, mp3.CoderExhaustive}, {"a", 128, other}, {"a", 320, mp3.CoderExhaustive}, {"a", 320, other},
		{"b", 128, mp3.CoderExhaustive}, {"b", 128, other}, {"b", 320, mp3.CoderExhaustive}, {"b", 320, other},
	}
	if len(jobs) != len(want) {
		t.Fatalf("built %d jobs, want %d", len(jobs), len(want))
	}
	for i, w := range want {
		j := jobs[i]
		if j.idx != i+1 || j.spec.Program.Name != w.name || j.spec.Kbps != w.kbps || j.spec.Coder != w.coder {
			t.Errorf("job %d = {idx %d %s %d coder %d}, want {idx %d %s %d coder %d}",
				i, j.idx, j.spec.Program.Name, j.spec.Kbps, j.spec.Coder, i+1, w.name, w.kbps, w.coder)
		}
	}
	for i := 1; i < 4; i++ {
		if &jobs[0].ref[0][0] != &jobs[i].ref[0][0] {
			t.Errorf("job %d does not share program a's reference", i)
		}
	}
	if &jobs[0].ref[0][0] == &jobs[4].ref[0][0] {
		t.Error("programs a and b unexpectedly share a reference")
	}
}

func TestBuildJobsCancelled(t *testing.T) {
	// An already-cancelled context stops buildJobs before it generates any
	// reference, so a Ctrl-C during a long -seconds generation phase is prompt.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	o := &options{
		rates:    []int{44100},
		bitrates: []int{128},
		coders:   []mp3.Coder{mp3.CoderExhaustive},
		seconds:  1,
		programs: []quality.Program{{Name: "a", Channels: 1, Gen: func(_, n int) [][]float64 { return [][]float64{make([]float64, n)} }}},
	}
	if jobs := buildJobs(ctx, o, io.Discard); len(jobs) != 0 {
		t.Fatalf("cancelled buildJobs built %d jobs, want 0", len(jobs))
	}
}

func TestBuildJobsSkipsRateMismatchAndEmpty(t *testing.T) {
	o := &options{
		rates:    []int{44100},
		bitrates: []int{128},
		coders:   []mp3.Coder{mp3.CoderExhaustive},
		programs: []quality.Program{
			// Pinned to a different rate: skipped, no case.
			{Name: "pinned", Channels: 1, SampleRate: 48000, Gen: func(_, n int) [][]float64 { return [][]float64{make([]float64, n)} }},
			// Empty at this rate: skipped, no case.
			{Name: "empty", Channels: 1, Gen: func(_, _ int) [][]float64 { return [][]float64{{}} }},
			// Real one.
			{Name: "ok", Channels: 1, Gen: func(_, n int) [][]float64 { return [][]float64{make([]float64, n)} }},
		},
		seconds: 1,
	}
	jobs := buildJobs(t.Context(), o, io.Discard)
	if len(jobs) != 1 || jobs[0].spec.Program.Name != "ok" || jobs[0].idx != 1 {
		t.Fatalf("buildJobs skipped incorrectly: got %d jobs %+v", len(jobs), jobs)
	}
}

// TestParseFlagsRejectsIllegalBitrate: an out-of-set bitrate is rejected at
// setup by the encoder's own legality source, rather than passing setup and
// failing every case at encode time. A legal set parses.
func TestParseFlagsRejectsIllegalBitrate(t *testing.T) {
	if _, err := parseFlags([]string{"-bitrates", "100"}); err == nil {
		t.Fatal("an out-of-set bitrate (100) must be rejected at setup")
	}
	o, err := parseFlags([]string{"-bitrates", "128,320"})
	if err != nil {
		t.Fatalf("legal bitrates rejected: %v", err)
	}
	if len(o.bitrates) != 2 {
		t.Fatalf("got %d bitrates, want 2", len(o.bitrates))
	}
}

// TestParseFlagsReference pins the -reference value set, its default (auto),
// and the -lame conflict. Single-token -flag=value form, as in gridArgs, to
// keep bare "-flag" literals from tripping goconst.
func TestParseFlagsReference(t *testing.T) {
	const (
		lameFlag = "-lame=/x"
		badValue = "want auto, lame, or ffmpeg"
	)
	ref := func(m refMode) string { return "-reference=" + string(m) }
	cases := []struct {
		args    []string
		want    refMode
		wantErr string
	}{
		{nil, refModeAuto, ""},
		{[]string{ref(refModeAuto)}, refModeAuto, ""},
		{[]string{ref(refModeLame)}, refModeLame, ""},
		{[]string{ref(refModeFFmpeg)}, refModeFFmpeg, ""},
		{[]string{"-reference=both"}, "", badValue},
		{[]string{"-reference=LAME"}, "", badValue},
		{[]string{"-reference="}, "", badValue},
		{[]string{ref(refModeFFmpeg), lameFlag}, "", "no effect"},
		{[]string{lameFlag}, refModeAuto, ""},
		{[]string{ref(refModeLame), lameFlag}, refModeLame, ""},
	}
	for _, c := range cases {
		o, err := parseFlags(c.args)
		if c.wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Fatalf("%q: got %v, want error containing %q", c.args, err, c.wantErr)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%q: %v", c.args, err)
		}
		if o.reference != c.want {
			t.Fatalf("%q: reference %q, want %q", c.args, o.reference, c.want)
		}
	}
}

// TestBuildJobsNeedsACoder: an options value with no coder builds no job, so a
// forgotten literal cannot pass for an empty run.
func TestBuildJobsNeedsACoder(t *testing.T) {
	o := &options{
		rates:    []int{44100},
		bitrates: []int{128},
		seconds:  1,
		programs: []quality.Program{{Name: "a", Channels: 1, Gen: func(_, n int) [][]float64 { return [][]float64{make([]float64, n)} }}},
	}
	if jobs := buildJobs(t.Context(), o, io.Discard); len(jobs) != 0 {
		t.Fatalf("buildJobs without coders built %d jobs, want 0", len(jobs))
	}
}

// TestParseFlagsCoders: the default is the name of mp3.DefaultCoder, a name
// outside coderNames or an empty list is a setup error, and a repeat is
// dropped like a repeated -rates or -bitrates value.
func TestParseFlagsCoders(t *testing.T) {
	o, err := parseFlags(nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(o.coders, []mp3.Coder{mp3.DefaultCoder}) {
		t.Errorf("default coders %v, want [mp3.DefaultCoder]", o.coders)
	}
	o, err = parseFlags([]string{"-coders", "exhaustive, exhaustive"})
	if err != nil || !slices.Equal(o.coders, []mp3.Coder{mp3.CoderExhaustive}) {
		t.Errorf("-coders exhaustive,exhaustive = %v, %v; want [exhaustive]", o, err)
	}
	for _, bad := range []string{"", "turbo", "Exhaustive", "1"} {
		if o, err := parseFlags([]string{"-coders", bad}); err == nil {
			t.Errorf("-coders %q accepted: %v", bad, o.coders)
		}
	}
}
