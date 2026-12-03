// Package tagtest builds the metadata tags internal/tag recognizes, for tests
// in any package of this module. The builders follow the same public format
// descriptions as internal/tag (id3.org for ID3v1, ID3v2 and Lyrics3,
// hydrogenaudio for APEv2). Filler bytes never contain an MPEG frame sync or a
// tag signature, so a builder's payload cannot be mistaken for audio or for
// another tag.
package tagtest

import (
	"encoding/binary"
	"fmt"
)

// Filler returns n deterministic bytes, b[i] = byte(i*7 + 1). 0xFF is always
// followed by 0x06, which is never the second byte of a frame header, and
// consecutive bytes always differ by 7, which no tag signature does.
func Filler(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i*7 + 1)
	}
	return b
}

// ID3v1 returns a 128-byte ID3v1 tag: "TAG", the title "Title", then zeros.
func ID3v1() []byte {
	b := make([]byte, 128)
	copy(b, "TAG")
	copy(b[3:], "Title")
	return b
}

// ID3v2 returns an ID3v2.4 tag with a body of body filler bytes. With footer
// set, the flags byte carries 0x10 and a "3DI" footer repeating the header
// fields follows the body, as for a tag appended at the end of a file.
func ID3v2(body int, footer bool) []byte {
	var flags byte
	if footer {
		flags = 0x10
	}
	block := func(magic string) []byte {
		return []byte{magic[0], magic[1], magic[2], 4, 0, flags,
			byte(body>>21) & 0x7f, byte(body>>14) & 0x7f, byte(body>>7) & 0x7f, byte(body) & 0x7f}
	}
	b := append(block("ID3"), Filler(body)...)
	if footer {
		b = append(b, block("3DI")...)
	}
	return b
}

// APEv2 returns an APEv2 tag with one item, key "Cover", holding value filler
// bytes, and a footer. With header set, a header block precedes the item. Both
// blocks are 32 bytes: "APETAGEX", version 2000, the tag size (item plus
// footer), the item count and the flags, all little-endian uint32, then 8 zero
// bytes. Flags bit 31 says the tag has a header and bit 29 marks the header
// block, so the header carries both and the footer bit 31 only when a header
// exists.
func APEv2(value int, header bool) []byte {
	item := binary.LittleEndian.AppendUint32(nil, uint32(value))
	item = binary.LittleEndian.AppendUint32(item, 0)
	item = append(item, "Cover\x00"...)
	item = append(item, Filler(value)...)

	block := func(flags uint32) []byte {
		b := []byte("APETAGEX")
		b = binary.LittleEndian.AppendUint32(b, 2000)
		b = binary.LittleEndian.AppendUint32(b, uint32(len(item)+32))
		b = binary.LittleEndian.AppendUint32(b, 1)
		b = binary.LittleEndian.AppendUint32(b, flags)
		return append(b, make([]byte, 8)...)
	}
	if !header {
		return append(item, block(0)...)
	}
	b := append(block(1<<31|1<<29), item...)
	return append(b, block(1<<31)...)
}

// Lyrics3v2 returns a Lyrics3 v2 tag holding lyrics filler bytes:
// "LYRICSBEGIN", an "IND" field, the lyrics in "LYR" fields of at most 99999
// bytes (each a 3-letter id, a 5-digit length and the data), the 6-digit size
// of everything from "LYRICSBEGIN" up to that size field, and "LYRICS200". It
// adds no ID3v1 tag; callers append one where the format calls for it.
func Lyrics3v2(lyrics int) []byte {
	b := []byte("LYRICSBEGIN" + "IND00002" + "10")
	data := Filler(lyrics)
	for len(data) > 0 {
		n := min(len(data), 99999)
		b = fmt.Appendf(b, "LYR%05d", n)
		b = append(b, data[:n]...)
		data = data[n:]
	}
	b = fmt.Appendf(b, "%06d", len(b))
	return append(b, "LYRICS200"...)
}

// Lyrics3v1 returns a Lyrics3 v1 tag: "LYRICSBEGIN", the lyrics
// "hello world" and "LYRICSEND".
func Lyrics3v1() []byte {
	return []byte("LYRICSBEGIN" + "hello world" + "LYRICSEND")
}
