package enc

// mdctScale is the output scale of the 36-point MDCT, so that the full
// encode/decode chain (MDCTGranule, then dec's l3Antialias -> l3Imdct36 ->
// l3ChangeSign) has unity gain: 1/9 = 2/N with N = 18 spectral lines per
// subband. A textbook forward-MDCT / IMDCT pair carries the customary 2/N
// normalization, but the decoder's l3Imdct36 (internal/dec/imdct.go) omits it.
// internal/dec's TestEncMdctTDACRoundTrip pins the resulting gain.
const mdctScale = 1.0 / 9.0

// mdctScaleShort is mdctScale for the 12-point MDCTs of a short block, 2/N with
// N = 6 lines per window; TestEncMdctShortTDACRoundTrip pins it.
const mdctScaleShort = 1.0 / 3.0

// mdctWindows holds, by block type, the windows in the form mdctLong and
// mdctShort read them: 36 entries (three times 12 for the short windows), each
// for four neighboring subbands. The factors every windowed sample needs anyway
// are part of them: the output scale, the sign of the second half that the
// kernels' folding relies on, and the frequency inversion of the filterbank's
// odd subbands, whose odd time samples change sign (the decoder undoes it in
// l3ChangeSign, internal/dec/decode.go).
var mdctWindows = func() (t [4][36 * 4]float32) {
	// set stores the window value v, for sample row of prev and cur, at entry.
	set := func(blockType, entry, row int, v float64) {
		for b := range 4 {
			s := v
			if row%2 == 1 && b%2 == 1 {
				s = -v
			}
			t[blockType][entry*4+b] = float32(s)
		}
	}
	for blockType, w := range map[int]*[36]float64{blockLong: &MDCTWindow, blockStart: &MDCTWindowStart, blockStop: &MDCTWindowStop} {
		for n := range 18 {
			set(blockType, n, n, w[n]*mdctScale)
			set(blockType, 18+n, 18+n, -w[18+n]*mdctScale)
		}
	}
	for w := range 3 {
		for n := range 6 {
			set(blockShort, 12*w+n, 6+6*w+n, MDCTWindowShort[n]*mdctScaleShort)
			set(blockShort, 12*w+6+n, 12+6*w+n, -MDCTWindowShort[6+n]*mdctScaleShort)
		}
	}
	return t
}()

// MDCTGranule turns the subband samples of one granule-channel into its 576
// spectral lines under blockType's window (ISO/IEC 11172-3, Annex C, section
// C.1.5.1). blockType is one of the four block types in blocktypes.go; any
// other value panics. prev and cur are the preceding and the current granule as
// AnalyzeSubbands returns them; prev is zero for the first granule of a stream.
//
// For a long, start or stop block xr[b*18+k] is line k of subband b, after the
// alias reduction between neighboring subbands. For a short block, which has no
// alias reduction, xr[b*18+w*6+k] is line k of window w of subband b;
// reorderShort brings that into coding order.
func MDCTGranule(prev, cur *[576]float32, blockType int, xr *[576]float64) {
	const row = 40 // x[k*row+b] is line k of subband b
	var x [18 * row]float32
	if blockType == blockShort {
		mdctShort(prev, cur, &mdctWindows[blockShort], &x)
		for b := range 32 {
			for k := range 18 {
				xr[b*18+k] = float64(x[k*row+b])
			}
		}
		return
	}
	mdctLong(prev, cur, &mdctWindows[blockType], &x)
	var lines [576]float32
	aliasOut(&x, &lines)
	// The outer edges of the spectrum have no neighbor to alias with.
	for k := range 8 {
		lines[k] = x[k*row]
	}
	for k := 8; k < 18; k++ {
		lines[31*18+k] = x[k*row+31]
	}
	for i := range lines {
		xr[i] = float64(lines[i])
	}
}
