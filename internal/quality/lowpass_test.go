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
		if !(worst <= limit) { // a NaN fails too
			t.Errorf("%g Hz at %d Hz (kept %v): off by %g of the amplitude, want at most %g", c.freq, c.rate, c.kept, worst, limit)
		}
	}
}

// TestLowPassImpulse: the response is symmetric about the impulse, also across
// a transform block's border, and complete in a short last block. A silent
// channel after it stays silent, and the input is left alone.
func TestLowPassImpulse(t *testing.T) {
	for _, c := range []struct{ n, at int }{
		{5000, lowPassStep - 1},
		{lowPassStep + 200, lowPassStep + 100},
	} {
		ch := [][]float64{make([]float64, c.n), make([]float64, c.n)}
		ch[0][c.at] = 1
		got := LowPass(ch, 48000, 12000)
		if len(got) != 2 || len(got[0]) != c.n || len(got[1]) != c.n {
			t.Fatalf("%d channels, want 2 of %d samples", len(got), c.n)
		}
		if ch[0][c.at] != 1 || ch[0][c.at+1] != 0 {
			t.Error("the input was changed")
		}
		// A quarter of the sample rate passes half of the band.
		if v := got[0][c.at]; !(math.Abs(v-0.5) <= 1e-4) {
			t.Errorf("impulse at %d of %d: centre %g, want 0.5", c.at, c.n, v)
		}
		for i, v := range got[0] {
			if mirror := 2*c.at - i; mirror >= 0 && mirror < c.n && !(math.Abs(v-got[0][mirror]) <= 1e-12) {
				t.Fatalf("impulse at %d of %d: sample %d is %g and its mirror %g", c.at, c.n, i, v, got[0][mirror])
			}
			if got[1][i] != 0 {
				t.Fatalf("impulse at %d of %d: silent channel holds %g at %d", c.at, c.n, got[1][i], i)
			}
		}
	}
}

// TestLowPassEnd: a signal that stops in a short last block comes back as it
// does with silence after it, so nothing of the block before is left in it.
func TestLowPassEnd(t *testing.T) {
	const n = lowPassStep + 200
	x := genTone(n, 48000, 1000, 0.5)
	got := LowPass([][]float64{x}, 48000, 20000)[0]
	want := LowPass([][]float64{append(slices.Clone(x), make([]float64, stftSize)...)}, 48000, 20000)[0]
	for i, v := range got {
		if !(math.Abs(v-want[i]) <= 1e-12) {
			t.Fatalf("sample %d is %g, want %g", i, v, want[i])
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

// TestLowPassShort: an input shorter than the filter, or empty, keeps its shape
// and is filtered as any other.
func TestLowPassShort(t *testing.T) {
	for _, n := range []int{0, 1, 100} {
		x := make([]float64, n)
		if n > 0 {
			x[0] = 1
		}
		got := LowPass([][]float64{x}, 48000, 12000)
		if len(got) != 1 || len(got[0]) != n {
			t.Fatalf("%d samples: got %d channels", n, len(got))
		}
		if n > 0 && !(math.Abs(got[0][0]-0.5) <= 1e-4) {
			t.Errorf("%d samples: impulse came back as %g, want 0.5", n, got[0][0])
		}
	}
	if got := LowPass(nil, 48000, 20000); len(got) != 0 {
		t.Errorf("no channels gave %d", len(got))
	}
}
