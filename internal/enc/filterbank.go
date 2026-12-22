package enc

// PCMScale scales [-1,1] PCM so that the analysis filterbank followed by the
// decoder's synthesis filterbank (mp3dSynthGranule and its final scaling by
// 1/32768) has unity gain: the pair has a gain of 2 of its own.
// TestReconstructionGate in internal/dec pins it.
const PCMScale = 0.5

// HistoryLen is the number of samples AnalyzeSubbands takes in front of a
// granule.
const HistoryLen = 481

// AnalyzeSubbands runs the 32-band polyphase analysis filterbank (ISO/IEC
// 11172-3, Annex C, section 3-C.1.3 "Analysis Subband Filter") over one granule
// of one channel: sub[t*32+b] is subband b at subband-sample time t.
//
// hist holds the samples, oldest first: hist[HistoryLen:] is the granule, the
// 480 samples before it are the ones its first windows reach back to (zeros at
// the start of a stream), and hist[0] is unused but must be finite, because the
// kernel multiplies it by 0. The filterbank keeps no state of its own. The
// samples are in [-1, 1]; the coefficients carry PCMScale.
//
// Exported, like MDCTGranule, for the tests in internal/dec that
// check the forward transforms against the decoder's inverses.
func AnalyzeSubbands(hist *[HistoryLen + 576]float32, sub *[576]float32) {
	var folded [576]float32
	for t := range 18 {
		fbFold((*[513]float32)(hist[t*32:]), &fbDown, &fbUp, (*[32]float32)(folded[t*32:]))
	}
	fbDCT(&folded, sub)
}

// fbDown and fbUp are the analysis window, scaled by PCMScale, in the order
// fbFold reads it. The matrixing step's cos((2i+1)(j-16)pi/64) takes the partial
// sums j = 16+k and j = 16-k (mod 64) with the same cosine, up to a sign, so
// fbFold adds the two into input k of a DCT-III. fbDown holds the window for
// j = 16+k, whose samples run down in x as k grows, and fbUp the one for the
// mirror image, whose samples run up: row r of input k meets x[p] with
// p = (48+k)%64 + 64r, which is window coefficient 512-p. The cosine changes
// sign where j wraps, at k > 16. Input 0 has no mirror image, and the one
// coefficient that would lie outside the window stands at x[0] and is 0.
var fbDown, fbUp = func() (down [512]float32, up [8 * 32]float32) {
	for p := range down {
		down[p] = float32(fbWindow[511-p] * PCMScale)
	}
	for r := range 8 {
		for k := 1; k < 32; k++ {
			p := (48+k)%64 + 64*r
			if p == 0 {
				continue
			}
			c := fbWindow[512-p] * PCMScale
			if k > 16 {
				c = -c
			}
			up[r*32+k] = float32(c)
		}
	}
	return down, up
}()
