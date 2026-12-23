package enc

import (
	"math"
	"testing"
)

// alignFrame is the frame TestAnalysisAligned looks at: two frames of silence
// before it, so that every impulse it tries lies inside the stream.
const alignFrame = 2

// encodeImpulse encodes silence with one impulse of the given amplitude at
// sample pos of the stream, up to and including frame alignFrame, and returns
// the encoder, which then holds that frame's block types, spectra and model
// outputs.
func encodeImpulse(t *testing.T, pos int, amp float32) *Encoder {
	t.Helper()
	e := mustEncoder(t, Config{SampleRate: 44100, Channels: 1, BitrateKbps: 128})
	in := make([]float32, (alignFrame+2)*1152) // a frame is coded when the next one arrives
	in[pos] = amp
	for f := range alignFrame + 2 {
		if _, err := e.EncodeFrame(nil, [][]float32{in[f*1152:][:1152]}); err != nil {
			t.Fatal(err)
		}
	}
	return e
}

// shortWindowEnergies returns the energy of each short window of granule g's
// spectrum and of its model analysis.
func shortWindowEnergies(e *Encoder, g int) (coded, model [3]float64) {
	lay := layoutFor(blockShort, e.srIndex)
	i := 0
	for b, width := range lay.width[:lay.nBands] {
		w := lay.win[b]
		model[w] += e.psyOuts[repL][g].EnS[b]
		for range width {
			coded[w] += e.xr[g][0][i] * e.xr[g][0][i]
			i++
		}
	}
	return coded, model
}

// TestAnalysisAligned requires the psychoacoustic model and the attack detector
// to look at the samples a granule's MDCT codes. It moves one impulse through
// the input and takes the center of the positions a granule's spectrum answers
// to as the reference, so it knows nothing of mdctCenter. The model has to have
// the same center, the granule has to be short for the 576 positions around it
// that its three short windows stand for, and the model's short windows have to
// follow the MDCT's.
func TestAnalysisAligned(t *testing.T) {
	const (
		step  = 16
		reach = 1280 // beyond the MDCT's and the model's windows on either side
		quiet = 0.03 // its energy is below attackFloorE, so all blocks stay long
		loud  = 0.5
		slack = 48 // tolerance at both ends of the short positions
	)
	first := func(g int) int { return alignFrame*1152 + g*576 }

	var sumXr, posXr, sumEn, posEn [2]float64
	for pos := first(0) - reach; pos < first(1)+reach; pos += step {
		e := encodeImpulse(t, pos, quiet)
		for g := range 2 {
			if e.bt[g][0] != blockLong {
				t.Fatalf("impulse at %d: granule %d has block type %d, want long", pos, g, e.bt[g][0])
			}
			at := float64(pos - first(g))
			for _, v := range e.xr[g][0] {
				sumXr[g] += v * v
				posXr[g] += at * v * v
			}
			for _, v := range e.psyOuts[repL][g].En {
				sumEn[g] += v
				posEn[g] += at * v
			}
		}
	}

	for g := range 2 {
		center, model := posXr[g]/sumXr[g], posEn[g]/sumEn[g]
		t.Logf("granule %d: MDCT center %.1f, model center %.1f", g, center, model)
		if !(math.Abs(model-center) <= 8) {
			t.Errorf("granule %d: the model is centered on sample %.1f, the MDCT on %.1f", g, model, center)
		}

		for at := -reach; at < reach; at += step {
			fromEdge := 288 - math.Abs(float64(at)-center) // positive inside the short windows' samples
			if math.Abs(fromEdge) <= slack {
				continue
			}
			e := encodeImpulse(t, first(g)+at, loud)
			if short := e.bt[g][0] == blockShort; short != (fromEdge > 0) {
				t.Errorf("granule %d: impulse at %d, %.0f samples from the MDCT's center: short = %t", g, at, float64(at)-center, short)
				break // the neighboring positions fail with it
			}
		}

		// An impulse in the middle of a third belongs to one short window. Halfway
		// between two of them, both have the same energy, and in the model the
		// ratio is about 7 when its windows are 8 samples off.
		for i := range 5 {
			at := int(math.Round(center)) + 96*(i-2)
			e := encodeImpulse(t, first(g)+at, loud)
			if e.bt[g][0] != blockShort {
				continue // reported above
			}
			coded, model := shortWindowEnergies(e, g)
			for _, en := range [][3]float64{coded, model} {
				w, next := i/2, (i+1)/2
				ok := en[w] <= 4*en[next] && en[next] <= 4*en[w]
				for other := range 3 {
					ok = ok && (other == w || other == next || en[other] < min(en[w], en[next]))
				}
				if !ok {
					t.Errorf("granule %d: impulse at %d, short windows %d and %d: MDCT windows %.3g, model windows %.3g", g, at, w, next, coded, model)
				}
			}
		}
	}
}
