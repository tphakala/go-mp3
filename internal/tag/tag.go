// Package tag recognizes the metadata tags MP3 files carry around their audio:
// ID3v1, ID3v2, APEv2 and Lyrics3. At reports the tag that begins a byte
// slice and TrailerStart finds where the tags at the end of a stream begin.
//
// The package is this project's own code, written from the public format
// descriptions only: id3.org "ID3v1", "id3v2.3.0", "id3v2.4.0-structure",
// "Lyrics3" and "Lyrics3v2", and hydrogenaudio "APEv2 specification", "APE
// Tags Header" and "Ape Tags Flags". No decoder or tagger source was
// consulted.
//
// Sizes are what a tag's own bytes declare, computed in int64 so no 32-bit
// field can wrap; callers decide how far to trust them.
package tag

import (
	"bytes"
	"encoding/binary"
)

// Kind identifies a recognized tag format.
type Kind uint8

// The tag formats At and TrailerStart recognize.
const (
	None    Kind = iota // not a recognized tag
	ID3v1               // "TAG", 128 bytes, at the end of a file
	ID3v2               // "ID3" header with a synchsafe size
	APEv2               // "APETAGEX" header block (At) or footer block (TrailerStart)
	Lyrics3             // "LYRICSBEGIN" ... "LYRICS200" (v2) or "LYRICSEND" (v1)
)

// ID3v1Size is the fixed size of an ID3v1 tag.
const ID3v1Size = 128

// MaxLyrics3Size is the largest Lyrics3 v2 tag its 6-digit size field allows:
// 999999 bytes from "LYRICSBEGIN" up to the size field, plus the 6 digits and
// "LYRICS200".
const MaxLyrics3Size = 999999 + 15

const (
	id3v2HeaderSize = 10
	id3v2FooterFlag = 0x10
	apeBlockSize    = 32
	apeHasHeader    = 1 << 31
	apeIsHeader     = 1 << 29
	// lyrics3v1Span bounds a Lyrics3 v1 tag up to its "LYRICSEND" marker:
	// "LYRICSBEGIN" and at most 5100 bytes of lyrics.
	lyrics3v1Span = len("LYRICSBEGIN") + 5100
	// lyricsSuffix is the length of both end markers, "LYRICS200" and
	// "LYRICSEND".
	lyricsSuffix = len("LYRICS200")
)

// Markers for bytes.Index, package-level so a search does not allocate.
var (
	apeMagic    = []byte("APETAGEX")
	lyricsBegin = []byte("LYRICSBEGIN")
	lyricsEnd   = []byte("LYRICSEND")
	lyrics200   = []byte("LYRICS200")
)

// At reports which tag, if any, begins at b[0], and its total size in bytes.
// It returns (None, 0) when b does not begin with a tag it recognizes. An
// ID3v1 tag is always 128 bytes, even when b is shorter. An APEv2 tag is
// recognized only by its header block, since a footer's size counts bytes
// before it. A Lyrics3 tag whose end is not within b, or whose v2 size field
// does not match its "LYRICS200" marker, is reported with size 0. At does not
// allocate.
func At(b []byte) (k Kind, size int64) {
	switch {
	case len(b) >= 3 && string(b[:3]) == "TAG":
		return ID3v1, ID3v1Size
	case len(b) >= id3v2HeaderSize && string(b[:3]) == "ID3":
		if b[3] < 2 || b[3] > 4 || b[4] == 0xFF {
			return None, 0
		}
		if _, ok := synchsafe(b[6:10]); !ok {
			return None, 0
		}
		size, _ := ID3v2Size(b)
		return ID3v2, size
	case len(b) >= apeBlockSize && bytes.HasPrefix(b, apeMagic):
		// The size counts the items and the footer but not the header, so a
		// tag without a footer may declare fewer than apeBlockSize bytes.
		version, size, flags := apeBlock(b)
		if version != 2000 || flags&apeIsHeader == 0 {
			return None, 0
		}
		return APEv2, apeBlockSize + int64(size)
	case bytes.HasPrefix(b, lyricsBegin):
		return Lyrics3, lyrics3Size(b)
	}
	return None, 0
}

// lyrics3Size returns the size of the Lyrics3 tag that begins b, or 0 when its
// end is not within b. The first v2 end marker whose six preceding digits give
// the offset at which they start counts; without one, a v1 end marker within
// the v1 bound counts.
func lyrics3Size(b []byte) int64 {
	// Field text may hold "LYRICS200" too, so try each one in turn. Every
	// search starts after the previous hit, so the scan stays linear.
	w := b[:min(len(b), MaxLyrics3Size)]
	for off := 0; ; {
		i := bytes.Index(w[off:], lyrics200)
		if i < 0 {
			break
		}
		i += off
		if i >= len(lyricsBegin)+6 {
			if s, ok := digits6(b[i-6 : i]); ok && s == int64(i-6) {
				return int64(i + lyricsSuffix)
			}
		}
		off = i + 1
	}
	window := lyrics3v1Span + lyricsSuffix
	if j := bytes.Index(b[:min(len(b), window)], lyricsEnd); j >= len(lyricsBegin) {
		return int64(j + lyricsSuffix)
	}
	return 0
}

// ID3v2Size returns the total size of the ID3v2 tag whose 10-byte header
// begins h: the header, the body its synchsafe size declares, and the footer
// when flag 0x10 is set. It checks only the "ID3" signature and masks each
// size byte with 0x7f, the lenient reading pcm's leading-tag skip uses. ok is
// false when h is shorter than 10 bytes or does not begin with "ID3".
func ID3v2Size(h []byte) (size int64, ok bool) {
	if len(h) < id3v2HeaderSize || string(h[:3]) != "ID3" {
		return 0, false
	}
	size = id3v2HeaderSize + (int64(h[6]&0x7f)<<21 | int64(h[7]&0x7f)<<14 | int64(h[8]&0x7f)<<7 | int64(h[9]&0x7f))
	if h[5]&id3v2FooterFlag != 0 {
		size += id3v2HeaderSize
	}
	return size, true
}

// synchsafe decodes a strict 4-byte synchsafe integer: each byte holds 7 bits
// and ok is false when any byte has its high bit set.
func synchsafe(b []byte) (v int64, ok bool) {
	for _, c := range b[:4] {
		if c >= 0x80 {
			return 0, false
		}
		v = v<<7 | int64(c)
	}
	return v, true
}

// apeBlock decodes the version, tag size and flags of a 32-byte APEv2 header
// or footer block whose "APETAGEX" signature the caller has checked.
func apeBlock(b []byte) (version, size, flags uint32) {
	return binary.LittleEndian.Uint32(b[8:]), binary.LittleEndian.Uint32(b[12:]), binary.LittleEndian.Uint32(b[20:])
}

// digits6 parses six ASCII decimal digits.
func digits6(b []byte) (v int64, ok bool) {
	for _, c := range b[:6] {
		if c < '0' || c > '9' {
			return 0, false
		}
		v = v*10 + int64(c-'0')
	}
	return v, true
}
