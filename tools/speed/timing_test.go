//go:build unix

package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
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

func refOptions() *options {
	return &options{secs: 1, runs: 1, ref: true, refSecs: 1, bitrates: []int{64, 96}}
}

// The reference is timed once per bitrate and that bitrate's row carries the
// measurement. timeRef calls ffmpeg twice per run (the start-up input, then
// the looped segment), so one run at two bitrates is four calls.
func TestTimeFileTimesReferenceOncePerBitrate(t *testing.T) {
	bin, calls := fakeFFmpeg(t, 1<<30)
	tr := &timingRun{o: refOptions(), stderr: io.Discard, ffmpeg: bin, tmp: t.TempDir()}
	tr.timeFile(t.Context(), sineWAV(t, t.TempDir(), fileA, 48000, 12000, 440, 0.5))
	if tr.failed != 0 || len(tr.results) != 2 {
		t.Fatalf("failed %d, results %d; want 0 and 2 (one row per bitrate)", tr.failed, len(tr.results))
	}
	for i := range tr.results {
		if tr.results[i].ref == nil {
			t.Fatalf("row %d has no reference", i)
		}
	}
	if tr.results[0].ref == tr.results[1].ref {
		t.Error("bitrates must not share one reference measurement")
	}
	if n := callCount(t, calls); n != 4 {
		t.Errorf("ffmpeg ran %d times, want 4 (2 calls per bitrate)", n)
	}
}

// A reference that fails drops that bitrate's row and counts it as failed;
// the row of an earlier bitrate stays. ffmpeg works for the first bitrate's
// two calls and fails after that.
func TestTimeFileDropsRowsWhenReferenceFails(t *testing.T) {
	bin, _ := fakeFFmpeg(t, 2)
	tr := &timingRun{o: refOptions(), stderr: io.Discard, ffmpeg: bin, tmp: t.TempDir()}
	tr.timeFile(t.Context(), sineWAV(t, t.TempDir(), fileA, 48000, 12000, 440, 0.5))
	if len(tr.results) != 1 || tr.results[0].kbps != 64 || tr.results[0].ref == nil {
		t.Fatalf("results %+v, want the 64 kbps row with its reference only", tr.results)
	}
	// 96 kbps: the dropped row.
	if tr.failed != 1 {
		t.Errorf("failed %d, want 1", tr.failed)
	}
}

// An input the encoder rejects (22050 Hz is not an MPEG-1 rate) counts one
// failure per bitrate, keeps no row and never runs the reference for it.
func TestTimeFileCountsRejectedInput(t *testing.T) {
	bin, calls := fakeFFmpeg(t, 1<<30)
	tr := &timingRun{o: refOptions(), stderr: io.Discard, ffmpeg: bin, tmp: t.TempDir()}
	tr.timeFile(t.Context(), sineWAV(t, t.TempDir(), fileA, 22050, 12000, 440, 0.5))
	if tr.failed != 2 || len(tr.results) != 0 {
		t.Fatalf("failed %d, results %d; want 2 and 0 (one failure per bitrate)", tr.failed, len(tr.results))
	}
	if _, err := os.Stat(calls); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("ffmpeg ran for an input the encoder rejected (call log: %v)", err)
	}
}
