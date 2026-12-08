package quality

import (
	"math"
	"slices"
	"testing"

	"github.com/tphakala/go-mp3/internal/testsignal"
)

// genTone returns n samples of a sine at f Hz with the given amplitude.
func genTone(n, sampleRate int, f, amp float64) []float64 {
	x := make([]float64, n)
	for i := range x {
		x[i] = amp * math.Sin(2*math.Pi*f*float64(i)/float64(sampleRate))
	}
	return x
}

// genNoise returns deterministic uniform noise in [-amp, amp], through the
// project's shared generator rather than a local copy of its constants.
func genNoise(n int, amp float64, seed uint64) []float64 {
	x := make([]float64, n)
	for i := range x {
		x[i] = testsignal.LCGSigned(&seed) * amp
	}
	return x
}

func addSignals(a, b []float64) []float64 {
	out := make([]float64, len(a))
	for i := range a {
		out[i] = a[i] + b[i]
	}
	return out
}

func TestSNRIdenticalIsCapped(t *testing.T) {
	x := genTone(44100, 44100, 1000, 0.5)
	if got := SNR(x, x); got != SNRCap {
		t.Fatalf("SNR(x, x) = %v, want cap %v", got, SNRCap)
	}
}

// TestSNRKnownNoise adds noise of a known RMS and checks SNR within 0.2 dB
// of the analytic value (sine RMS = amp/sqrt(2); uniform noise RMS =
// amp/sqrt(3)).
func TestSNRKnownNoise(t *testing.T) {
	const n = 1 << 16
	ref := genTone(n, 48000, 997, 0.5)
	noise := genNoise(n, 0.01, 7)
	got := SNR(ref, addSignals(ref, noise))
	want := 20 * math.Log10((0.5/math.Sqrt2)/(0.01/math.Sqrt(3)))
	if math.Abs(got-want) > 0.2 {
		t.Fatalf("SNR = %v, want %v +/- 0.2", got, want)
	}
}

func TestCompareFittedGain(t *testing.T) {
	left := []float64{0.5, -0.5}
	right := []float64{0.25, -0.25}
	m := Compare([][]float64{left}, [][]float64{right}, 44100)
	if m.Gain != 0.5 || m.CompensatedSNR != SNRCap || m.SNR != 10*math.Log10(4) {
		t.Fatalf("half level: gain %g, compensated SNR %g, raw SNR %g", m.Gain, m.CompensatedSNR, m.SNR)
	}

	// Attenuate only the louder channel. Its fourfold energy weights the
	// common gain to (4*0.5 + 1)/5. The channel SNRs use amplitude ratios
	// 0.6/0.1 and 0.6/0.4, with a geometric mean of 3.
	m = Compare([][]float64{left, right}, [][]float64{right, right}, 44100)
	want := 20 * math.Log10(3)
	if m.Gain != 0.6 || !(math.Abs(m.CompensatedSNR-want) < 1e-12) {
		t.Fatalf("stereo: gain %g, compensated SNR %g, want 0.6 and %g", m.Gain, m.CompensatedSNR, want)
	}

	m = Compare([][]float64{{0, 0}}, [][]float64{right}, 44100)
	if !math.IsNaN(m.Gain) || !math.IsNaN(m.CompensatedSNR) {
		t.Fatalf("silent reference: gain %g, compensated SNR %g, want NaN", m.Gain, m.CompensatedSNR)
	}

	// One silent reference channel: the gain is fitted on the other one, and
	// CompensatedSNR is NaN because it is a mean of per-channel figures, as
	// SNR is. A figure pooled across channels would be finite here.
	m = Compare([][]float64{left, {0, 0}}, [][]float64{right, right}, 44100)
	if m.Gain != 0.5 || !math.IsNaN(m.CompensatedSNR) {
		t.Fatalf("one silent channel: gain %g, compensated SNR %g, want 0.5 and NaN", m.Gain, m.CompensatedSNR)
	}

	m = Compare([][]float64{left}, nil, 44100)
	if !math.IsNaN(m.Gain) || !math.IsNaN(m.CompensatedSNR) {
		t.Fatalf("mismatched channels: gain %g, compensated SNR %g, want NaN", m.Gain, m.CompensatedSNR)
	}
}

// TestCompareCompensatedSNRFloor: with a pooled gain of 0 the decode has no
// component along the reference, which is the worst case rather than
// "nothing to measure", so every channel whose reference has energy reports
// -SNRCap; figures below it are clamped there, and a tiny or huge gain keeps
// the scale-invariant figure.
func TestCompareCompensatedSNRFloor(t *testing.T) {
	ref := []float64{0.5, -0.5}
	m := Compare([][]float64{ref}, [][]float64{{0, 0}}, 44100)
	if m.Gain != 0 || m.CompensatedSNR != -SNRCap {
		t.Fatalf("silent decode: gain %g, compensated SNR %g, want 0 and %g", m.Gain, m.CompensatedSNR, -SNRCap)
	}

	// A decode almost orthogonal to the reference: a gain of 1e-7 puts the
	// figure at -140 dB, below the floor.
	m = Compare([][]float64{{1, 0}}, [][]float64{{1e-7, 1}}, 44100)
	if m.CompensatedSNR != -SNRCap {
		t.Fatalf("near-orthogonal decode: compensated SNR %g, want %g", m.CompensatedSNR, -SNRCap)
	}

	// The floor applies only to a reference with energy: with a silent decode
	// on one channel and a silent reference on the other, the pooled gain is
	// 0 and the silent reference channel still makes the mean NaN.
	m = Compare([][]float64{ref, {0, 0}}, [][]float64{{0, 0}, ref}, 44100)
	if m.Gain != 0 || !math.IsNaN(m.CompensatedSNR) {
		t.Fatalf("silent decode beside a silent reference: gain %g, compensated SNR %g, want 0 and NaN",
			m.Gain, m.CompensatedSNR)
	}

	// An exact copy at 1e-170 of the reference: the figure is scale invariant,
	// so it stays at the cap although the scaled reference squares to 0.
	m = Compare([][]float64{{1, -0.5}}, [][]float64{{1e-170, -0.5e-170}}, 44100)
	if m.CompensatedSNR != SNRCap {
		t.Fatalf("exact copy at 1e-170: compensated SNR %g, want %g", m.CompensatedSNR, SNRCap)
	}

	// Levels whose sample products leave float64's range keep their figure:
	// an exact copy at 1e-130 of a 1e-100 reference, an exact copy at 1e-5
	// of a 1e155 reference, and a near-orthogonal decode of a 1e150
	// reference at -100 dB.
	for _, tc := range []struct {
		name     string
		ref, deg []float64
		want     float64
	}{
		{"tiny copy of a tiny reference", []float64{1e-100, -0.5e-100}, []float64{1e-230, -0.5e-230}, SNRCap},
		{"copy of a huge reference", []float64{1e155}, []float64{1e150}, SNRCap},
		{"near-orthogonal decode of a huge reference", []float64{1e150, 0}, []float64{1, 1e5}, -100},
	} {
		m = Compare([][]float64{tc.ref}, [][]float64{tc.deg}, 44100)
		if math.Abs(m.CompensatedSNR-tc.want) > 1e-9 {
			t.Fatalf("%s: compensated SNR %g, want %g", tc.name, m.CompensatedSNR, tc.want)
		}
	}

	// A near-orthogonal decode at a gain of 1e-165 scores -100 dB, above the
	// floor, although the scaled reference squares to 0.
	m = Compare([][]float64{{1, 0}}, [][]float64{{1e-165, 1e-160}}, 44100)
	if math.Abs(m.CompensatedSNR+100) > 1e-9 {
		t.Fatalf("near-orthogonal decode at gain 1e-165: compensated SNR %g, want -100", m.CompensatedSNR)
	}

	// Figures above the floor are kept: a polarity-inverted exact copy
	// (gain -1) is at the cap, and a decode at gain 0.03 with a unit error
	// orthogonal to the reference sits at 10*log10(0.03^2), about -30.46 dB.
	m = Compare([][]float64{ref}, [][]float64{{-0.5, 0.5}}, 44100)
	if m.Gain != -1 || m.CompensatedSNR != SNRCap {
		t.Fatalf("inverted copy: gain %g, compensated SNR %g, want -1 and %g", m.Gain, m.CompensatedSNR, SNRCap)
	}
	m = Compare([][]float64{{1, 0}}, [][]float64{{0.03, 1}}, 44100)
	if want := 10 * math.Log10(0.0009); math.Abs(m.CompensatedSNR-want) > 1e-9 {
		t.Fatalf("decode at gain 0.03: compensated SNR %g, want %g", m.CompensatedSNR, want)
	}

	// A gain that overflows the fit has no measurable figure.
	m = Compare([][]float64{{1e-160}}, [][]float64{{1e150}}, 44100)
	if !math.IsInf(m.Gain, 1) || !math.IsNaN(m.CompensatedSNR) {
		t.Fatalf("overflowing gain: gain %g, compensated SNR %g, want +Inf and NaN", m.Gain, m.CompensatedSNR)
	}
}

// TestSegmentalSNRClampsAndSkipsSilence: segments 0..4 silent (skipped),
// 5, 6, 8 identical (clamped to SegSNRMax), 7 zeroed (error equals signal,
// exactly 0 dB, inside the clamp), 9 destroyed (clamped to SegSNRMin).
func TestSegmentalSNRClampsAndSkipsSilence(t *testing.T) {
	const n = 10 * SegSNRSegment
	ref := make([]float64, n)
	deg := make([]float64, n)
	tone := genTone(n, 44100, 1000, 0.5)
	copy(ref[5*SegSNRSegment:], tone[5*SegSNRSegment:])
	copy(deg[5*SegSNRSegment:], tone[5*SegSNRSegment:])
	for i := 7 * SegSNRSegment; i < 8*SegSNRSegment; i++ {
		deg[i] = 0 // error equals signal: exactly 0 dB
	}
	for i := 9 * SegSNRSegment; i < n; i++ {
		deg[i] = 5 // absurd error
	}
	got := SegmentalSNR(ref, deg, SegSNRSegment)
	want := (3*SegSNRMax + 0 + SegSNRMin) / 5
	if math.Abs(got-want) > 1e-9 {
		t.Fatalf("SegSNR = %v, want %v", got, want)
	}
	if v := SegmentalSNR(make([]float64, n), make([]float64, n), SegSNRSegment); !math.IsNaN(v) {
		t.Fatalf("all-silent SegSNR = %v, want NaN", v)
	}
}

// TestSpectralMetricsGain: a 6.02 dB gain error is exactly a 6.02 dB LSD on
// every active bin, and the band-limited SNR of a signal scaled by 2 is 0 dB
// (the error equals the reference). Identical signals hit the cap and 0.
func TestSpectralMetricsGain(t *testing.T) {
	const n = 1 << 16
	ref := genNoise(n, 0.3, 99)
	deg := make([]float64, n)
	for i := range ref {
		deg[i] = 2 * ref[i]
	}
	bandSNR, lsd := SpectralMetrics(ref, deg, 48000)
	if math.Abs(bandSNR) > 0.05 {
		t.Fatalf("BandSNR = %v, want 0", bandSNR)
	}
	if want := 20 * math.Log10(2); math.Abs(lsd-want) > 0.05 {
		t.Fatalf("LSD = %v, want %v", lsd, want)
	}
	if b, l := SpectralMetrics(ref, ref, 48000); b != SNRCap || l != 0 {
		t.Fatalf("identical: BandSNR=%v LSD=%v, want cap and 0", b, l)
	}
	if _, l := SpectralMetrics(make([]float64, n), make([]float64, n), 48000); !math.IsNaN(l) {
		t.Fatalf("silent LSD = %v, want NaN", l)
	}
}

// TestBandSNRIgnoresHighBand: an error confined above 16 kHz must not lower
// BandSNR while the full-band SNR drops.
func TestBandSNRIgnoresHighBand(t *testing.T) {
	const n = 1 << 16
	ref := genTone(n, 48000, 1000, 0.5)
	hf := genTone(n, 48000, 20000, 0.1)
	deg := addSignals(ref, hf)
	if full := SNR(ref, deg); full > 30 {
		t.Fatalf("full-band SNR = %v, expected the 20 kHz error to register", full)
	}
	bandSNR, _ := SpectralMetrics(ref, deg, 48000)
	if bandSNR < 60 {
		t.Fatalf("BandSNR = %v, want the 20 kHz error excluded (>= 60 dB)", bandSNR)
	}
}

// TestBandwidthTonesTo8k: tones up to 8 kHz only, so the bandwidth must land
// near 8 kHz (plus a few bins of Hann leakage), well below Nyquist.
func TestBandwidthTonesTo8k(t *testing.T) {
	const n = 1 << 16
	var x []float64
	for f := 500.0; f <= 8000; f += 500 {
		tone := genTone(n, 48000, f, 0.05)
		if x == nil {
			x = tone
		} else {
			x = addSignals(x, tone)
		}
	}
	bw := Bandwidth(x, 48000)
	if bw < 7800 || bw > 8300 {
		t.Fatalf("Bandwidth = %v Hz, want about 8000", bw)
	}
	if bw := Bandwidth(make([]float64, n), 48000); bw != 0 {
		t.Fatalf("silent Bandwidth = %v, want 0", bw)
	}
	if bw := Bandwidth(make([]float64, 100), 48000); bw != 0 {
		t.Fatalf("too-short Bandwidth = %v, want 0", bw)
	}
}

// TestPreEchoDetectsAndRanks: silence then a burst is one attack; noise only
// in the 20 ms before the burst raises PreEcho, noise only after it does not.
func TestPreEchoDetectsAndRanks(t *testing.T) {
	const sr = 48000
	const n = sr // 1 s
	ref := make([]float64, n)
	copy(ref[sr/2:], genNoise(2400, 0.8, 3)) // 50 ms burst at 0.5 s

	clean := slices.Clone(ref)
	pre := slices.Clone(ref)
	post := slices.Clone(ref)
	noise := genNoise(960, 0.05, 11) // 20 ms of noise
	copy(pre[sr/2-960:], noise)
	copy(post[sr/2+2400:], noise)

	cleanDB, events := PreEcho(ref, clean, sr)
	if events != 1 {
		t.Fatalf("events = %d, want 1", events)
	}
	if cleanDB > -100 {
		t.Fatalf("clean PreEcho = %v dB, want far below zero", cleanDB)
	}
	preDB, _ := PreEcho(ref, pre, sr)
	postDB, _ := PreEcho(ref, post, sr)
	if preDB <= postDB+20 {
		t.Fatalf("pre-noise %v dB must rank far worse than post-noise %v dB", preDB, postDB)
	}
	// Analytic check of the pre-noise case: error energy 960*0.05^2/3 over
	// attack energy 240*0.8^2/3, about -18 dB, within statistical slack.
	if want := 10 * math.Log10((960*0.05*0.05)/(240*0.8*0.8)); math.Abs(preDB-want) > 1 {
		t.Fatalf("pre-noise PreEcho = %v dB, want about %v", preDB, want)
	}
	if v, ev := PreEcho(make([]float64, n), make([]float64, n), sr); ev != 0 || !math.IsNaN(v) {
		t.Fatalf("silent: events=%d value=%v, want 0 and NaN", ev, v)
	}
}

// TestPreEchoHoldoff: two bursts 30 ms apart count once, two bursts 100 ms
// apart count twice.
func TestPreEchoHoldoff(t *testing.T) {
	const sr = 48000
	mk := func(gapMs int) []float64 {
		x := make([]float64, sr)
		burst := genNoise(240, 0.8, 5) // one 5 ms window
		copy(x[sr/2:], burst)
		copy(x[sr/2+sr*gapMs/1000:], burst)
		return x
	}
	if _, ev := PreEcho(mk(30), mk(30), sr); ev != 1 {
		t.Fatalf("30 ms spacing: events = %d, want 1 (holdoff)", ev)
	}
	if _, ev := PreEcho(mk(100), mk(100), sr); ev != 2 {
		t.Fatalf("100 ms spacing: events = %d, want 2", ev)
	}
}

func TestCompareAveragesChannels(t *testing.T) {
	const n = 1 << 15
	l := genTone(n, 44100, 440, 0.5)
	r := genTone(n, 44100, 660, 0.5)
	degL := addSignals(l, genNoise(n, 0.01, 1))
	m := Compare([][]float64{l, r}, [][]float64{degL, r}, 44100)
	if want := (SNR(l, degL) + SNRCap) / 2; math.Abs(m.SNR-want) > 1e-9 {
		t.Fatalf("Compare SNR = %v, want channel mean %v", m.SNR, want)
	}
	if m.Bandwidth < 600 || m.Bandwidth > 900 {
		t.Fatalf("Bandwidth = %v, want the max over channels near 660 Hz", m.Bandwidth)
	}
	if !math.IsNaN(m.PreEcho) || m.PreEchoN != 0 {
		t.Fatalf("steady tones: PreEcho=%v N=%d, want NaN and 0", m.PreEcho, m.PreEchoN)
	}
}

// TestComparePreEchoMixedChannels: a stereo pair with a transient attack in one
// channel and none in the other must report a finite PreEcho (the attack
// channel's value, not NaN) and a PreEchoN counting exactly that channel's
// attacks. This is issue #65: before the fix Compare averaged the no-attack
// channel's NaN into the mean, yielding PreEcho=NaN while PreEchoN>0.
func TestComparePreEchoMixedChannels(t *testing.T) {
	const sr = 48000
	const n = sr // 1 s
	// Left: silence then a 50 ms burst at 0.5 s (one attack). Right: a steady
	// tone (no attack: constant per-window energy never exceeds preEchoRatio
	// times the previous window). deg is a clean copy of ref, so the left
	// channel's pre-attack error is far below 0 dB and finite while the right
	// channel yields (NaN, 0) from PreEcho.
	left := make([]float64, n)
	copy(left[sr/2:], genNoise(2400, 0.8, 3))
	right := genTone(n, sr, 440, 0.5)
	ref := [][]float64{left, right}
	deg := [][]float64{slices.Clone(left), slices.Clone(right)}

	wantDB, wantN := PreEcho(left, deg[0], sr)
	if wantN == 0 || math.IsNaN(wantDB) {
		t.Fatalf("test setup: left channel produced no attack (%v, %d)", wantDB, wantN)
	}
	if _, ev := PreEcho(right, deg[1], sr); ev != 0 {
		t.Fatalf("test setup: right (steady tone) channel has %d attacks, want 0", ev)
	}

	m := Compare(ref, deg, sr)
	if math.IsNaN(m.PreEcho) {
		t.Fatal("mixed-attack stereo: PreEcho is NaN, want the attack channel's finite value")
	}
	if m.PreEchoN != wantN {
		t.Fatalf("PreEchoN = %d, want %d (only the attack channel's attacks)", m.PreEchoN, wantN)
	}
	// One channel contributed, so the pair mean is that channel's own mean.
	if math.Abs(m.PreEcho-wantDB) > 1e-9 {
		t.Fatalf("PreEcho = %v, want the sole attack channel's mean %v", m.PreEcho, wantDB)
	}
	// The contract Compare documents: PreEchoN > 0 iff PreEcho is finite.
	if (m.PreEchoN > 0) != !math.IsNaN(m.PreEcho) {
		t.Fatalf("invariant broken: PreEchoN=%d PreEcho=%v", m.PreEchoN, m.PreEcho)
	}
}

// sameBits reports whether a and b are the identical float64, treating any two
// NaNs as equal (their payloads are irrelevant here) and requiring bit
// equality otherwise. It is the strict test the fused/reference comparison
// needs: an ordinary tolerance would let a subtly reordered accumulation pass.
func sameBits(a, b float64) bool {
	if math.IsNaN(a) || math.IsNaN(b) {
		return math.IsNaN(a) && math.IsNaN(b)
	}
	return math.Float64bits(a) == math.Float64bits(b)
}

// TestCompareSpectraMatchesReference proves the fused single-pass
// compareSpectra returns bit-for-bit the same band-limited SNR, LSD, and
// bandwidth as SpectralMetrics plus Bandwidth called separately (the shape the
// grid ran before the fusion). That bit-identity is the invariant that keeps
// the reported metric numbers unchanged. The silent-ref case is the decisive
// one: its reference is silent so every frame is LSD-inactive, while its
// degraded signal is a loud high-frequency tone. Accumulating the bandwidth
// PSD past the active-frame gate would then drop every frame and collapse the
// bandwidth to 0 while the reference Bandwidth reports the tone, so that
// mistake fails this test.
func TestCompareSpectraMatchesReference(t *testing.T) {
	const n = 6*stftHop + stftSize // several full STFT frames

	base := genTone(n, 48000, 1000, 0.5)
	mixedRef := slices.Clone(base)
	highTail := make([]float64, n)
	for i := n / 2; i < n; i++ {
		mixedRef[i] = 0 // silent reference tail: LSD-inactive there
		highTail[i] = 0.3 * math.Sin(2*math.Pi*15000*float64(i)/48000)
	}

	// A degraded signal longer than the 4096-sample reference in the unequal
	// case: a 1 kHz tone over the reference's window, then a distinct 15 kHz
	// tone in the trailing samples that the common-length measurement ignores.
	unequalDeg := make([]float64, 8192)
	copy(unequalDeg, genTone(4096, 48000, 1000, 0.5))
	copy(unequalDeg[4096:], genTone(4096, 48000, 15000, 0.5))

	cases := []struct {
		name       string
		ref, deg   []float64
		sampleRate int
	}{
		{"tone+noise/48k", base, addSignals(base, genNoise(n, 0.01, 1)), 48000},
		{"noise/44.1k", genNoise(n, 0.3, 2), addSignals(genNoise(n, 0.3, 2), genNoise(n, 0.02, 3)), 44100},
		{"multitone/32k",
			addSignals(genTone(n, 32000, 500, 0.3), genTone(n, 32000, 4000, 0.2)),
			addSignals(genTone(n, 32000, 500, 0.3), genNoise(n, 0.05, 4)), 32000},
		{"identical/48k", base, slices.Clone(base), 48000},
		{"silence/48k", make([]float64, n), make([]float64, n), 48000},
		{"mixed-active/48k", mixedRef, addSignals(mixedRef, highTail), 48000},
		// Silent reference, loud high-frequency degraded signal: every frame is
		// LSD-inactive, so bandwidth must still pool them all. This is the case
		// that catches a bandwidth accumulation gated on frame activity.
		{"silent-ref/48k", make([]float64, n), genTone(n, 48000, 15000, 0.4), 48000},
		// Degraded longer than reference, with a high-frequency tail beyond the
		// reference length: compareSpectra measures the common window, so its
		// bandwidth is the low tone's, not the tail's. This pins that
		// common-length behavior and catches a regression to full-deg bandwidth.
		{"unequal/48k", genTone(4096, 48000, 1000, 0.5), unequalDeg, 48000},
		{"short/48k", genTone(100, 48000, 1000, 0.5), genTone(100, 48000, 1000, 0.4), 48000},
	}

	for _, c := range cases {
		wantBand, wantLSD := SpectralMetrics(c.ref, c.deg, c.sampleRate)
		// compareSpectra measures the common leading window, so its bandwidth
		// oracle is Bandwidth over the same truncated deg, not the full slice.
		n := min(len(c.ref), len(c.deg))
		wantBW := Bandwidth(c.deg[:n], c.sampleRate)
		gotBand, gotLSD, gotBW := compareSpectra(c.ref, c.deg, c.sampleRate)
		if !sameBits(gotBand, wantBand) {
			t.Errorf("%s: bandSNR = %v, want %v (SpectralMetrics)", c.name, gotBand, wantBand)
		}
		if !sameBits(gotLSD, wantLSD) {
			t.Errorf("%s: LSD = %v, want %v (SpectralMetrics)", c.name, gotLSD, wantLSD)
		}
		if !sameBits(gotBW, wantBW) {
			t.Errorf("%s: bandwidth = %v, want %v (Bandwidth)", c.name, gotBW, wantBW)
		}
	}
}
