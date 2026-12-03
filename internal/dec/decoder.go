package dec

// maxSamplesPerFrame mirrors upstream MINIMP3_MAX_SAMPLES_PER_FRAME
// (tools/oracle/minimp3.h:11): 1152 samples/channel * 2 channels, the
// largest interleaved-float PCM one DecodeFrame call can emit.
const maxSamplesPerFrame = 1152 * 2

// maxL3FramePayloadBytes mirrors upstream MAX_L3_FRAME_PAYLOAD_BYTES
// (tools/oracle/minimp3.h:54), which the pin defines equal to
// MAX_FREE_FORMAT_FRAME_SIZE. It bounds the current frame's main-data
// bytes that l3RestoreReservoir appends after the reservoir tail.
const maxL3FramePayloadBytes = maxFreeFormatFrameSize

// FrameInfo mirrors upstream mp3dec_frame_info_t
// (tools/oracle/minimp3.h:13-16). DecodeFrame fills it with the same
// semantics as mp3dec_decode_frame: FrameBytes is the offset to the frame
// plus the frame size (i + frame_size upstream, so it already includes
// FrameOffset), FrameOffset is the number of bytes skipped before the
// frame's header, and the rest describe the decoded frame's format.
type FrameInfo struct {
	FrameBytes, FrameOffset, Channels, SampleRateHz, Layer, BitrateKbps int
}

// mp3Scratch mirrors upstream mp3dec_scratch_t
// (tools/oracle/minimp3.h:232-239): the per-decode working buffers. Upstream
// declares one on the stack per mp3dec_decode_frame call; here it is a field
// of Decoder, reused across calls to stay allocation-free in steady state.
// Most reads see data written earlier in the same frame's decode (grbuf is
// cleared per granule, maindata/syn are overwritten in place, scf and istPos
// are written by l3ReadScalefactors), and there a persistent buffer gives
// the same output as upstream's fresh stack scratch. Some reads can see
// scratch the current frame did not write, on legal and crafted streams
// alike: on the MPEG-2.5 8 kHz mixed table, whose 39 bands outnumber the 36
// scalefactors written, the Huffman decode reads scf[36..38] once the
// spectrum reaches band 36; under intensity stereo, l3StereoProcess reads
// istPos[1] entries channel 1's scalefactors did not write in this frame,
// past its partitions (36..38 on that table, or bands beyond them when the
// channels' block layouts differ) or inside a partition a scfsi copy
// skipped; and an MPEG-1 scfsi copy reads istPos entries no earlier granule
// of the frame wrote, in granule 0 when the private bits shift into its
// scfsi (l3ReadSideInfo) and in granule 1 when its partitions reach past
// those granule 0 wrote, and carries them on. Upstream reads
// uninitialized stack there, so the oracle defines no output for those
// inputs, and the port's output is whatever this persistent scratch holds.
type mp3Scratch struct {
	maindata [maxBitreservoirBytes + maxL3FramePayloadBytes]byte
	grInfo   [4]grInfo
	grbuf    [2 * 576]float32
	scf      [40]float32
	syn      [(18 + 15) * 2 * 32]float32
	istPos   [2][39]uint8
}

// Decoder mirrors upstream mp3dec_t (tools/oracle/minimp3.h:18-23): the
// persistent decoder state carried from one frame to the next. mdctOverlap
// is the hybrid-IMDCT overlap-add memory (mdct_overlap[2][9*32]), qmfState
// the synthesis filterbank memory (qmf_state[15*2*32]), res the bit
// reservoir (reserv + reserv_buf[511]), header the cached header for the
// fast-path (header[4]), and freeFormatBytes the sticky free-format frame
// size (free_format_bytes). scratch is the working set (see mp3Scratch),
// which upstream keeps on the stack rather than in mp3dec_t.
type Decoder struct {
	mdctOverlap     [2][288]float32
	qmfState        [960]float32
	res             reservoir
	header          [4]byte
	freeFormatBytes int
	scratch         mp3Scratch
}

// NewDecoder returns a zero-valued Decoder, mirroring the oracle's
// `mp3dec_t dec = {0}; mp3dec_init(&dec);` (tools/oracle/mp3dump.c:228-229):
// Go zero-initializes every field, and mp3dec_init only clears header[0],
// which is already zero.
func NewDecoder() *Decoder {
	d := &Decoder{}
	d.initState()
	return d
}

// initState mirrors upstream mp3dec_init (tools/oracle/minimp3.h:1708-1711),
// which clears only header[0] so the next DecodeFrame skips the fast path
// and resyncs from scratch.
func (d *Decoder) initState() {
	d.header[0] = 0
}

// reset mirrors the `memset(dec, 0, sizeof(mp3dec_t))` in mp3dec_decode_frame
// (tools/oracle/minimp3.h:1730): when the fast-path header check misses, the
// whole persistent state is zeroed before resyncing. It clears exactly the
// mp3dec_t fields (not scratch, which is not part of mp3dec_t; see
// mp3Scratch).
func (d *Decoder) reset() {
	d.mdctOverlap = [2][288]float32{}
	d.qmfState = [960]float32{}
	d.res = reservoir{}
	d.header = [4]byte{}
	d.freeFormatBytes = 0
}

// Reset clears all persistent decoder state (overlap memory, filterbank
// state, bit reservoir, and cached header) and the scratch buffers, so the
// next DecodeFrame call resyncs from scratch exactly as a freshly
// constructed Decoder would. Scratch is cleared here and not in reset, which
// mirrors upstream's per-resync memset of mp3dec_t: some reads see scratch
// the current frame did not write (see mp3Scratch), and after Reset they
// must not see the previous stream's values. It is exported for package
// mp3's public Decoder.Reset, which cannot call the unexported reset from
// outside this package.
func (d *Decoder) Reset() {
	d.reset()
	d.scratch = mp3Scratch{}
}
