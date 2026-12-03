package dec

// l3Reorder mirrors upstream L3_reorder (tools/oracle/minimp3.h:995-1010):
// de-interleaves a mixed/short block's three interleaved subwindow
// sequences (window 0, window 1, window 2 samples grouped by window
// rather than by frequency) back into per-window contiguous order.
//
// grbuf is already offset to the short-block region (mirrors upstream's
// call-site offset s->grbuf[ch] + n_long_bands*18,
// tools/oracle/minimp3.h:1265); the caller is responsible for that
// offset and for gating the call on gr.nShortSfb != 0, exactly mirroring
// the call site. grbuf must reach as far as the walk does: the channel's
// end for every table except the MPEG-2.5 8 kHz mixed row, whose walk runs
// 24 floats past it and which the caller routes through l3ReorderSpill.
// scratch must have room for at least as many floats as
// this call ends up writing (mirrors upstream reusing s->syn[0] as
// scratch space; its contents beyond what this function writes are
// irrelevant since the final copy-back only touches the floats actually
// produced). gr.sfbTab[gr.nLongSfb:] mirrors the call site's
// gr_info->sfbtab + gr_info->n_long_sfb (a zero-terminated sequence of
// 3-tuples, one window width per short scalefactor band).
func l3Reorder(grbuf, scratch []float32, gr *grInfo) {
	sfb := gr.sfbTab[gr.nLongSfb:]
	srcOff, dstOff := 0, 0

	for sfb[0] != 0 {
		length := int(sfb[0])
		for i := range length {
			scratch[dstOff+0] = grbuf[srcOff+i]
			scratch[dstOff+1] = grbuf[srcOff+length+i]
			scratch[dstOff+2] = grbuf[srcOff+2*length+i]
			dstOff += 3
		}
		srcOff += 3 * length
		sfb = sfb[3:]
	}

	copy(grbuf[:dstOff], scratch[:dstOff])
}

// l3ReorderSpill runs l3Reorder for a short block whose walk passes the end
// of its channel, at channel offset off (576*ch + n_long_bands*18). It is a
// layout adapter, not a port of a minimp3 function.
//
// On the MPEG-2.5 8 kHz mixed row (g_scf_mixed[1],
// tools/oracle/minimp3.h:508) the walk starts at n_long_bands*18 = 72 and
// covers 528 floats, so it ends 24 floats past the channel's 576. Upstream
// passes an unbounded pointer (tools/oracle/minimp3.h:1265) into
// mp3dec_scratch_t, whose grbuf[2][576] is followed directly by scf[40]
// (tools/oracle/minimp3.h:237): channel 0's walk reads and writes
// grbuf[1][0..23], channel 1's reads and writes scf[0..23]. Channel 0's
// reads and writes and channel 1's reads reach the decoded output, so they
// are part of the oracle's result. Channel 1's write into scf does not: a
// later granule's scalefactors rewrite every entry below 24 its Huffman
// decode reads. The stage rebuilds that adjacent layout from s.grbuf and
// s.scf, runs the unchanged l3Reorder on it and copies both parts back, so
// the port matches upstream bit for bit while every other stage keeps its
// 576-float bounds.
//
// It is kept out of line so the 4,768-byte stage stays out of l3Decode's
// stack frame on this rare path.
//
//go:noinline
func l3ReorderSpill(s *mp3Scratch, off int, gr *grInfo) {
	var stage [2*576 + 40]float32
	copy(stage[:2*576], s.grbuf[:])
	copy(stage[2*576:], s.scf[:])
	l3Reorder(stage[off:], s.syn[:], gr)
	copy(s.grbuf[:], stage[:2*576])
	copy(s.scf[:], stage[2*576:])
}
