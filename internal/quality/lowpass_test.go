package quality

import (
	"math"
	"slices"
	"testing"
)

// TestLowPassTones: a tone below the transition band comes back as it was, so
// its level and phase hold and the filter adds no delay; one above it is gone.
// The tones run over several transform blocks, and the filter's reach is left
// out at both ends, where the tone starts and stops.
func TestLowPassTones(t *testing.T) {
	const (
		cutoff = 20000
		amp    = 0.5
	)
	for _, c := range []struct {
		rate int
		freq float64
		kept bool
	}{
		{48000, 1000, true},
		{48000, 19750, true},
		{48000, 20250, false},
		{48000, 23000, false},
		{44100, 19750, true},
		{44100, 20250, false},
	} {
		x := genTone(3*stftSize, c.rate, c.freq, amp)
		want, limit := x, math.Pow(10, 0.01/20)-1 // 0.01 dB
		if !c.kept {
			want, limit = make([]float64, len(x)), math.Pow(10, -90.0/20)
		}
		got := LowPass([][]float64{x}, c.rate, cutoff)[0]
		var worst float64
		for i := lowPassHalf; i < len(x)-lowPassHalf; i++ {
			worst = max(worst, math.Abs(got[i]-want[i])/amp)
		}
		if worst > limit {
			t.Errorf("%g Hz at %d Hz (kept %v): off by %g of the amplitude, want at most %g", c.freq, c.rate, c.kept, worst, limit)
		}
	}
}

// TestLowPassImpulse: the response is symmetric about the impulse, also across
// a transform block's border, the other channel stays silent, and the input is
// left alone.
func TestLowPassImpulse(t *testing.T) {
	const n, at = 5000, lowPassStep - 1
	ch := [][]float64{make([]float64, n), make([]float64, n)}
	ch[1][at] = 1
	got := LowPass(ch, 48000, 12000)
	if len(got) != 2 || len(got[0]) != n || len(got[1]) != n {
		t.Fatalf("%d channels, want 2 of %d samples", len(got), n)
	}
	if ch[1][at] != 1 || ch[1][at+1] != 0 {
		t.Error("the input was changed")
	}
	for i, v := range got[1] {
		// A quarter of the sample rate passes half of the band.
		if i == at && math.Abs(v-0.5) > 1e-4 {
			t.Errorf("impulse centre %g, want 0.5", v)
		}
		if mirror := 2*at - i; mirror >= 0 && math.Abs(v-got[1][mirror]) > 1e-12 {
			t.Fatalf("sample %d is %g and its mirror %g", i, v, got[1][mirror])
		}
		if got[0][i] != 0 {
			t.Fatalf("silent channel holds %g at %d", got[0][i], i)
		}
	}
}

func TestLowPassUnchanged(t *testing.T) {
	x := genNoise(4096, 0.5, 3)
	for _, c := range []struct {
		rate   int
		cutoff float64
	}{{48000, 0}, {48000, math.NaN()}, {32000, 16000}, {32000, 20000}} {
		if got := LowPass([][]float64{x}, c.rate, c.cutoff); !slices.Equal(got[0], x) {
			t.Errorf("cutoff %g at %d Hz changed the samples", c.cutoff, c.rate)
		}
	}
}

// TestLowPassShort: an input shorter than the filter, or empty, keeps its shape.
func TestLowPassShort(t *testing.T) {
	for _, n := range []int{0, 1, 100} {
		x := genTone(n, 48000, 23000, 0.5)
		got := LowPass([][]float64{x}, 48000, 20000)
		if len(got) != 1 || len(got[0]) != n {
			t.Fatalf("%d samples: got %d channels", n, len(got))
		}
		if n > 1 && slices.Equal(got[0], x) { // sample 0 of the tone is 0
			t.Errorf("%d samples: not filtered", n)
		}
	}
	if got := LowPass(nil, 48000, 20000); len(got) != 0 {
		t.Errorf("no channels gave %d", len(got))
	}
}
