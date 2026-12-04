package pcm

import (
	"bufio"
	"errors"
	"io"

	"github.com/tphakala/go-mp3/internal/tag"
)

// id3HeaderSize is the fixed size of an ID3v2 tag header: "ID3", two version
// bytes, one flags byte, and a four-byte synchsafe size.
const id3HeaderSize = 10

// skipID3v2 consumes a leading ID3v2 tag from br, if present, and returns the
// number of bytes skipped. When br does not begin with an ID3v2 tag (including
// a stream too short to hold the 10-byte header), it consumes nothing and
// returns (0, nil). It only returns a non-nil error when discarding a
// well-formed tag hits an underlying read failure.
func skipID3v2(br *bufio.Reader) (int64, error) {
	hdr, err := br.Peek(id3HeaderSize)
	if err != nil {
		// Fewer than a full header is available. A short stream simply has no
		// ID3v2 tag; report that rather than surfacing the peek's io.EOF.
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return 0, nil
		}
		return 0, err
	}
	// The whole tag: header, the body its synchsafe size counts, and the footer
	// when the flags announce one.
	total, ok := tag.ID3v2Size(hdr)
	if !ok {
		return 0, nil
	}

	if _, err := br.Discard(int(total)); err != nil {
		return 0, err
	}
	return total, nil
}

// seekReaderAt reads at absolute offsets of a seekable source by seeking before
// each read. It moves the source's read position, so it is only for the length
// probe in probeEnd, which restores the position afterwards. A Decoder keeps one
// and passes a pointer to it, so the probe does not box it.
type seekReaderAt struct{ rs io.ReadSeeker }

func (s seekReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if _, err := s.rs.Seek(off, io.SeekStart); err != nil {
		return 0, err
	}
	return io.ReadFull(s.rs, p)
}
