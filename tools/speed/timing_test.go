//go:build unix

package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tphakala/go-mp3"
)

// fakeFFmpeg writes a shell script that appends one line to a call log and
// exits 0 for its first okCalls calls and 1 after that. timeFile takes the
// binary path as given, so no -encoders probe is involved.
func fakeFFmpeg(t *testing.T, okCalls int) (bin, calls string) {
	t.Helper()
	dir := t.TempDir()
	calls = filepath.Join(dir, "calls")
	bin = filepath.Join(dir, "ffmpeg")
	script := fmt.Sprintf("#!/bin/sh\necho x >> %q\n[ \"$(wc -l < %q)\" -le %d ] || exit 1\n", calls, calls, okCalls)
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return bin, calls
}

func callCount(t *testing.T, calls string) int {
	t.Helper()
	b, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(b), "\n")
}

func refOptions(coders ...mp3.Coder) *options {
	return &options{secs: 1, runs: 1, ref: true, refSecs: 1, bitrates: []int{64, 96}, coders: coders}
}

// The reference is timed once per bitrate and every coder's row at that
// bitrate carries that one measurement. timeRef calls ffmpeg twice per run
// (the start-up input, then the looped segment), so one run at two bitrates
// is four calls however many coders there are. The coder is listed twice to
// get two working rows; only parseCoders rejects a repeat.
func TestTimeFileTimesReferenceOncePerBitrate(t *testing.T) {
	bin, calls := fakeFFmpeg(t, 1<<30)
	tr := &timingRun{o: refOptions(mp3.CoderExhaustive, mp3.CoderExhaustive), stderr: io.Discard, ffmpeg: bin, tmp: t.TempDir()}
	tr.timeFile(t.Context(), sineWAV(t, t.TempDir(), fileA, 48000, 12000, 440, 0.5))
	if tr.failed != 0 || len(tr.results) != 4 {
		t.Fatalf("failed %d, results %d; want 0 and 4 (2 bitrates x 2 coder rows)", tr.failed, len(tr.results))
	}
	for i := range tr.results {
		if tr.results[i].ref == nil {
			t.Fatalf("row %d has no reference", i)
		}
	}
	if tr.results[0].ref != tr.results[1].ref || tr.results[2].ref != tr.results[3].ref || tr.results[0].ref == tr.results[2].ref {
		t.Error("rows of one bitrate must share one reference measurement, and bitrates must not")
	}
	if n := callCount(t, calls); n != 4 {
		t.Errorf("ffmpeg ran %d times, want 4 (2 calls per bitrate)", n)
	}
}

// A reference that fails drops that bitrate's rows and counts each of them
// as failed, next to the coder that could not encode; the rows of an earlier
// bitrate stay. The second coder is one the encoder rejects, so each bitrate
// has one row and one failed coder; ffmpeg works for the first bitrate's two
// calls and fails after that.
func TestTimeFileDropsRowsWhenReferenceFails(t *testing.T) {
	bin, _ := fakeFFmpeg(t, 2)
	tr := &timingRun{o: refOptions(mp3.CoderExhaustive, mp3.Coder(100)), stderr: io.Discard, ffmpeg: bin, tmp: t.TempDir()}
	tr.timeFile(t.Context(), sineWAV(t, t.TempDir(), fileA, 48000, 12000, 440, 0.5))
	if len(tr.results) != 1 || tr.results[0].kbps != 64 || tr.results[0].ref == nil {
		t.Fatalf("results %+v, want the 64 kbps row with its reference only", tr.results)
	}
	// 64 kbps: the rejected coder (1). 96 kbps: the rejected coder (1) and the
	// dropped row (1).
	if tr.failed != 3 {
		t.Errorf("failed %d, want 3", tr.failed)
	}
}
