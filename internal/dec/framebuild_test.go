package dec

import "github.com/tphakala/go-mp3/internal/bits"

// Header version bits (hdr[1] bits 4..3): 00 MPEG-2.5, 10 MPEG-2, 11 MPEG-1
// (01 is reserved), as HDR_TEST_MPEG1 and HDR_TEST_NOT_MPEG25 read them
// (tools/oracle/minimp3.h:67-68).
const (
	testMPEG25 = 0
	testMPEG2  = 2
	testMPEG1  = 3
)

// testL3Header returns a Layer III header with no CRC and no padding. The
// layer bits are 01 and the protection bit is set, so hdr[1] is 0xE3, 0xF3 or
// 0xFB for MPEG-2.5, MPEG-2 and MPEG-1. mode is the two channel-mode bits
// (3 is mono) and modeExt the two mode-extension bits. hdrTestIStereo reads
// the intensity bit alone (scalefactors.go:35, minimp3.h:69), whatever the
// mode, so callers keep modeExt 0 unless a case tests MS or intensity stereo.
func testL3Header(version, bitrateIdx, srIdx, mode, modeExt byte) [4]byte {
	return [4]byte{
		0xFF,
		0xE0 | version<<3 | 1<<1 | 1,
		bitrateIdx<<4 | srIdx<<2,
		mode<<6 | modeExt<<4,
	}
}

// testGranule is one granule-channel's Layer III side info, in the field
// order L3_read_side_info reads it (tools/oracle/minimp3.h:484-606, ported
// in l3ReadSideInfo). blockType != 0 selects window switching: mixed,
// tableSelect[0..1] and subblockGain apply; otherwise tableSelect[0..2] and
// region0/region1 apply. preflag is written for MPEG-1 only.
type testGranule struct {
	part23Length     uint32
	bigValues        uint32
	globalGain       uint32
	scalefacCompress uint32
	blockType        uint32
	mixed            uint32
	tableSelect      [3]uint32
	subblockGain     [3]uint32
	region0, region1 uint32
	preflag          uint32
	scalefacScale    uint32
	count1Table      uint32
}

// buildL3Frame returns one Layer III frame: hdr, side info with
// main_data_begin 0 and zero private and scfsi bits, then mainData, zero
// padded (or cut) to the frame size hdr declares. gr lists granule-channels
// granule-major, channel-minor (2*nch entries for MPEG-1, nch otherwise).
// Every side-info layout is a whole number of bytes, so mainData starts
// right after it. The caller keeps the part23Length sum within the main
// data, or l3ReadSideInfo rejects the frame.
func buildL3Frame(hdr [4]byte, gr []testGranule, mainData []byte) []byte {
	mpeg1 := hdrTestMPEG1(hdr[:])
	nch, _, grCount := grCountForHeader(hdr[:])
	if len(gr) != grCount {
		panic("buildL3Frame: wrong number of granule-channels")
	}
	size := hdrFrameBytes(hdr[:], 0) + hdrPadding(hdr[:])

	w := bits.NewWriter(append(make([]byte, 0, size), hdr[:]...))
	if mpeg1 {
		w.WriteBits(0, 9)       // main_data_begin
		w.WriteBits(0, 7+2*nch) // private bits and scfsi
	} else {
		w.WriteBits(0, 8+nch) // main_data_begin and private bits
	}
	for _, g := range gr {
		if g.part23Length > 4095 {
			panic("buildL3Frame: part2_3_length does not fit 12 bits")
		}
		w.WriteBits(g.part23Length, 12)
		w.WriteBits(g.bigValues, 9)
		w.WriteBits(g.globalGain, 8)
		if mpeg1 {
			w.WriteBits(g.scalefacCompress, 4)
		} else {
			w.WriteBits(g.scalefacCompress, 9)
		}
		if g.blockType != 0 {
			w.WriteBits(1, 1)
			w.WriteBits(g.blockType, 2)
			w.WriteBits(g.mixed, 1)
			w.WriteBits(g.tableSelect[0], 5)
			w.WriteBits(g.tableSelect[1], 5)
			for _, sbg := range g.subblockGain {
				w.WriteBits(sbg, 3)
			}
		} else {
			w.WriteBits(0, 1)
			for _, ts := range g.tableSelect {
				w.WriteBits(ts, 5)
			}
			w.WriteBits(g.region0, 4)
			w.WriteBits(g.region1, 3)
		}
		if mpeg1 {
			w.WriteBits(g.preflag, 1)
		}
		w.WriteBits(g.scalefacScale, 1)
		w.WriteBits(g.count1Table, 1)
	}
	frame := append(w.Flush(), mainData...)
	if len(frame) > size {
		return frame[:size]
	}
	return append(frame, make([]byte, size-len(frame))...)
}
