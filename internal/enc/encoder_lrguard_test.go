package enc

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"
)

// TestEncodeGoldenForcedLR pins the L/R coding path: with the DECIDE phase
// forced to L/R (forceLRForTest), it freezes the stream hashes of
// TestEncodeGolden's three non-correlated inputs. The stereo hashes differ
// from TestEncodeGolden's because those inputs pick M/S on some frames, so a
// change to the L/R path that the M/S decision hides there still moves a hash
// here. The mono case is byte-identical to TestEncodeGolden's own mono hash
// (mono never consults msDecide, so forceLRForTest changes nothing for it).
//
// The hook is a plain package-level bool with no synchronization: this test
// must NOT call t.Parallel(), and restores the hook via t.Cleanup so it
// cannot leak into other tests (including repeated runs under -count>1,
// where each run sets and restores it independently).
func TestEncodeGoldenForcedLR(t *testing.T) {
	forceLRForTest = true
	t.Cleanup(func() { forceLRForTest = false })

	// The three non-correlated TestEncodeGolden cases with their forced-L/R
	// hashes.
	cases := []struct {
		name                 string
		sampleRate, ch, kbps int
		wantHex              string
	}{
		{"44100_2ch_128kbps", 44100, 2, 128, "3e42d82c14ea79d99d70536174dd64d10d7fd45906483e9f30d0faf583f30ae2"},
		{"48000_1ch_320kbps", 48000, 1, 320, mono320GoldenSHA},
		{"32000_2ch_32kbps", 32000, 2, 32, "b8d9cc76c5ed0cd544cac7dfc94999ae31f61f179f778502b475b494645ab315"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cfg := Config{SampleRate: c.sampleRate, Channels: c.ch, BitrateKbps: c.kbps}
			e, err := New(cfg)
			if err != nil {
				t.Fatalf("New: %v", err)
			}

			// Identical input construction to TestEncodeGolden's
			// non-correlated cases: same seed derivation, 4 frames of amp-1.0
			// planar LCG samples.
			seed := uint64(c.sampleRate)<<32 | uint64(c.kbps)<<8 | uint64(c.ch)
			var stream []byte
			for f := range 4 {
				samples := planarSamples(&seed, c.ch, 1.0)
				stream, err = e.EncodeFrame(stream, samples)
				if err != nil {
					t.Fatalf("frame %d: EncodeFrame: %v", f, err)
				}
			}

			sum := sha256.Sum256(stream)
			got := hex.EncodeToString(sum[:])
			if got != c.wantHex {
				t.Fatalf("forced-L/R sha256 = %s, want forced-L/R golden %s", got, c.wantHex)
			}
		})
	}
}
