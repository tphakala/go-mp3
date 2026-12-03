package dec

import "github.com/tphakala/go-mp3/internal/tag"

// maxLeadingTags bounds how many tags in a row ColdStartSpan steps over at the
// start of its input.
const maxLeadingTags = 8

// ColdStartSpan is go-mp3's own addition, not a port of minimp3. A caller uses
// it only after DecodeFrame found no frame anywhere in mp3; the decoder state
// is then the same as a fresh decoder's, since a miss resets it. minimp3
// confirms a frame without a cached header only by a chain of up to 10
// following headers that ends at the end of its input, or by a single frame
// that exactly fills it, so a stream of 10 or fewer frames followed by a tag or
// junk decodes to nothing. ColdStartSpan finds such a run and returns its
// bounds, mp3[off:end], or end == 0 when there is none.
//
// lead is the end of the tags that begin mp3 (up to 8 in a row, each a
// recognized ID3v1, ID3v2, APEv2 with a header, or Lyrics3 tag); when such a
// tag reaches the end of mp3 or its end is not within mp3, there is no span.
// The run is a chain of non-free-format Layer III frames, each starting where
// the previous one ends with a header of the same stream (hdrCompare). It is
// accepted when it is:
//
//   - 1 to 10 frames starting at lead that end where a recognized tag begins;
//   - 2 to 10 frames starting after lead that end where a recognized tag begins;
//   - 2 to 10 frames starting at lead that end at bytes that are not a header
//     of the stream (junk, padding, 1 to 3 stray bytes);
//   - 1 to 10 frames starting at lead > 0 that end exactly at the end of mp3.
//
// A single frame is trusted only at lead, the position where the caller
// expects a frame, because a valid header whose length happens to land on a
// tag turns up somewhere in random bytes far too often. Layer I and II
// lookalikes are never accepted, and free-format frames are not sized here.
//
// The caller hands DecodeFrame exactly mp3[off:end]. minimp3 then accepts the
// first frame at offset 0: one frame fills the slice exactly, or the chain
// after it ends at the end of the slice (findFrame and matchFrame in
// header.go). Decoding reads only the frame's own bytes, so the samples equal
// those of the same frame in any buffer.
//
// Its caller applies it at most once per loss of sync (mp3.Decoder.DecodeFrame
// says when it applies again), so a caller looping over one large buffer is
// not handed run after run, each found by a new scan of the rest.
//
// It reads no decoder state. It is exported only because package mp3's public
// Decoder, the one caller, is in another package.
func ColdStartSpan(mp3 []byte) (off, end int) {
	lead, ok := leadingTagsEnd(mp3)
	if !ok {
		return 0, 0
	}
	for j := lead; j+hdrSize <= len(mp3); j++ {
		if mp3[j] != 0xff { // sync byte first: a cheap prefilter
			continue
		}
		if end := coldStartChain(mp3, j, lead); end > 0 {
			return j, end
		}
	}
	return 0, 0
}

// leadingTagsEnd returns the offset just past the tags that begin mp3, and
// false when a tag reaches the end of mp3, its end is not within mp3, or more
// than maxLeadingTags tags follow one another.
func leadingTagsEnd(mp3 []byte) (int, bool) {
	lead := 0
	for range maxLeadingTags {
		k, size := tag.At(mp3[lead:])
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
// end of the chain when ColdStartSpan accepts it, or 0.
func coldStartChain(mp3 []byte, j, lead int) int {
	h := mp3[j:]
	if !hdrValid(h) || hdrGetLayer(h) != 1 || hdrIsFreeFormat(h) {
		return 0
	}
	pos := j
	for k := 1; k <= maxFrameSyncMatches; k++ {
		size := hdrFrameBytes(mp3[pos:], 0) + hdrPadding(mp3[pos:])
		if size <= hdrSize || pos+size > len(mp3) {
			return 0
		}
		pos += size
		var accept bool
		switch {
		case pos == len(mp3):
			accept = j == lead && lead > 0
		case tagAt(mp3[pos:]):
			accept = j == lead || k >= 2
		case pos+hdrSize <= len(mp3) && hdrCompare(h, mp3[pos:]):
			continue
		default:
			accept = j == lead && k >= 2
		}
		if accept {
			return pos
		}
		return 0
	}
	return 0 // the port's own chain confirms this one; unreachable after a miss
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
