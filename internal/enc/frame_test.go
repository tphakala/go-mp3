package enc

import (
	"bytes"
	"testing"

	"github.com/tphakala/go-mp3/internal/bits"
	"github.com/tphakala/go-mp3/internal/testsignal"
)

// codeGranuleFresh runs codeGranule against a freshly reset quantization
// loopSpectrum, for tests that code one spectrum once.
func codeGranuleFresh(xr *[576]float64, budget int, lay *bandLayout, gc *granuleCoding) {
	ls := new(loopSpectrum)
	ls.reset(xr, lay)
	codeGranule(ls, budget, gc)
}

// TestFrameHeaderKnownBytes hand-computes the packed header bytes for a
// small grid of cases and checks frameHeader against them bit by bit, never
// against frameHeader's own output. Byte layout: byte0 = top 8 bits of
// sync (always 0xFF); byte1 = sync tail(3)=111, ID(2)=11, layer(2)=01,
// protection_bit(1)=1 (always 0xFB for this scope); byte2 =
// bitrate_index(4) | sampling_frequency(2) | padding_bit(1) |
// private_bit(1)=0; byte3 = mode(2) | mode_extension(2)=0 | copyright(1)=0 |
// original(1)=1 | emphasis(2)=0.
func TestFrameHeaderKnownBytes(t *testing.T) {
	cases := []struct {
		name                              string
		bitrateIndex, srIndex, padding, m int
		want                              [4]byte
	}{
		// 128 kbps (index 9) = 1001b -> byte2 = 1001_00_0_0 = 0x90;
		// stereo (mode 0) -> byte3 = 00_00_0_1_00 = 0x04.
		{"128kbps 44.1kHz stereo unpadded", 9, 0, 0, 0, [4]byte{0xFF, 0xFB, 0x90, 0x04}},
		// mono (mode 3) -> byte3 = 11_00_0_1_00 = 0xC4.
		{"128kbps 44.1kHz mono unpadded", 9, 0, 0, 3, [4]byte{0xFF, 0xFB, 0x90, 0xC4}},
		// srIndex 1 (48000) -> byte2 = 1001_01_0_0 = 0x94.
		{"128kbps 48kHz stereo unpadded", 9, 1, 0, 0, [4]byte{0xFF, 0xFB, 0x94, 0x04}},
		// srIndex 2 (32000) -> byte2 = 1001_10_0_0 = 0x98.
		{"128kbps 32kHz stereo unpadded", 9, 2, 0, 0, [4]byte{0xFF, 0xFB, 0x98, 0x04}},
		// padding=1 -> byte2 = 1001_00_1_0 = 0x92.
		{"128kbps 44.1kHz stereo padded", 9, 0, 1, 0, [4]byte{0xFF, 0xFB, 0x92, 0x04}},
		// bitrateIndex 1 (32kbps) = 0001b -> byte2 = 0001_00_0_0 = 0x10.
		{"32kbps (index 1) 44.1kHz stereo unpadded", 1, 0, 0, 0, [4]byte{0xFF, 0xFB, 0x10, 0x04}},
		// bitrateIndex 14 (320kbps) = 1110b -> byte2 = 1110_00_0_0 = 0xE0.
		{"320kbps (index 14) 44.1kHz stereo unpadded", 14, 0, 0, 0, [4]byte{0xFF, 0xFB, 0xE0, 0x04}},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := frameHeader(c.bitrateIndex, c.srIndex, c.padding, c.m, 0)
			if got != c.want {
				t.Fatalf("frameHeader(%d,%d,%d,%d,0) = % X, want % X",
					c.bitrateIndex, c.srIndex, c.padding, c.m, got, c.want)
			}
		})
	}
}

func TestFrameHeaderModeExtension(t *testing.T) {
	// 128kbps 44.1kHz, M/S frame: mode 01, mode_extension 10 (M/S on,
	// intensity off): byte 3 = 0110_0100 = 0x64. An L/R frame of
	// the same stream differs only in mode_extension 00: 0100_0100 = 0x44.
	h := frameHeader(9, 0, 0, 1, 2)
	if h != [4]byte{0xFF, 0xFB, 0x90, 0x64} {
		t.Fatalf("MS header = % X, want FF FB 90 64", h)
	}
	if h := frameHeader(9, 0, 0, 1, 0); h != [4]byte{0xFF, 0xFB, 0x90, 0x44} {
		t.Fatalf("LR header = % X, want FF FB 90 44", h)
	}
}

// TestPaddingAccumulator checks paddingState.next against an
// independently-derived closed form. With acc starting at 0, incrementing
// by a fixed residue r < sr each step and firing (subtracting sr) whenever
// acc >= sr is the standard rational-accumulator identity: after k steps,
// the number of fires equals floor(k*r/sr) and the cumulative base+padding
// byte total equals floor(k*144000*kbps/sr) exactly (144000*kbps =
// sr*base+r by definition of base and r, so k*base + floor(k*r/sr) =
// floor(k*(sr*base+r)/sr) = floor(k*144000*kbps/sr)).
func TestPaddingAccumulator(t *testing.T) {
	t.Run("44.1kHz 128kbps", func(t *testing.T) {
		const kbps = 128
		const sr = 44100
		const base = 417 // 144000*128/44100 floored, hand-computed: 44100*417=18,389,700
		// hand-computed: 144000*128 = 18,432,000; 18,432,000 - 44100*417
		// (18,389,700) = 42,300.
		const r = 42300

		var p paddingState
		gotPadded := 0
		cumBytes := 0
		for k := 1; k <= 1000; k++ {
			pad := p.next(kbps, sr)
			if pad != 0 && pad != 1 {
				t.Fatalf("frame %d: padding = %d, want 0 or 1", k, pad)
			}
			gotPadded += pad
			cumBytes += base + pad

			wantCum := (k * 144000 * kbps) / sr
			if cumBytes != wantCum {
				t.Fatalf("frame %d: cumulative bytes = %d, want %d", k, cumBytes, wantCum)
			}
		}

		wantPadded := (1000 * r) / sr
		if gotPadded != wantPadded {
			t.Fatalf("padded count over 1000 frames = %d, want floor(1000*%d/%d) = %d", gotPadded, r, sr, wantPadded)
		}
	})

	t.Run("48kHz never padded", func(t *testing.T) {
		rates := []int{32, 40, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320}
		for _, kbps := range rates {
			var p paddingState
			for k := range 1000 {
				if pad := p.next(kbps, 48000); pad != 0 {
					t.Fatalf("kbps=%d frame %d: padding = %d, want 0 (48kHz divides 144000*kbps exactly)", kbps, k, pad)
				}
			}
		}
	})
}

// fullScaleSpectrum builds a 576-line LCG spectrum tapered toward the tail
// (so partitionSpectrum sometimes finds a nonempty count1/rzero region) but
// scaled to amp at the low-frequency end, which the quantizer and
// minGlobalGain can drive arbitrarily close to maxQuant.
func fullScaleSpectrum(seed *uint64, amp float64) [576]float64 {
	var xr [576]float64
	for i := range xr {
		frac := float64(576-i) / 576
		v := testsignal.LCG(seed) * amp * frac
		if testsignal.LCG(seed) < 0.5 {
			v = -v
		}
		xr[i] = v
	}
	return xr
}

// TestCodeGranuleFits requires codeGranule always ends with ri.bits <=
// budget, across a spread of budgets from very tight to generous. The
// tightest budget (120 bits) is far below what even global_gain=255 can
// reach for a full-scale spectrum, so it must exercise the spectral
// truncation fallback; that is checked directly (globalGain saturated at
// 255).
func TestCodeGranuleFits(t *testing.T) {
	var seed uint64 = 99
	xr := fullScaleSpectrum(&seed, 30000)
	lay := &layoutLong[0]

	budgets := []int{120, 300, 3000}
	for _, budget := range budgets {
		var gc granuleCoding
		codeGranuleFresh(&xr, budget, lay, &gc)
		if gc.ri.bits > budget {
			t.Fatalf("budget %d: ri.bits = %d, exceeds budget", budget, gc.ri.bits)
		}
		if budget == 120 && gc.globalGain != 255 {
			t.Fatalf("budget 120: want the truncation fallback engaged (globalGain=255), got globalGain=%d bits=%d",
				gc.globalGain, gc.ri.bits)
		}
	}
}

// TestCodeGranuleBudgetCap is the addendum's new hard requirement: a
// budgetBits value beyond maxPart23Length (4095, part_2_3_length's 12-bit
// field width) must still leave ri.bits <= 4095, not merely <= budgetBits.
// 5676 is the addendum's worked 32kHz/320kbps/mono example (mainBits=11352,
// budget=mainBits/2=5676). A full-scale granule's bit cost decreases
// gradually as global_gain rises; an implementation that rate-loops against
// the raw uncapped budget would very likely stop somewhere in (4095,5676],
// which this assertion catches.
func TestCodeGranuleBudgetCap(t *testing.T) {
	var seed uint64 = 4095
	xr := fullScaleSpectrum(&seed, 8000)
	lay := &layoutLong[2] // 32000 Hz, matching the worked example's rate

	var gc granuleCoding
	codeGranuleFresh(&xr, 5676, lay, &gc)
	if gc.ri.bits > maxPart23Length {
		t.Fatalf("budgetBits=5676: ri.bits = %d, want <= %d (the part_2_3_length field cap)", gc.ri.bits, maxPart23Length)
	}
	if gc.part23Length > maxPart23Length {
		t.Fatalf("budgetBits=5676: part23Length = %d, want <= %d", gc.part23Length, maxPart23Length)
	}
}

// TestAssembleFrameLength requires assembleFrame's assembled frame length
// equals the ISO CBR formula 144000*kbps/sr + padding exactly, over every
// sample rate, every one of the 14 CBR bitrate indices, both channel modes,
// and both padding values. Granules are coded on the all-zero spectrum (0
// Huffman bits, well within any of this grid's budgets), isolating the
// assertion to assembleFrame's framing/stuffing arithmetic rather than the
// rate loop.
func TestAssembleFrameLength(t *testing.T) {
	var xr [576]float64 // all-zero: codeGranule always lands at 0 bits

	modes := []struct {
		mode int
		nch  int
	}{
		{0, 2}, // stereo
		{3, 1}, // single_channel
	}

	for sr := range 3 {
		lay := &layoutLong[sr]
		for bitrateIndex := 1; bitrateIndex <= 14; bitrateIndex++ {
			for _, m := range modes {
				for _, padding := range []int{0, 1} {
					budget := granuleBudgetBits(bitrateIndex, sr, padding, m.nch)

					var gr [2][2]granuleCoding
					for g := range 2 {
						for ch := range m.nch {
							codeGranuleFresh(&xr, budget, lay, &gr[g][ch])
						}
					}

					got := assembleFrame(nil, bitrateIndex, sr, padding, m.mode, &gr, m.nch)
					want := frameLength(bitrateIndex, sr, padding)
					if len(got) != want {
						t.Fatalf("sr=%d bitrateIndex=%d nch=%d padding=%d: len = %d, want %d",
							sr, bitrateIndex, m.nch, padding, len(got), want)
					}
				}
			}
		}
	}
}

func TestFrameFIFOThreading(t *testing.T) {
	// Three tiny synthetic frames, hand-checkable: frame lengths 20/20/20,
	// base 8 (12 area bytes each). Place spans crossing slot boundaries
	// and verify byte-exact landing positions.
	var f frameFIFO
	hdr := make([]byte, 8)
	for i := range hdr {
		hdr[i] = 0xAA
	}
	f.push(hdr, 20)
	if f.unfilled() != 12 {
		t.Fatalf("unfilled = %d, want 12", f.unfilled())
	}
	span1 := []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10} // 10 bytes into slot 0
	f.place(span1)
	f.push(hdr, 20)
	span2 := []byte{11, 12, 13, 14} // 2 into slot 0's tail, 2 into slot 1
	f.place(span2)
	// Slot 0 is now complete: area bytes 1..12 present.
	out := f.flushInto(nil)
	if len(out) != 20 {
		t.Fatalf("flushed %d bytes, want one 20-byte frame", len(out))
	}
	for i := range 8 {
		if out[i] != 0xAA {
			t.Fatalf("header byte %d clobbered", i)
		}
	}
	for i := range 12 {
		if out[8+i] != byte(i+1) {
			t.Fatalf("area byte %d = %d, want %d", i, out[8+i], i+1)
		}
	}
	if f.count != 1 || f.unfilled() != 10 {
		t.Fatalf("after flush: count %d unfilled %d, want 1/10", f.count, f.unfilled())
	}
	out = f.flushAll(out)
	if len(out) != 40 {
		t.Fatalf("flushAll total %d, want 40", len(out))
	}
	for i := 2; i < 12; i++ { // slot 1 area bytes 2..11 are drain stuffing (0..1 hold 13, 14)
		if out[20+8+i] != 0 {
			t.Fatalf("drain stuffing byte %d = %d, want 0", i, out[20+8+i])
		}
	}
}

func TestFrameFIFOOccupancyAgreement(t *testing.T) {
	// Pseudo-random push/place sequence: unfilled() must equal the
	// reservoir recurrence at every step. Integer-only LCG driving.
	var f frameFIFO
	var r reservoir
	seed := uint64(77)
	hdr := make([]byte, 36) // 4 + 32: stereo side info size
	area := 381             // 128k/44.1 stereo
	span := make([]byte, 512)
	for range 60 {
		f.push(hdr, 4+32+area)
		seed = seed*6364136223846793005 + 1442695040888963407
		spend := 200 + int(seed>>58) // 200..263 bytes, always < area: occ grows
		lo, hi := r.spendBounds(area, 511)
		if spend < lo {
			spend = lo
		}
		if spend > hi {
			spend = hi
		}
		f.place(span[:spend])
		r.commitFrame(area, spend)
		_ = f.flushInto(nil)
		if f.unfilled() != r.occ {
			t.Fatalf("FIFO unfilled %d != reservoir occ %d", f.unfilled(), r.occ)
		}
	}
}

func TestZeroReservoirEquivalence(t *testing.T) {
	// Bridge gate: with spend pinned to the full area every frame
	// (occupancy stays 0, mdb stays 0), the FIFO path must produce the
	// EXACT bytes of the Phase 3 single-frame layout: header, side info
	// (mdb=0), main data, zero stuffing to frame length. The reference
	// below is the frozen Phase 3 layout, kept test-local.
	gcs := frameTestCodings(t) // helper: code two granules of LCG spectra via codeGranule
	ref := legacyAppendFrame(nil, 9, 0, 0, 3, gcs, 1)

	var f frameFIFO
	hdr := make([]byte, 0, maxFrameBytes)
	hdr, base := renderFrameInto(hdr, 9, 0, 0, 3, 0, gcs, 1, 0) // mode 3, modeExt 0, mdb 0
	n := frameLength(9, 0, 0)
	f.push(hdr, n)
	main := renderMainData(nil, gcs, 1, 0) // sum part23 bits, byte-padded
	// Pin spend to the full area: append ancillary zeros.
	for len(main) < n-base {
		main = append(main, 0)
	}
	f.place(main)
	got := f.flushInto(nil)
	if !bytes.Equal(got, ref) {
		t.Fatalf("FIFO zero-reservoir frame differs from the Phase 3 layout")
	}
}

// legacyAppendFrame is the frozen Phase 3 whole-frame layout, kept here as
// TestZeroReservoirEquivalence's reference: appendFrame's exact pre-Task-2
// body (renamed to avoid colliding with the production identifiers this
// task introduces), updated only for writeSideInfo's now-required
// mainDataBegin parameter, passed 0 to reproduce the old hardcoded value.
func legacyAppendFrame(dst []byte, bitrateIndex, srIndex, padding, mode int, gr *[2][2]granuleCoding, nch int) []byte {
	frameStart := len(dst)
	header := frameHeader(bitrateIndex, srIndex, padding, mode, 0)
	dst = append(dst, header[:]...)

	lay := &layoutLong[srIndex]
	w := bits.NewWriter(dst)
	writeSideInfo(&w, gr, nch, 0)
	for g := range 2 {
		for ch := range nch {
			gc := &gr[g][ch]
			part2 := writeScalefactors(&w, gc)
			part3 := writeSpectrum(&w, &gc.ix, gc.part, gc.ri, lay)
			if part2 != gc.part2Bits || part3 != gc.ri.bits || part2+part3 != gc.part23Length {
				panic("enc: legacyAppendFrame: part2+part3 bit count diverged from codeGranule's recorded part23Length")
			}
		}
	}
	dst = w.Flush()

	want := frameStart + frameLength(bitrateIndex, srIndex, padding)
	if len(dst) > want {
		panic("enc: legacyAppendFrame: main data overflowed the frame's byte budget")
	}
	for len(dst) < want {
		dst = append(dst, 0)
	}
	return dst
}

// frameTestCodings codes two granules of a mono frame (128kbps/44.1kHz)
// through the production codeGranule, from fixed LCG spectra
// (fullScaleSpectrum: integer/stored values only, golden-input
// discipline), for TestZeroReservoirEquivalence's byte comparison. Channel
// 1 is left at its zero value since nch=1 never reads it.
func frameTestCodings(t *testing.T) *[2][2]granuleCoding {
	t.Helper()
	lay := &layoutLong[0]
	budget := granuleBudgetBits(9, 0, 0, 1)

	var gr [2][2]granuleCoding
	seed := uint64(2026)
	for g := range 2 {
		xr := fullScaleSpectrum(&seed, 12000)
		codeGranuleFresh(&xr, budget, lay, &gr[g][0])
	}
	return &gr
}

// TestWriteSideInfoWindowSwitching hand-computes the packed side-info bits
// for a frame whose granule 0 is a window-switching (short) granule and
// granule 1 is a plain long granule, then reads every field back with an
// independent bits.Reader and checks it against the hand-computed
// expectation, never against writeSideInfo's own output. This is the KAT
// for design decision 5's window-switching branch: window_switching_flag,
// block_type, mixed_block_flag=0, table_select[0..1], subblock_gain[0..2]
// in place of the long branch's table_select[0..2]/region0_count/
// region1_count, with preflag/scalefac_scale/count1table_select shared by
// both branches (per writeSideInfo's doc comment, decision 2: the preflag
// bit is physically transmitted for every granule, short included).
func TestWriteSideInfoWindowSwitching(t *testing.T) {
	const nch = 1
	const mainDataBegin = 37

	var gr [2][2]granuleCoding

	// Granule 0: window-switching (short), known ssg/tables/scfCompress.
	g0 := &gr[0][0]
	g0.blockType = blockShort
	g0.part23Length = 100
	g0.part.bigValues = 50
	g0.globalGain = 120
	g0.scfCompress = 7
	g0.ri.tableSelect = [3]uint8{5, 9, 99} // tableSelect[2] never read for a WS granule
	g0.sf.subblockGain = [3]int{2, 5, 7}
	g0.sf.preflag = 0
	g0.sf.scalefacScale = 1
	g0.ri.count1Table = 1

	// Granule 1: plain long granule, the flag=0 branch (unchanged layout).
	g1 := &gr[1][0]
	g1.blockType = blockLong
	g1.part23Length = 200
	g1.part.bigValues = 150
	g1.globalGain = 200
	g1.scfCompress = 3
	g1.ri.tableSelect = [3]uint8{10, 20, 30}
	g1.ri.region0Count = 9
	g1.ri.region1Count = 4
	g1.sf.preflag = 1
	g1.sf.scalefacScale = 0
	g1.ri.count1Table = 0
	g1.scfsi = 5 // gr[1][ch].scfsi drives the top-level per-channel scfsi field

	var buf []byte
	w := bits.NewWriter(buf)
	writeSideInfo(&w, &gr, nch, mainDataBegin)
	if got, want := w.BitsWritten(), sideInfoBits(nch); got != want {
		t.Fatalf("writeSideInfo wrote %d bits, want sideInfoBits(%d) = %d", got, nch, want)
	}
	buf = w.Flush()

	r := bits.NewReader(buf)
	checkField := func(name string, n int, want uint32) {
		t.Helper()
		if got := r.Bits(n); got != want {
			t.Fatalf("%s: got %d, want %d", name, got, want)
		}
	}

	checkField("main_data_begin", 9, mainDataBegin)
	checkField("private_bits", 5, 0) // mono
	checkField("scfsi ch0", 4, 5)

	// Granule 0 (window-switching branch).
	checkField("gr0 part23Length", 12, 100)
	checkField("gr0 bigValues", 9, 50)
	checkField("gr0 globalGain", 8, 120)
	checkField("gr0 scfCompress", 4, 7)
	checkField("gr0 window_switching_flag", 1, 1)
	checkField("gr0 block_type", 2, blockShort)
	checkField("gr0 mixed_block_flag", 1, 0)
	checkField("gr0 table_select[0]", 5, 5)
	checkField("gr0 table_select[1]", 5, 9)
	checkField("gr0 subblock_gain[0]", 3, 2)
	checkField("gr0 subblock_gain[1]", 3, 5)
	checkField("gr0 subblock_gain[2]", 3, 7)
	checkField("gr0 preflag", 1, 0)
	checkField("gr0 scalefac_scale", 1, 1)
	checkField("gr0 count1table_select", 1, 1)

	// Granule 1 (long, flag=0 branch: unchanged from before this task).
	checkField("gr1 part23Length", 12, 200)
	checkField("gr1 bigValues", 9, 150)
	checkField("gr1 globalGain", 8, 200)
	checkField("gr1 scfCompress", 4, 3)
	checkField("gr1 window_switching_flag", 1, 0)
	checkField("gr1 table_select[0]", 5, 10)
	checkField("gr1 table_select[1]", 5, 20)
	checkField("gr1 table_select[2]", 5, 30)
	checkField("gr1 region0_count", 4, 9)
	checkField("gr1 region1_count", 3, 4)
	checkField("gr1 preflag", 1, 1)
	checkField("gr1 scalefac_scale", 1, 0)
	checkField("gr1 count1table_select", 1, 0)

	if r.Pos() != sideInfoBits(nch) {
		t.Fatalf("consumed %d bits reading back, want sideInfoBits(%d) = %d", r.Pos(), nch, sideInfoBits(nch))
	}
	if r.Overrun() {
		t.Fatalf("bits.Reader overran the packed side info")
	}
}

// TestCodeGranuleLeavesRoomForScalefactors requires part2 and part3 together to fit the
// 12-bit part_2_3_length whatever budget the caller has.
func TestCodeGranuleLeavesRoomForScalefactors(t *testing.T) {
	seed, most := uint64(5), 0
	for i := range 40 { // the levels between two gains, so that some coding all but fills the field
		xr := flatSpectrum(&seed, 0.01*(1+float64(i)/100))
		gc := granuleCoding{part2Bits: 74}
		codeGranuleFresh(&xr, 3*maxPart23Length, &layoutLong[0], &gc)
		most = max(most, gc.part23Length)
	}
	if most > maxPart23Length || most < maxPart23Length-200 {
		t.Errorf("part23Length reaches %d, want at most %d and near it", most, maxPart23Length)
	}
}
