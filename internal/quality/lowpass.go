package quality

import "math"

// The low-pass is a sinc of 2*lowPassHalf+1 taps under a 4-term Blackman-Harris
// window, whose main lobe, and so the transition band, is 8 bins of the window's
// length wide. The stopband is more than 90 dB down.
const (
	lowPassHalf = 384
	// lowPassStep is how many samples of one stftSize transform are free of the
	// circular convolution's wrap-around.
	lowPassStep = stftSize - 2*lowPassHalf
)

// LowPass returns ch without the content above cutoffHz, aligned with the input
// and as long: the filter has zero phase. Samples before and after the input
// count as silence. The transition band is centred on cutoffHz and at most
// 500 Hz wide at sample rates up to 48 kHz, so a cutoff below 250 Hz also
// attenuates the content under it. A cutoff that is not above 0 (NaN included),
// or is at or above the Nyquist frequency, returns ch itself.
func LowPass(ch [][]float64, sampleRate int, cutoffHz float64) [][]float64 {
	if !(cutoffHz > 0) || cutoffHz >= float64(sampleRate)/2 {
		return ch
	}
	gain := lowPassGain(cutoffHz / float64(sampleRate))
	re, im := make([]float64, stftSize), make([]float64, stftSize)
	out := make([][]float64, len(ch))
	for c, x := range ch {
		out[c] = make([]float64, len(x))
		// Overlap-save: each transform starts lowPassHalf samples before the
		// ones it yields.
		for pos := 0; pos < len(x); pos += lowPassStep {
			clear(re)
			clear(im)
			copy(re[max(0, lowPassHalf-pos):], x[max(0, pos-lowPassHalf):])
			fft(re, im)
			for k, g := range gain {
				re[k] *= g
				im[k] *= g
			}
			fft(im, re) // swapped parts make it the inverse, unscaled
			copy(out[c][pos:], re[lowPassHalf:lowPassHalf+lowPassStep])
		}
	}
	return out
}

// lowPassGain returns the filter's response at the stftSize bins for a cutoff
// in cycles per sample. The impulse response is centred on sample 0, which
// makes the response real, and is scaled by 1/stftSize for the inverse
// transform.
func lowPassGain(cutoff float64) []float64 {
	re, im := make([]float64, stftSize), make([]float64, stftSize)
	re[0] = 2 * cutoff / stftSize
	for i := 1; i <= lowPassHalf; i++ {
		t := math.Pi * float64(i)
		w := t / lowPassHalf
		window := 0.35875 + float64(0.48829*math.Cos(w)) + float64(0.14128*math.Cos(2*w)) + float64(0.01168*math.Cos(3*w))
		h := math.Sin(2*cutoff*t) / t * window / stftSize
		re[i], re[stftSize-i] = h, h
	}
	fft(re, im)
	return re
}
