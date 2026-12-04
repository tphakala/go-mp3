package main

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/tphakala/go-mp3"
)

const (
	hexA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	hexB = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
)

func TestParseHashList(t *testing.T) {
	t.Run("round trip", func(t *testing.T) {
		want := []hashEntry{
			{Name: fileA, InSHA: hexA, Secs: 30, Kbps: 128, Coder: mp3.CoderExhaustive, OutSHA: hexB},
			{Name: "tone+noise-stereo-44k.wav", InSHA: hexB, Secs: 0, Kbps: 64, Coder: mp3.CoderExhaustive, OutSHA: hexA},
		}
		text := "# header\n\n" + want[0].String() + "\n# note\n" + want[1].String() + "\n\n"
		got, err := parseHashList(strings.NewReader(text))
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
			t.Errorf("parsed %+v, want %+v", got, want)
		}
	})

	good := hexA + " 30 128 " + exhaustive + " " + hexB
	rejects := []struct{ name, text string }{
		{"five fields (the list format without a coder)", "a.wav " + hexA + " 30 128 " + hexB + "\n"},
		{"four fields", "a.wav " + hexA + " 30 128\n"},
		{"seven fields", "a.wav " + good + " extra\n"},
		{"unknown coder", "a.wav " + hexA + " 30 128 turbo " + hexB + "\n"},
		{"coder as a number", "a.wav " + hexA + " 30 128 1 " + hexB + "\n"},
		{"short hash", "a.wav " + hexA[:63] + " 30 128 " + exhaustive + " " + hexB + "\n"},
		{"uppercase hash", "a.wav " + strings.ToUpper(hexB) + " 30 128 " + exhaustive + " " + hexB + "\n"},
		{"non-numeric secs", "a.wav " + hexA + " x 128 " + exhaustive + " " + hexB + "\n"},
		{"negative secs", "a.wav " + hexA + " -1 128 " + exhaustive + " " + hexB + "\n"},
		{"zero kbps", "a.wav " + hexA + " 30 0 " + exhaustive + " " + hexB + "\n"},
		{"kbps that would wrap to a legal one", "a.wav " + hexA + " 30 2305843009213694080 " + exhaustive + " " + hexB + "\n"},
		{"kbps outside the legal set", "a.wav " + hexA + " 30 100 " + exhaustive + " " + hexB + "\n"},
		{"duplicate case", "a.wav " + good + "\na.wav " + good + "\n"},
		{"path in name", "dir/a.wav " + good + "\n"},
		{"no entries", "# only a comment\n\n"},
	}
	for _, tt := range rejects {
		t.Run("reject "+tt.name, func(t *testing.T) {
			if got, err := parseHashList(strings.NewReader(tt.text)); err == nil {
				t.Errorf("parsed %+v, want an error", got)
			}
		})
	}

	t.Run("same name at another bitrate is not a duplicate", func(t *testing.T) {
		text := "a.wav " + hexA + " 30 96 " + exhaustive + " " + hexB + "\na.wav " + hexA + " 30 128 " + exhaustive + " " + hexB + "\n"
		if _, err := parseHashList(strings.NewReader(text)); err != nil {
			t.Error(err)
		}
	})
}

// A case's identity includes its coder: one (file, secs, kbps) under two coders
// is two cases, and under one coder a duplicate. The list knows one coder so
// far, so the test registers a second name for its duration.
func TestParseHashListKeysByCoder(t *testing.T) {
	const other = "other"
	saved := coderNames
	coderNames = append(slices.Clone(coderNames), coderEntry{mp3.Coder(100), other})
	t.Cleanup(func() { coderNames = saved })

	line := func(coder, out string) string { return "a.wav " + hexA + " 30 128 " + coder + " " + out + "\n" }
	entries, err := parseHashList(strings.NewReader(line(exhaustive, hexA) + line(other, hexB)))
	if err != nil {
		t.Fatalf("one case under two coders: %v", err)
	}
	if len(entries) != 2 || entries[0].Coder != mp3.CoderExhaustive || entries[1].Coder != mp3.Coder(100) {
		t.Errorf("parsed %+v, want one entry per coder", entries)
	}
	if _, err := parseHashList(strings.NewReader(line(other, hexA) + line(other, hexB))); err == nil {
		t.Error("one case twice under one coder was accepted")
	}
}

// -check encodes each line with the coder the line names, and -record writes
// one line per coder it is given. The list knows one working coder so far, so
// the test registers a second name whose number the encoder rejects: a line
// naming it must come out as an error, whatever coder is the default or first.
func TestCheckAndRecordUseEachCoder(t *testing.T) {
	const other = "other"
	saved := coderNames
	coderNames = append(slices.Clone(coderNames), coderEntry{mp3.Coder(100), other})
	t.Cleanup(func() { coderNames = saved })

	f := newCheckFixture(t)
	b, err := os.ReadFile(f.list)
	if err != nil {
		t.Fatal(err)
	}
	var otherLine string
	for l := range strings.SplitSeq(strings.TrimSpace(string(b)), "\n") {
		if strings.HasPrefix(l, fileA+" ") {
			otherLine = strings.Replace(l, " "+exhaustive+" ", " "+other+" ", 1)
		}
	}
	if otherLine == "" {
		t.Fatalf("no line for %s in the recorded list:\n%s", fileA, b)
	}
	if err := os.WriteFile(f.list, append(b, []byte(otherLine+"\n")...), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out := f.check(t)
	if code != exitFailed || !hasLine(out, "ok "+fileA+" 1 64 "+exhaustive) || !hasLine(out, "error "+fileA+" 1 64 "+other+":") {
		t.Errorf("exit %d, want 1 with ok for exhaustive and an error for %s:\n%s", code, other, out)
	}

	var rec, errb bytes.Buffer
	args := []string{flagRecord, flagSecs, "1", flagBitrates, "64", flagCoders, exhaustive + "," + other, filepath.Join(f.dir, fileA)}
	if code := run(t.Context(), args, &rec, &errb); code != exitFailed {
		t.Errorf("record exit %d, want 1 (one coder cannot encode)", code)
	}
	if n := strings.Count(rec.String(), "\n"); n != 1 || !strings.Contains(rec.String(), " "+exhaustive+" ") {
		t.Errorf("record wrote %d lines, want the one exhaustive line:\n%s", n, rec.String())
	}
	if !strings.Contains(errb.String(), "("+other+")") {
		t.Errorf("record never tried the second coder:\n%s", errb.String())
	}
}

// checkFixture is three short mono files and a list recorded from them.
type checkFixture struct {
	dir, list string
	names     []string
}

func newCheckFixture(t *testing.T) *checkFixture {
	t.Helper()
	dir := t.TempDir()
	f := &checkFixture{dir: dir, list: filepath.Join(dir, "list.txt"), names: []string{fileA, "b.wav", "c.wav"}}
	args := make([]string, 0, 7+len(f.names))
	args = append(args, flagRecord, flagSecs, "1", flagBitrates, "64", flagCoders, exhaustive)
	for i, name := range f.names {
		args = append(args, sineWAV(t, dir, name, 48000, 12000, 440*float64(i+1), 0.5))
	}
	var out, errb bytes.Buffer
	if code := run(t.Context(), args, &out, &errb); code != exitOK {
		t.Fatalf("record exited %d: %s", code, errb.String())
	}
	if strings.Contains(out.String(), dir) {
		t.Errorf("record output carries the directory path:\n%s", out.String())
	}
	if err := os.WriteFile(f.list, out.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return f
}

// check runs -check and returns the exit code and stdout.
func (f *checkFixture) check(t *testing.T) (code int, stdout string) {
	t.Helper()
	var out, errb bytes.Buffer
	code = run(t.Context(), []string{flagCheck, flagCorpus, f.dir, flagList, f.list}, &out, &errb)
	if strings.Contains(out.String(), f.dir) {
		t.Errorf("check output carries the directory path:\n%s", out.String())
	}
	return code, out.String()
}

// breakOutput replaces the output hash of name's entry in the list.
func (f *checkFixture) breakOutput(t *testing.T, name string) {
	t.Helper()
	b, err := os.ReadFile(f.list)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	for i, l := range lines {
		if strings.HasPrefix(l, name+" ") {
			lines[i] = l[:len(l)-64] + strings.Repeat("0", 64)
		}
	}
	if err := os.WriteFile(f.list, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func hasLine(out, prefix string) bool {
	for l := range strings.SplitSeq(out, "\n") {
		if strings.HasPrefix(l, prefix) {
			return true
		}
	}
	return false
}

func TestCheckOutcomes(t *testing.T) {
	t.Run("unchanged", func(t *testing.T) {
		f := newCheckFixture(t)
		code, out := f.check(t)
		if code != exitOK {
			t.Errorf("exit %d, want 0:\n%s", code, out)
		}
		for _, name := range f.names {
			if !hasLine(out, "ok "+name+" 1 64 "+exhaustive) {
				t.Errorf("no ok line for %s:\n%s", name, out)
			}
		}
		if !hasLine(out, "checked 3 cases: 3 ok, 0 mismatch, 0 error, 0 missing, 0 input-changed") {
			t.Errorf("summary line wrong:\n%s", out)
		}
	})

	t.Run("output hash differs", func(t *testing.T) {
		f := newCheckFixture(t)
		f.breakOutput(t, "b.wav")
		code, out := f.check(t)
		if code != exitFailed {
			t.Errorf("exit %d, want 1:\n%s", code, out)
		}
		if !hasLine(out, "mismatch b.wav 1 64 exhaustive got ") || !hasLine(out, "ok a.wav") || !hasLine(out, "ok c.wav") {
			t.Errorf("want mismatch for b.wav and ok for the others:\n%s", out)
		}
	})

	// A partial corpus must never pass, and a replaced recording must not be
	// reported as an encoder regression.
	t.Run("missing input", func(t *testing.T) {
		f := newCheckFixture(t)
		if err := os.Remove(filepath.Join(f.dir, "b.wav")); err != nil {
			t.Fatal(err)
		}
		code, out := f.check(t)
		if code != exitUnverified {
			t.Errorf("exit %d, want 4:\n%s", code, out)
		}
		if !hasLine(out, "missing b.wav 1 64 exhaustive") || !hasLine(out, "ok a.wav") || !hasLine(out, "ok c.wav") || hasLine(out, "mismatch") {
			t.Errorf("want missing for b.wav and ok for the others:\n%s", out)
		}
	})

	t.Run("changed input", func(t *testing.T) {
		f := newCheckFixture(t)
		sineWAV(t, f.dir, "c.wav", 48000, 12000, 1234, 0.25)
		code, out := f.check(t)
		if code != exitUnverified {
			t.Errorf("exit %d, want 4:\n%s", code, out)
		}
		if !hasLine(out, "input-changed c.wav 1 64 exhaustive got ") || !hasLine(out, "ok a.wav") || hasLine(out, "mismatch") {
			t.Errorf("want input-changed for c.wav, not a mismatch:\n%s", out)
		}
	})

	t.Run("mismatch outranks unverified inputs", func(t *testing.T) {
		f := newCheckFixture(t)
		if err := os.Remove(filepath.Join(f.dir, "b.wav")); err != nil {
			t.Fatal(err)
		}
		f.breakOutput(t, fileA)
		if code, out := f.check(t); code != exitFailed {
			t.Errorf("exit %d, want 1:\n%s", code, out)
		}
	})
}

// TestCommittedHashListParses catches a committed list damaged by a merge or
// written in a format the parser no longer reads.
func TestCommittedHashListParses(t *testing.T) {
	f, err := os.Open(filepath.Join("testdata", "output-hashes.txt"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if _, err := parseHashList(f); err != nil {
		t.Fatal(err)
	}
}

// An unsupported rate or bitrate must be rejected before any output buffer is
// sized from it: rate 100 at 128 kbps would size 737 KB for one frame, and a
// typo such as -bitrates 128000 hundreds of MB, before the encoder's own error.
func TestEncodeHashValidatesBeforeSizing(t *testing.T) {
	pcm := [][]float32{make([]float32, 1152)}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err := encodeHash(pcm, 100, 128, mp3.CoderExhaustive)
	runtime.ReadMemStats(&after)
	if err == nil {
		t.Fatal("rate 100 was accepted")
	}
	if grown := after.TotalAlloc - before.TotalAlloc; grown > 256<<10 {
		t.Errorf("rejecting the rate still allocated %d bytes", grown)
	}
}
