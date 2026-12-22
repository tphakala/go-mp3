package pcm

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"path/filepath"
	"testing"

	mp3 "github.com/tphakala/go-mp3"
)

// TestDecodeFixturesS16Hash freezes the default S16 output of Read over every
// committed fixture, corrupt streams included, so a change in rounding,
// clamping, channel conversion, gapless trim or resync that moves a byte of it
// fails here. TestStreamingConformance compares float32 output, and only on the
// ISO vectors.
func TestDecodeFixturesS16Hash(t *testing.T) {
	// Read delivers the samples decoded before the error, and they are hashed
	// too. A fixture not listed must end cleanly.
	wantErr := map[string]error{"corrupt_truncated.mp3": mp3.ErrCorruptStream}
	paths := fixturePaths(t)
	if len(paths) == 0 {
		t.Fatal("no fixtures")
	}
	h := sha256.New()
	for _, p := range paths {
		name := filepath.Base(p)
		d, err := NewDecoder(bytes.NewReader(readFixture(t, p)))
		if err != nil {
			t.Fatalf("%s: NewDecoder: %v", name, err)
		}
		out, err := io.ReadAll(d)
		if !errors.Is(err, wantErr[name]) {
			t.Errorf("%s: decode ended with %v, want %v", name, err, wantErr[name])
		}
		t.Logf("%s %d %x %v", name, len(out), sha256.Sum256(out), err)
		h.Write([]byte(name))
		h.Write(out)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != "1468e0502e756e8503226ccd2c29e9dfd2246267b8b4185f2659bc31846a439f" {
		t.Errorf("fixture S16 hash = %s; it changes when a file in testdata/fixtures is added, replaced or renamed, or when the S16 output on one changes; re-freeze it only when that change is intended", got)
	}
}
