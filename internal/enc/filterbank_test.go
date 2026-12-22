package enc

import (
	"math"
	"testing"

	"github.com/tphakala/go-mp3/internal/testsignal"
)

// ulpDistance walks the float64 sequence from a towards b with
// math.Nextafter and returns the number of representable steps between
// them, capped at maxULP+1 so a badly wrong value fails fast instead of
// looping. This sidesteps the bit-pattern sign-boundary pitfalls of a
// direct integer-bits subtraction.
const maxULP = 4

func ulpDistance(a, b float64) int {
	if a == b {
		return 0
	}
	for steps := 1; steps <= maxULP; steps++ {
		a = math.Nextafter(a, b)
		if a == b {
			return steps
		}
	}
	return maxULP + 1
}

// closeToFormula reports whether a committed table literal agrees with its
// recomputed formula value closely enough to prove the transcription, while
// tolerating cross-architecture libm variance. math.Cos and math.Sin are not
// bit-identical across amd64 and arm64; near a zero crossing the result is a
// tiny residual whose ULP distance explodes even though the absolute error is
// negligible. The committed literals are the runtime truth, used identically on
// every arch, so this check only guards the transcription. cos/sin values live in [-1,1], so the worst
// cross-arch absolute difference is a few ULP at magnitude 1, far below absTol,
// while a real formula error is orders of magnitude larger and still fails.
func closeToFormula(got, want float64) bool {
	const absTol = 1e-12
	return math.Abs(got-want) <= absTol || ulpDistance(got, want) <= 1
}

// TestFBWindowChecksum guards fbWindow's 512 committed literals against
// accidental edits with a golden sha256 over their float64 bit patterns,
// same pattern as TestHuffmanTablesMatchOracle
// (internal/dec/huffman_test.go:31). Frozen on first run.
func TestFBWindowChecksum(t *testing.T) {
	const wantHex = "7995d3fca1baed4209c9d0d609a8c8db3a024967498685731ed78e782e43178b"

	got := sha256Float64s(fbWindow[:]...)
	if got != wantHex {
		t.Fatalf("fbWindow checksum = %s, want %s", got, wantHex)
	}
}

// TestFBWindowStructure documents fbWindow's shape with cheap, independent
// sentinel checks so a wrong-sized or grossly mistranscribed table fails
// fast without needing the exact checksum: 512 entries, C[0] == 0, the peak
// magnitude sits near the center, and the coefficient sum is within 10% of
// a value frozen on first run (a transcription tripwire: a single digit
// dropped or a sign flipped on a large coefficient blows this by far more
// than 10%).
func TestFBWindowStructure(t *testing.T) {
	if len(fbWindow) != 512 {
		t.Fatalf("len(fbWindow) = %d, want 512", len(fbWindow))
	}
	if fbWindow[0] != 0 {
		t.Fatalf("fbWindow[0] = %v, want 0", fbWindow[0])
	}

	peakIdx := 0
	for i, v := range fbWindow {
		if math.Abs(v) > math.Abs(fbWindow[peakIdx]) {
			peakIdx = i
		}
	}
	if peakIdx < 200 || peakIdx > 312 {
		t.Fatalf("peak magnitude at index %d, want within [200, 312]", peakIdx)
	}

	sum := 0.0
	for _, v := range fbWindow {
		sum += v
	}
	const wantSum = 0.04419612813949585
	if math.Abs(sum-wantSum) > math.Abs(wantSum)*0.10 {
		t.Fatalf("fbWindow sum = %v, want within 10%% of %v", sum, wantSum)
	}
}

// TestFBSineConcentration feeds a 3-granule sine at each test band's center
// frequency and checks the analysis output concentrates there: at least 99%
// of the output energy in granules after the first lands in bands b-1..b+1,
// and every band at distance >= 3 from b sits at least 80 dB below b's own
// level. A single wrong window digit of meaningful magnitude breaks the
// stopband and fails this test long before TestReconstructionGate would
// catch it.
//
// Bands 0 and 31 (DC-adjacent and Nyquist-adjacent, with only one interior
// neighbor) are included alongside the interior bands: measured with
// `go test -run TestFBSineConcentration -v` plus temporary instrumentation,
// every band (0, 1, 5, 15, 30, 31) lands at ~100% near-band concentration
// and a worst-case stopband around -106 dB, both comfortably inside the
// interior thresholds below, so no per-band relaxation is needed.
func TestFBSineConcentration(t *testing.T) {
	const sr = 44100.0
	const granules = 3
	const samplesPerGranule = 18 * 32

	for _, b := range []int{0, 1, 5, 15, 30, 31} {
		freq := (float64(b) + 0.5) * sr / 64
		pcm := make([]float32, HistoryLen+granules*samplesPerGranule)
		for n := range granules * samplesPerGranule {
			pcm[HistoryLen+n] = float32(math.Sin(2 * math.Pi * freq * float64(n) / sr))
		}
		var outs [granules][576]float32
		for g := range granules {
			AnalyzeSubbands((*[HistoryLen + 576]float32)(pcm[g*samplesPerGranule:]), &outs[g])
		}

		// Per-band energy over granules after the first (steady state).
		var energy [32]float64
		for g := 1; g < granules; g++ {
			for tt := range 18 {
				for band := range 32 {
					v := float64(outs[g][tt*32+band])
					energy[band] += float64(v * v)
				}
			}
		}

		total := 0.0
		for _, e := range energy {
			total += e
		}
		near := 0.0
		for band := b - 1; band <= b+1; band++ {
			if band >= 0 && band < 32 {
				near += energy[band]
			}
		}
		if total <= 0 {
			t.Fatalf("band %d: zero total energy", b)
		}
		if frac := near / total; frac < 0.99 {
			t.Fatalf("band %d: bands %d..%d hold %.4f%% of energy, want >= 99%%", b, b-1, b+1, frac*100)
		}

		peak := energy[b]
		for i := range 32 {
			dist := i - b
			if dist < 0 {
				dist = -dist
			}
			if dist < 3 {
				continue
			}
			if energy[i] <= 0 {
				continue
			}
			db := 10 * math.Log10(energy[i]/peak)
			if db > -80 {
				t.Fatalf("band %d: band %d (distance %d) at %.1f dB, want <= -80 dB", b, i, dist, db)
			}
		}
	}
}

// TestFilterbankMatchesDefinition compares AnalyzeSubbands with the flow chart
// of ISO/IEC 11172-3 C.1.3 in float64: window, partial sums and the 32x64
// matrix cos((2i+1)(j-16)pi/64). The granule follows real history.
func TestFilterbankMatchesDefinition(t *testing.T) {
	seed := uint64(1)
	var hist [HistoryLen + 576]float32
	for i := range hist {
		hist[i] = float32(testsignal.LCGSigned(&seed))
	}
	var sub [576]float32
	AnalyzeSubbands(&hist, &sub)

	var want, got [576]float64
	for tt := range 18 {
		newest := HistoryLen + tt*32 + 31
		var y [64]float64
		for i, c := range fbWindow {
			y[i%64] += float64(float64(hist[newest-i]) * PCMScale * c)
		}
		for b := range 32 {
			sum := 0.0
			for j := range 64 {
				sum += float64(math.Cos(float64((2*b+1)*(j-16))*math.Pi/64) * y[j])
			}
			want[tt*32+b], got[tt*32+b] = sum, float64(sub[tt*32+b])
		}
	}
	requireSNR(t, "subbands", got[:], want[:], 120) // measured 131 dB
}

// BenchmarkAnalyzeSubbands measures the analysis filterbank of one granule.
func BenchmarkAnalyzeSubbands(b *testing.B) {
	seed := uint64(1)
	var hist [HistoryLen + 576]float32
	for i := range hist {
		hist[i] = float32(testsignal.LCGSigned(&seed))
	}
	var sub [576]float32
	b.ReportAllocs()
	for b.Loop() {
		AnalyzeSubbands(&hist, &sub)
	}
}
