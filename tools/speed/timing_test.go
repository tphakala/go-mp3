//go:build unix

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// writeFFmpeg writes an executable shell script named ffmpeg into dir.
func writeFFmpeg(t *testing.T, dir, script string) string {
	t.Helper()
	bin := filepath.Join(dir, "ffmpeg")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return bin
}

// fakeFFmpeg writes a shell script that appends one line to a call log and
// exits 0 for its first okCalls calls and 1 after that. timeFile takes the
// binary path as given, so no -encoders probe is involved.
func fakeFFmpeg(t *testing.T, okCalls int) (bin, calls string) {
	t.Helper()
	dir := t.TempDir()
	calls = filepath.Join(dir, "calls")
	bin = writeFFmpeg(t, dir, fmt.Sprintf(`echo x >> %q; [ "$(wc -l < %q)" -le %d ] || exit 1`, calls, calls, okCalls))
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

// An interrupt that lands while -ref is still looking for its encoder ends
// the run as interrupted, not as a setup error. A terminal signals ffmpeg too,
// so here the probe has failed before ctx is cancelled.
func TestInterruptedRefSetupIsInterrupted(t *testing.T) {
	bin := writeFFmpeg(t, t.TempDir(), "exit 1")
	path := sineWAV(t, t.TempDir(), fileA, 48000, 12000, 440, 0.5)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	setInterruptGrace(t, time.Minute)            // the cancel below must land in it, however slow the host
	time.AfterFunc(200*time.Millisecond, cancel) // well after the fake has exited
	var out, errb bytes.Buffer
	if code := run(ctx, []string{flagRef, flagFFmpeg, bin, flagSecs, "1", flagBitrates, "64", path}, &out, &errb); code != exitInterrupted {
		t.Errorf("exit %d, want %d\nstderr: %s", code, exitInterrupted, errb.String())
	}
}

// An ffmpeg without libmp3lame stays a setup error when nothing interrupts the
// run.
func TestFailedRefSetupIsSetupError(t *testing.T) {
	bin := writeFFmpeg(t, t.TempDir(), "echo aac")
	path := sineWAV(t, t.TempDir(), fileA, 48000, 12000, 440, 0.5)
	var out, errb bytes.Buffer
	code := run(t.Context(), []string{flagRef, flagFFmpeg, bin, flagSecs, "1", flagBitrates, "64", path}, &out, &errb)
	if code != exitSetup || !strings.Contains(errb.String(), "without libmp3lame") {
		t.Errorf("exit %d, want %d and a missing encoder\nstderr: %s", code, exitSetup, errb.String())
	}
}

// cancelOnFailure is a stderr that cancels a run shortly after a reference
// failed.
type cancelOnFailure struct {
	bytes.Buffer
	cancel context.CancelFunc
}

func (w *cancelOnFailure) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte("reference:")) {
		time.AfterFunc(20*time.Millisecond, w.cancel)
	}
	return w.Buffer.Write(p)
}

// An interrupt that kills the last case's reference encode leaves the previous
// -json file in place. A terminal signals ffmpeg too, so here every case is
// over before ctx is cancelled.
func TestInterruptedLastCaseKeepsJSON(t *testing.T) {
	dir := t.TempDir()
	bin := writeFFmpeg(t, dir, `[ "$2" = -encoders ] || exit 1; echo libmp3lame`)
	const old = "previous results"
	jsonPath := filepath.Join(dir, "out.json")
	if err := os.WriteFile(jsonPath, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	path := sineWAV(t, dir, fileA, 48000, 12000, 440, 0.5)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var out bytes.Buffer
	setInterruptGrace(t, time.Minute) // the cancel must land in it, however slow the host
	errw := &cancelOnFailure{cancel: cancel}
	args := []string{flagRef, flagFFmpeg, bin, flagSecs, "1", flagBitrates, "64", flagJSON, jsonPath, path}
	if code := run(ctx, args, &out, errw); code != exitInterrupted {
		t.Errorf("exit %d, want %d\nstderr: %s", code, exitInterrupted, errw.String())
	}
	if b, err := os.ReadFile(jsonPath); err != nil || string(b) != old {
		t.Errorf("JSON file holds %q (err %v), want the previous one", b, err)
	}
}

// An ffmpeg wrapper that exits 0 but leaks a child holding its pipes does not
// block either call. The encoder list is complete, so the probe accepts it. The
// timed run waited for the child, so it is an error, not a slow measurement.
// The child writes in a loop, so it dies of SIGPIPE once the pipe is closed.
func TestFFmpegLeakedChild(t *testing.T) {
	bin := writeFFmpeg(t, t.TempDir(), "echo libmp3lame; (while echo >&2; do sleep 1; done) &")
	probe, timed := make(chan error, 1), make(chan error, 1)
	go func() { _, err := findFFmpeg(t.Context(), bin); probe <- err }()
	go func() { _, _, err := runFFmpeg(t.Context(), bin, nil); timed <- err }()
	timeout := time.After(time.Minute)
	for range 2 {
		select {
		case err := <-probe:
			if err != nil {
				t.Errorf("encoder probe: %v, want no error", err)
			}
		case err := <-timed:
			if !errors.Is(err, exec.ErrWaitDelay) {
				t.Errorf("timed run: %v, want exec.ErrWaitDelay", err)
			}
		case <-timeout:
			t.Fatal("a leaked child blocked ffmpeg's caller")
		}
	}
}
