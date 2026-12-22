package enc

import "math"

// maxQuant is the largest magnitude any Huffman table encodes: 15 + 2^13 - 1
// (linbits 13 escape).
const maxQuant = 8206

// quantRounding is the nint offset of the power-law quantizer, 0.5 - 0.0946:
// m = trunc((|xr|*is)^0.75 + quantRounding). quantHi and quantLo
// (quantlines.go) and fitMax (loopspectrum.go) are constants worked out from it
// and maxQuant; TestQuantLinesExact and TestMaxExponent fail when they disagree.
const quantRounding = 0.4054

// pow2Quarter holds 2^0, 2^(1/4), 2^(1/2) and 2^(3/4) as exact hex float
// literals, the four quarter-integer steps stepQ interpolates between
// powers of two. Hard-coded rather than computed with math.Pow at init, per
// the package's determinism rule (no math.Pow/Sin/Cos/Exp/Log in the runtime
// encode path).
var pow2Quarter = [4]float64{
	0x1p+0,
	0x1.306fe0a31b715p+0,
	0x1.6a09e667f3bcdp+0,
	0x1.ae89f995ad3adp+0,
}

// stepQOffset is the index of q = 0 in stepQTable, which covers q in
// [-512, 512).
const stepQOffset = 512

// stepQTable holds stepQ(q) for q in [-stepQOffset, stepQOffset): the product
// of pow2Quarter[q&3] and 2^(q>>2), formed with math.Ldexp once at init.
// Ldexp is exact here: every result is a normal float64 (smallest 2^-128).
//
// Every exponent the encoder forms lies inside the table. gg is 0..255 and
// the amplification extra is at most 116 quarter-steps (short granules:
// 2*(1+1)*15 for the 4-bit scalefactors in the low bands plus 8*7 for
// subblock_gain 7; at most 72 for long granules). So the forward exponent
// (quantGainBase-gg)+extra lies in [-41, 330] and noiseGranule's negation of
// it in [-330, 41]. An index outside [-512, 512) panics instead of returning a
// wrong step; TestStepQTable pins the bounds.
var stepQTable = func() (t [2 * stepQOffset]float64) {
	for i := range t {
		q := i - stepQOffset
		t[i] = math.Ldexp(pow2Quarter[q&3], q>>2)
	}
	return t
}()

// stepQ returns 2^(q/4) exactly, q may be negative: q splits into an integer
// part q>>2 (arithmetic shift right, which floors for negative q too) and a
// remainder q&3 in [0,3] (Go's bitwise AND on the low two bits of a two's
// complement value is already the non-negative floor-mod, for negative q as
// well as positive), so pow2Quarter[q&3] scaled by 2^(q>>2) reproduces
// 2^(q/4) exactly, with no math.Pow call. It reads stepQTable, which holds
// that product precomputed.
//
// invStep(gg) is the gg-only special case stepQ(quantGainBase - gg). The
// per-band users (quantizeBandGo's callers in loopspectrum.go, maxExponent and
// noiseGranule) need a per-band exponent, gg plus that band's
// bandExtraQuarters amplification, not just gg alone.
func stepQ(q int) float64 {
	return stepQTable[q+stepQOffset]
}

// quantGainBase is 214, not the textbook ISO constant 210: the Task 7
// full-chain round-trip gate (internal/dec/encx_roundtrip_test.go,
// TestEncoderRoundTripSNR) discovered that this project's decoder (a
// faithful port of minimp3, not an abstract ISO reference decoder)
// dequantizes with gainExp = globalGain - 4 - 210 (internal/dec/
// scalefactors.go's l3ReadScalefactors: gainExp := int(gr.globalGain) +
// bitsDequantizerOut*4 - 210 - msAdj, with bitsDequantizerOut = -1), an
// extra -4 baked into minimp3's own fixed-point convention that the pure
// textbook formula does not carry. Left uncorrected, the encoder and
// decoder's exponents diverge by a constant 4 (in quarter-steps), i.e. a
// factor of 2^(-4/4) = 0.5, on every reconstructed line, independent of
// gg: TestEncoderRoundTripSNR measured a flat ~6dB SNR ceiling across
// every bitrate and sample rate before this fix (exactly what a systematic
// half-amplitude reconstruction predicts: 20*log10(2) = 6.02dB), jumping to
// 30-78dB after it (see TestEncoderRoundTripSNR's doc comment,
// internal/dec/encx_roundtrip_test.go, for the full measured ranges). This
// mirrors PCMScale and mdctScale (filterbank.go, mdct.go): a value the ISO
// formula alone predicts incorrectly, because
// minimp3's internal fixed-point conventions don't match the textbook
// convention exponent-for-exponent, and only an end-to-end round trip
// against the real decoder can catch it. See PCMScale's doc comment for
// the same pattern in the filterbank stage.
const quantGainBase = 214

// invStep returns 2^((quantGainBase-gg)/4), the per-line multiplier ISO
// annex C.1.5.4 applies before raising the magnitude to the 3/4 power, with
// every band's scalefactor amplification at 0 (bandExtraQuarters' zero
// case). gg is the global gain (0..255). The quantizer and noiseGranule do not
// call this (they need the per-band exponent stepQ exposes); it stays as the
// documented gg-only special case.
func invStep(gg int) float64 {
	return stepQ(quantGainBase - gg)
}

// scfState is one granule-channel's scalefactor state. The zero value is
// exactly Phase 3 behavior (no amplification, no preemphasis, half-step
// scale), which is what keeps PR A behavior-preserving.
type scfState struct {
	scf           [36]int // integer scalefactors: 21 long sfbs, or 36 short coding-order bands
	subblockGain  [3]int  // short granules only: per-window subblock_gain, 0..7
	scalefacScale int     // 0 or 1
	preflag       int     // 0 or 1; always 0 for short granules
}

// bandExtraQuarters returns the amplification exponent for coding band b
// under layout lay, in quarter-power-of-two steps. Long bands b < lay.nScf:
// 2*(scalefacScale+1)*(scf[b]+preflag*pretab[b]); the highest long band (b
// == lay.nScf) carries no scalefactor and returns 0. Short bands b <
// lay.nScf: 2*(scalefacScale+1)*scf[b] plus the window's subblock_gain
// contribution (8 quarter-steps per unit, ISO's dequant formula); the
// scalefactor-less highest short triple (b >= lay.nScf) gets only the
// subblock_gain term, no scf.
func (sf *scfState) bandExtraQuarters(b int, lay *bandLayout) int {
	if lay.short {
		if b < lay.nScf {
			return 2*(sf.scalefacScale+1)*sf.scf[b] + 8*sf.subblockGain[lay.win[b]]
		}
		return 8 * sf.subblockGain[lay.win[b]]
	}
	if b >= lay.nScf {
		return 0
	}
	pretab := 0
	if sf.preflag != 0 {
		pretab = pretabLong[b]
	}
	return 2 * (sf.scalefacScale + 1) * (sf.scf[b] + pretab)
}

// quantizeBandGo quantizes one band of lines src at the band's step is into
// dst: dst[i] = sign(src[i]) * min(trunc((|src[i]|*is)^0.75 + quantRounding),
// maxQuant), with the operations in that exact order. With is =
// stepQ((quantGainBase-gg)+sf.bandExtraQuarters(sfb, lay)) for band sfb, as
// the rate loop passes it, that is ix[i] = sign(xr[i]) * nint((|xr[i]| *
// is)^0.75 - 0.0946), the ISO annex C.1.5.4 power-law quantizer generalized
// with per-band scalefactor amplification (2.4.3.4.5): scalefac_scale doubles
// the scalefactor's quarter-step weight, preflag adds a fixed per-band boost
// from pretabLong, and bandExtraQuarters folds both into the single
// quarter-power-of-two exponent stepQ consumes. sf's zero value makes
// bandExtraQuarters 0 for every band, so this reduces exactly to Phase 3's
// invStep(gg) formula (TestQuantizeScaledKnownAnswers' zero-state case
// checks this holds bit-for-bit against a frozen copy of the Phase 3 body).
//
// x^0.75 is computed as sqrt(x*sqrt(x)) rather than math.Pow, per the
// package's determinism rule; TestQuantizePowRef documents the substitution
// agrees with math.Pow closely enough that the two never disagree once
// truncated to the nint step below, sampled over 1e-3..1e6. nint is v +
// 0.4054 truncated: that
// equals (v - 0.0946) + 0.5, and since v >= 0 the sum is always >= 0, so
// Go's truncating float64-to-int conversion implements floor(v - 0.0946 +
// 0.5), i.e. round-half-up on v - 0.0946.
//
// maxQuant is a hard clamp applied to every line: a safety net independent
// of how gg was chosen, so no line is ever uncodeable by any Huffman table
// regardless of the caller. The clamp is applied as a float64 comparison
// BEFORE the int32 conversion, not as an int32 range check after it: for a
// low gg (invStep(0) is about 2^53.5) even a modest |xr[i]| makes v land far
// outside int32's range, and converting an out-of-range float64 to int32 is
// implementation-defined per the Go spec, not merely a theoretical risk
// here: Task 4's review traced the divergence to the instruction each
// arch's compiler emits for the conversion (amd64's CVTTSD2SI returns an
// INT_MIN sentinel on overflow; arm64's FCVTZS saturates to INT_MAX
// instead), which the project's cross-arch determinism rule forbids.
// Comparing in float64 first, and only converting to int32
// once the value is known to be within [0, maxQuant], sidesteps that
// entirely; the two forms agree on every line that would not have overflowed
// anyway.
//
// This is the exact rule. The rate loop computes the same lines in float32
// (quantlines.go) and calls this only for a band that holds a line float32
// cannot decide; TestQuantLinesExact and TestReportedLinesAreRedone gate the two
// against each other.
func quantizeBandGo(dst []int32, src []float64, is float64) {
	for i, x := range src {
		t := math.Abs(x) * is
		v := math.Sqrt(t * math.Sqrt(t))

		var m int32
		if nint := v + quantRounding; nint <= float64(maxQuant) {
			m = int32(nint)
		} else {
			m = maxQuant
		}

		if x < 0 {
			m = -m
		}
		dst[i] = m
	}
}

// noiseGranule measures quantization noise energy per band: for each band
// sfb, the sum over the band's lines of (|xr[i]| - pow43[|ix[i]|] *
// stepQ((gg-quantGainBase)-sf.bandExtraQuarters(sfb)))^2. The stepQ argument
// is the exact negation of the quantizer's per-band exponent, so
// stepQ((gg-quantGainBase)-extra) is the exact inverse of the step that
// produced ix: pow43[|ix[i]|]*that inverse is the dequantized magnitude the
// decoder would reconstruct at this gg and sf, not an approximation. Each
// band's sum is bandNoise, which loopSpectrum.noiseOf also uses.
//
// The dequant-error arithmetic (pow43 lookup, difference, square, running
// sum) is FMA-blocked: float64(diff*diff) forces the squared difference to
// round to float64 before the running sum's addition, so the result is
// bit-identical on amd64 and arm64 regardless of whether the compiler would
// otherwise fuse the multiply-add (see quantGainBase's doc comment, and the
// package's determinism rule, for why this matters).
func noiseGranule(xr *[576]float64, ix *[576]int32, gg int, sf *scfState, lay *bandLayout, noise *[39]float64) {
	i := 0
	for sfb := range lay.nBands {
		inv := stepQ((gg - quantGainBase) - sf.bandExtraQuarters(sfb, lay))
		end := i + lay.width[sfb]
		noise[sfb] = bandNoise(xr[i:end], ix[i:end], inv)
		i = end
	}
}

// bandNoiseGo is one band's term of noiseGranule: the summed squared difference
// between |xr| and the dequantized magnitude pow43[|ix|]*inv. No magnitude may
// exceed maxQuant: the kernels, whose reference this is, look pow43 up without a
// bounds check. Line i goes into partial sum i%4 and the four are added as
// (0+2)+(1+3), the order the kernels' lanes produce. The two float64 conversions
// are the FMA blocks described above.
//
// This order rounds differently from a sum in line order, which the encoder used
// before, by about 1e-16 of the noise. The noise only steers comparisons in the
// rate loop, so the output could change where one is that close. That it does not
// is measured, not proven: the goldens, the hash list of tools/speed and 852
// streams (712 on arm64) came out byte-identical in both orders.
func bandNoiseGo(xr []float64, ix []int32, inv float64) float64 {
	term := func(x float64, q int32) float64 {
		diff := math.Abs(x) - float64(pow43[abs32(q)]*inv)
		return float64(diff * diff)
	}
	ix = ix[:len(xr)]
	var s0, s1, s2, s3 float64
	i := 0
	for ; i+4 <= len(xr); i += 4 {
		x, q := (*[4]float64)(xr[i:]), (*[4]int32)(ix[i:])
		s0 += term(x[0], q[0])
		s1 += term(x[1], q[1])
		s2 += term(x[2], q[2])
		s3 += term(x[3], q[3])
	}
	if i < len(xr) {
		s0 += term(xr[i], ix[i])
	}
	if i+1 < len(xr) {
		s1 += term(xr[i+1], ix[i+1])
	}
	if i+2 < len(xr) {
		s2 += term(xr[i+2], ix[i+2])
	}
	return (s0 + s2) + (s1 + s3)
}

// spectrumPartition is the rzero/count1/big-values split of a quantized
// granule, scanned per ISO 2.4.2.7 semantics.
type spectrumPartition struct {
	bigValues int // pairs in the big-values region (region boundaries within it chosen later)
	count1    int // quads (all |v| <= 1) following the big-values region
	// the rest of the 576 lines is the implicit zero region
}

// partitionSpectrum scans ix from line 576 downward: first in pairs while
// both lines are exactly zero (the rzero region, which spectrumPartition
// leaves implicit), then in quads while all four |v| <= 1 (the count1
// region). What remains, lines [0, i), is the big-values region: bigValues
// = i/2 pairs. bigValues <= 288 always holds structurally, since i starts
// at 576 and every step only decreases it.
func partitionSpectrum(ix *[576]int32) spectrumPartition {
	i := 576
	for i >= 2 && ix[i-1] == 0 && ix[i-2] == 0 {
		i -= 2
	}

	count1 := 0
	for i >= 4 && abs32(ix[i-1]) <= 1 && abs32(ix[i-2]) <= 1 && abs32(ix[i-3]) <= 1 && abs32(ix[i-4]) <= 1 {
		i -= 4
		count1++
	}

	return spectrumPartition{bigValues: i / 2, count1: count1}
}

// abs32 is the int32 absolute value. It does not branch, since the signs of
// quantized lines are as good as random.
func abs32(v int32) int32 {
	sign := v >> 31
	return (v ^ sign) - sign
}
