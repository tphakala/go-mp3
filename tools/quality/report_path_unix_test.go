//go:build unix

package main

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// TestCheckReportPath: a path passes when the report can be written after the
// grid, and the check changes nothing on disk.
func TestCheckReportPath(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("mode bits do not stop root")
	}
	const old = "previous report"
	dir := t.TempDir()
	in := func(name string) string { return filepath.Join(dir, name) }
	locked := in("locked")
	if err := os.Mkdir(locked, 0o700); err != nil {
		t.Fatal(err)
	}
	files := map[string]os.FileMode{in("existing"): 0o600, in("read-only"): 0o400, filepath.Join(locked, "existing"): 0o600}
	for path, mode := range files {
		if err := os.WriteFile(path, []byte(old), mode); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(in("write-only"), nil, 0o200); err != nil {
		t.Fatal(err)
	}
	// Mode 0, so the check would fail if it opened the FIFO.
	if err := syscall.Mkfifo(in("fifo"), 0); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("locked/new", in("link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })

	for _, c := range []struct {
		name, path string
		ok         bool
	}{
		{"new file", in("new"), true},
		{"existing file", in("existing"), true},
		{"read-only file", in("read-only"), false},
		{"write-only file", in("write-only"), false}, // os.Create opens read-write
		{"directory", dir, false},
		{"empty path", "", false},
		{"new file in a read-only directory", filepath.Join(locked, "new"), false},
		{"existing file in a read-only directory", filepath.Join(locked, "existing"), true},
		{"link to a new file in a read-only directory", in("link"), false},
		{"new file after a missing directory and ..", dir + "/missing/../new", false},
		{"fifo", in("fifo"), true},
		{"null device", os.DevNull, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			if _, err := checkReportPath(c.path); (err == nil) != c.ok {
				t.Fatalf("checkReportPath: %v, want ok %v", err, c.ok)
			}
		})
	}
	// Both reports may go to one device: neither overwrites the other there.
	if err := checkReports(&options{out: os.DevNull, jsonOut: os.DevNull}); err != nil {
		t.Errorf("checkReports with both reports on the null device: %v", err)
	}

	for path := range files {
		if b, err := os.ReadFile(path); err != nil || string(b) != old {
			t.Errorf("%s holds %q (err %v), want it untouched", path, b, err)
		}
	}
	if names := cacheEntries(t, dir); len(names) != 6 {
		t.Errorf("directory holds %v, want only the six entries made here", names)
	}
}

// TestStoreScoreMode: a cache entry gets the mode of any new file, 0644 less
// the umask, so other users of a shared cache directory can read it.
func TestStoreScoreMode(t *testing.T) {
	defer syscall.Umask(syscall.Umask(0o007))
	entry := filepath.Join(t.TempDir(), "entry")
	storeScore(entry, 4.25)
	info, err := os.Stat(entry)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o640 {
		t.Fatalf("entry mode %v under umask 007, want 0640", got)
	}
}
