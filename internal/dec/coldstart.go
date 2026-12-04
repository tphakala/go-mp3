package dec

import (
	"github.com/tphakala/go-mp3/internal/bits"
	"github.com/tphakala/go-mp3/internal/tag"
)

// maxLeadingTags bounds how many tags in a row the cold-start rule steps over
// at the start of its input.
const maxLeadingTags = 8

// maxLeadLyrics3Bytes bounds the search for a leading Lyrics3 tag's end marker
// in ColdStartLead, which may run on every DecodeFrame call. It equals pcm's
// resyncWindowBytes, so the frame API steps over the same Lyrics3 tags pcm's
// widest window can. On crafted input (frames that each begin a Lyrics3 tag
// without an end marker) a walk with the bound measured 3.4 times the walk
// without ColdStartLead, and 109 times with a 1 MB unbounded search.
const maxLeadLyrics3Bytes = 16 << 10

// ColdStartLead is go-mp3's own addition, not a port of minimp3, and is the
// cold-start rule's lead step. The public Decoder calls it before the port
// searches mp3, whenever neither the fast path nor the in-sync rule takes the
// frame at mp3[0] (InSyncFrameSize returns 0). With no cached header, minimp3
// confirms a frame only by a chain of up to 10 following headers that ends at
// the end of its input, or by a single frame that exactly fills it, so a run
// of 10 or fewer frames followed by a tag or junk decodes to nothing, and its
// search skips such a run in front of a stream it can confirm.
//
// ColdStartLead looks only at lead, the end of the tags that begin mp3 (up to
// 8 in a row, each a recognized ID3v1, ID3v2, APEv2 with a header, or Lyrics3
// tag); when such a tag reaches the end of mp3, its end is not within mp3, or
// a Lyrics3 tag's end marker is not within maxLeadLyrics3Bytes, there is no
// run. It returns the bounds mp3[off:end] of a run starting at lead, or
// end == 0. The run is a chain of 1 to 10 non-free-format Layer III frames,
// each starting where the previous one ends with a header of the same stream
// (hdrCompare), that ends where a recognized tag begins, at the end of mp3, at
// bytes that are not a frame of the run, or 1 to 3 bytes before the end of
// mp3. A run of one frame must also pass loneFrameValid. A run that minimp3
// accepts at lead by itself is declined: 2 or more frames that leave fewer
// than 4 bytes after them (matchFrame's chain to the end), or one frame that
// fills mp3 from its first byte (findFrame's exact fill).
//
// When missed is true (the caller's previous call found no frame, so mp3 may
// start at a position chosen arbitrarily, such as pcm's tail of a discarded
// window), a run is looked for only when mp3 begins with a recognized tag; the
// public Decoder passes false after a miss whose data began with a frame cut
// short, see ColdStartCut.
//
// The caller clears the decoder state and hands DecodeFrame exactly
// mp3[off:end], so the run decodes as a fresh decoder decodes the same bytes.
// The port accepts its first frame at offset 0: one frame fills the slice
// exactly, or the chain after it ends at the end of the slice (findFrame and
// matchFrame in header.go). Its cost per call is up to 8 leading tags (a
// Lyrics3 one scans at most maxLeadLyrics3Bytes for its end marker), plus at
// most 10 header steps and one side information parse; it never scans.
//
// It reads no decoder state. It is exported only because package mp3's public
// Decoder, the one caller, is in another package.
func ColdStartLead(mp3 []byte, missed bool) (off, end int) {
	lead, ok := leadingTagsEnd(mp3, maxLeadLyrics3Bytes)
	if !ok || (missed && lead == 0) || lead+hdrSize > len(mp3) {
		return 0, 0
	}
	if end := coldStartChain(mp3, lead, lead, true); end > 0 {
		return lead, end
	}
	return 0, 0
}

// ColdStartSpan is go-mp3's own addition, not a port of minimp3, and is the
// cold-start rule's search step. A caller uses it only after DecodeFrame found
// no frame anywhere in mp3; the decoder state is then the same as a fresh
// decoder's, since a miss resets it. It finds a run as ColdStartLead does
// (same leading tags, without the bound on the Lyrics3 search, and the same
// chains) and returns its bounds, mp3[off:end], or end == 0 when there is
// none. It accepts:
//
//   - 2 to 10 frames starting at lead, whatever follows them;
//   - 1 to 10 frames starting anywhere from lead that end where a recognized
//     tag begins;
//   - a single frame that ends exactly at the end of mp3.
//
// A run of one frame must also pass loneFrameValid. A run that ends in junk is
// taken only at lead and only of 2 or more frames: the caller may have chosen
// the start of mp3 arbitrarily (after a miss, or at pcm's tail of a discarded
// window), so a single frame needs a tag or the end of mp3 to anchor its end.
// Layer I and II lookalikes are never accepted, and free-format frames are not
// sized here.
//
// The caller hands DecodeFrame exactly mp3[off:end], which the port accepts at
// offset 0 as for ColdStartLead. Its caller lets it supply at most one run
// per loss of sync (mp3.Decoder.DecodeFrame says when it may supply another),
// so a caller looping over one large buffer is not handed run after run, each
// found by a new scan of the rest. A scan that finds nothing does not count:
// the miss it leaves consumes the whole input.
//
// It reads no decoder state. It is exported only because package mp3's public
// Decoder, the one caller, is in another package.
func ColdStartSpan(mp3 []byte) (off, end int) {
	lead, ok := leadingTagsEnd(mp3, len(mp3))
	if !ok {
		return 0, 0
	}
	for j := lead; j+hdrSize <= len(mp3); j++ {
		if mp3[j] != 0xff { // sync byte first: a cheap prefilter
			continue
		}
		if end := coldStartChain(mp3, j, lead, false); end > 0 {
			return j, end
		}
	}
	return 0, 0
}

// ColdStartCut is go-mp3's own addition, not a port of minimp3. It reports
// whether mp3 begins with a valid Layer III frame header, not free format,
// whose frame runs past the end of mp3: a frame cut short, which a streaming
// caller completes by appending to mp3 and retrying at the same position.
// The public Decoder calls it after a call that found no frame: such a miss
// does not set ColdStartLead's missed, so the retry gets the lead step as a
// fresh decoder does. It reads no decoder state and never scans. It is
// exported only because package mp3's public Decoder, the one caller, is in
// another package.
func ColdStartCut(mp3 []byte) bool {
	if len(mp3) < hdrSize {
		return false
	}
	h := mp3[:hdrSize]
	return sizedLayer3Header(h) && hdrFrameBytes(h, 0)+hdrPadding(h) > len(mp3)
}

// sizedLayer3Header reports whether h, at least hdrSize bytes, is a valid
// Layer III header that is not free format, so its frame size follows from
// the header alone.
func sizedLayer3Header(h []byte) bool {
	return hdrValid(h) && hdrGetLayer(h) == 1 && !hdrIsFreeFormat(h)
}

// leadingTagsEnd returns the offset just past the tags that begin mp3, and
// false when a tag reaches the end of mp3, its end is not within mp3, or more
// than maxLeadingTags tags follow one another. tag.At sees at most
// lyrics3Limit bytes of each tag: ID3v1, ID3v2 and APEv2 are recognized by
// their headers alone, so the limit bounds only the search for a Lyrics3
// tag's end marker.
func leadingTagsEnd(mp3 []byte, lyrics3Limit int) (int, bool) {
	lead := 0
	for range maxLeadingTags {
		k, size := tag.At(mp3[lead : lead+min(len(mp3)-lead, lyrics3Limit)])
		if k == tag.None {
			return lead, true
		}
		// Compare in int64: an APEv2 size can exceed int on 32-bit targets.
		if size == 0 || size >= int64(len(mp3)-lead) {
			return 0, false
		}
		lead += int(size)
	}
	// A ninth tag: only its kind is needed, so a Lyrics3 tag there costs no
	// search for its end marker.
	if tagAt(mp3[lead:]) {
		return 0, false
	}
	return lead, true
}

// coldStartChain walks the frames from the header at mp3[j] and returns the
// end of the chain when the lead step (leadStep, ColdStartLead) or the search
// step (ColdStartSpan) accepts it, or 0.
func coldStartChain(mp3 []byte, j, lead int, leadStep bool) int {
	h := mp3[j:]
	if !sizedLayer3Header(h) {
		return 0
	}
	pos := j
	for k := 1; k <= maxFrameSyncMatches; k++ {
		size := hdrFrameBytes(mp3[pos:], 0) + hdrPadding(mp3[pos:])
		if size <= hdrSize || pos+size > len(mp3) {
			return 0
		}
		pos += size
		anchored := false // the run ends at a recognized tag or at the end of mp3
		switch {
		case pos+hdrSize > len(mp3):
			// Fewer than 4 bytes left: minimp3 confirms 2 or more frames here by
			// its chain (matchFrame), and a single frame that fills mp3 from
			// its first byte (findFrame); leave those to it.
			if k >= 2 || (pos == len(mp3) && j == 0) {
				return 0
			}
			anchored = pos == len(mp3)
		case tagAt(mp3[pos:]):
			anchored = true
		case hdrCompare(h, mp3[pos:]):
			continue
		}
		if !anchored && (j != lead || (k == 1 && !leadStep)) {
			// A run that ends in junk is taken only at lead, and a single frame
			// only in the lead step: the search step also runs where the caller
			// may have chosen the start of mp3 arbitrarily.
			return 0
		}
		if k == 1 && !loneFrameValid(mp3[j:pos]) {
			return 0
		}
		return pos
	}
	return 0 // 10 matching headers: minimp3 confirms the run itself
}

// loneFrameValid reports whether f, exactly one Layer III frame, may be
// decoded as a run of its own: its side information is valid, its
// main_data_begin is 0, and, when it carries a CRC (protection bit 0), the
// CRC-16 matches. A single frame has no following header to confirm it, so
// these checks stand in for one. Random bytes after a valid header pass them
// about once in 5,700 times, which puts a lone false frame at an arbitrary
// position at about 1 in 96 million. main_data_begin 0 means the frame needs
// no earlier frame's data, as the first frame of a stream; a frame with
// main_data_begin above 0 gives no samples at a cold start anyway (the
// reservoir is empty, decode.go), so requiring 0 loses no samples.
//
// It calls the port's side information reader, which writes only gr and the
// bit reader, read-only with respect to the decoder, and lives outside the
// port.
func loneFrameValid(f []byte) bool {
	bs := bits.NewReader(f[hdrSize:])
	crc := hdrIsCRC(f)
	if crc {
		bs.Bits(16)
	}
	var gr [4]grInfo
	if l3ReadSideInfo(&bs, gr[:], f, len(f)-hdrSize) != 0 || bs.Overrun() {
		return false
	}
	if !crc {
		return true
	}
	// No overrun, so the side information, n bytes after the CRC word, lies
	// within f.
	n := (bs.Pos() - 16) / 8
	return uint16(f[4])<<8|uint16(f[5]) == crc16(crc16(0xffff, f[2:4]), f[6:6+n])
}

// crc16 continues the CRC-16 of ISO/IEC 11172-3 (error_check) over p from the
// register value crc: generator polynomial x^16 + x^15 + x^2 + 1 (0x8005),
// most significant bit first, register initialized to all ones and no final
// inversion. A protected Layer III frame carries it over the last two header
// bytes and the side information, stored big-endian in the two bytes after
// the header.
func crc16(crc uint16, p []byte) uint16 {
	for _, c := range p {
		crc ^= uint16(c) << 8
		for range 8 {
			if crc&0x8000 != 0 {
				crc = crc<<1 ^ 0x8005
			} else {
				crc <<= 1
			}
		}
	}
	return crc
}

// tagKindBytes is how many bytes tag.At reads to tell which tag begins a
// slice: the 32-byte APEv2 header block is the longest (internal/tag/tag.go).
const tagKindBytes = 32

// tagAt reports whether a recognized tag begins b. Only the kind matters here,
// so tag.At sees at most tagKindBytes: a Lyrics3 tag is then still recognized
// by its "LYRICSBEGIN", without the search for its end marker that would make
// a scan over many candidate chains quadratic in len(b).
func tagAt(b []byte) bool {
	k, _ := tag.At(b[:min(len(b), tagKindBytes)])
	return k != tag.None
}
