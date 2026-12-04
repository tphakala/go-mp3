package tag

import (
	"bytes"
	"io"
)

// maxTrailerTags bounds how many tags TrailerStart peels off one stream.
const maxTrailerTags = 8

// TrailerScratchSize is the scratch length that lets TrailerStart run without
// allocating: the largest read it makes, the Lyrics3 v1 search.
const TrailerScratchSize = lyrics3v1Span

// TrailerStart returns the offset at which the tags at the end of a stream
// begin, given r over the stream and end, the stream's length; it returns end
// when there are none. It returns end when end <= lo, and otherwise never an
// offset at or below lo.
//
// It peels one tag at a time off the end, at most 8: an ID3v1 tag, an APEv2
// tag by its footer, a Lyrics3 v2 or v1 tag, or an ID3v2 tag appended with a
// "3DI" footer. Each pass tries every format, so the tags may come in any
// order. A tag is peeled only when its start lies above lo, which is checked
// before anything is read there, so a corrupt size can never send a read to a
// negative or low offset. A read error or a short read counts as no match and
// ends the walk at what was already peeled. Each tag's declared size is
// trusted, except where the start it implies can be checked against a header
// or begin marker: an APEv2 header, "LYRICSBEGIN" and the "ID3" header of an
// appended tag must be found there.
//
// scratch serves every read. One shorter than TrailerScratchSize is replaced by
// a new buffer, so a caller that probes many streams passes the same buffer
// each time and TrailerStart does not allocate.
func TrailerStart(r io.ReaderAt, lo, end int64, scratch []byte) int64 {
	if len(scratch) < TrailerScratchSize {
		scratch = make([]byte, TrailerScratchSize)
	}
	tr := &trailerReader{r: r, buf: scratch}
	for range maxTrailerTags {
		start, ok := tr.peel(lo, end)
		if !ok {
			break
		}
		end = start
	}
	return end
}

// trailerReader reads the end of a stream through one reused buffer.
type trailerReader struct {
	r   io.ReaderAt
	buf []byte
}

// read returns the n bytes at off, or nil when they cannot all be read. The
// slice is valid until the next call.
func (t *trailerReader) read(off int64, n int) []byte {
	b := t.buf[:n]
	if got, _ := t.r.ReadAt(b, off); got != n {
		return nil
	}
	return b
}

// hasPrefixAt reports whether the bytes at off begin with p.
func (t *trailerReader) hasPrefixAt(off int64, p []byte) bool {
	b := t.read(off, len(p))
	return b != nil && bytes.Equal(b, p)
}

// peel returns the start of the tag that ends at end, trying each format in
// turn. ID3v1 goes last: the 3-byte "TAG" it starts with also occurs inside
// other tags, for example at end-128 of every 131-byte APEv2 tag, since
// "APETAGEX" contains it, while each other format is confirmed by a longer
// end marker or by the header its size points to.
func (t *trailerReader) peel(lo, end int64) (int64, bool) {
	if start, ok := t.apev2(lo, end); ok {
		return start, true
	}
	if start, ok := t.lyrics3v2(lo, end); ok {
		return start, true
	}
	if start, ok := t.id3v2(lo, end); ok {
		return start, true
	}
	if start, ok := t.lyrics3v1(lo, end); ok {
		return start, true
	}
	return t.id3v1(lo, end)
}

// id3v1 matches "TAG" at end-128.
func (t *trailerReader) id3v1(lo, end int64) (int64, bool) {
	start := end - ID3v1Size
	return start, start > lo && t.hasPrefixAt(start, []byte("TAG"))
}

// apev2 matches an APEv2 footer: version 1000 or 2000, a size counting the
// items and the footer, bit 29 clear. With bit 31 set a header precedes the
// items and must be found.
func (t *trailerReader) apev2(lo, end int64) (int64, bool) {
	foot := end - apeBlockSize
	if foot <= lo {
		return 0, false
	}
	b := t.read(foot, apeBlockSize)
	if b == nil || !bytes.HasPrefix(b, apeMagic) {
		return 0, false
	}
	version, size, flags := apeBlock(b)
	if (version != 1000 && version != 2000) || size < apeBlockSize || flags&apeIsHeader != 0 {
		return 0, false
	}
	start := end - int64(size)
	if flags&apeHasHeader == 0 {
		return start, start > lo
	}
	start -= apeBlockSize
	return start, start > lo && t.hasPrefixAt(start, apeMagic)
}

// lyrics3v2 matches six digits giving the size of the tag up to them, then
// "LYRICS200", with "LYRICSBEGIN" where the size points.
func (t *trailerReader) lyrics3v2(lo, end int64) (int64, bool) {
	foot := end - 6 - int64(lyricsSuffix)
	if foot <= lo {
		return 0, false
	}
	b := t.read(foot, 6+lyricsSuffix)
	if b == nil || !bytes.Equal(b[6:], lyrics200) {
		return 0, false
	}
	s, ok := digits6(b)
	start := foot - s
	return start, ok && start > lo && t.hasPrefixAt(start, lyricsBegin)
}

// lyrics3v1 matches "LYRICSEND" with the tag starting at the first
// "LYRICSBEGIN" in the at most 11+5100 bytes before it, the span At accepts.
func (t *trailerReader) lyrics3v1(lo, end int64) (int64, bool) {
	foot := end - int64(lyricsSuffix)
	if foot <= lo || !t.hasPrefixAt(foot, lyricsEnd) {
		return 0, false
	}
	// w >= 0 since foot > lo. A window too short for the marker, or one that
	// cannot be read (nil), finds no index.
	w := min(int64(lyrics3v1Span), foot-(lo+1))
	i := bytes.Index(t.read(foot-w, int(w)), lyricsBegin)
	return foot - w + int64(i), i >= 0
}

// id3v2 matches an appended ID3v2 tag: a "3DI" footer, version 4, repeating
// the header's synchsafe body size, with "ID3" where the size points.
func (t *trailerReader) id3v2(lo, end int64) (int64, bool) {
	if end-2*id3v2HeaderSize <= lo {
		return 0, false
	}
	b := t.read(end-id3v2HeaderSize, id3v2HeaderSize)
	if b == nil || string(b[:3]) != "3DI" || b[3] != 4 || b[4] == 0xFF {
		return 0, false
	}
	s, ok := synchsafe(b[6:10])
	start := end - 2*id3v2HeaderSize - s
	return start, ok && start > lo && t.hasPrefixAt(start, []byte("ID3"))
}
