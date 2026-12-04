package pcm

import "encoding/binary"

// VBRI is the Fraunhofer variable-bitrate tag. Unlike a Xing/Info tag (whose
// offset depends on the MPEG version and channel mode via the side-info size),
// a VBRI tag sits at a FIXED offset: 32 bytes after the start of the 4-byte
// frame header, i.e. at frame[36]. All multi-byte fields are big-endian.
const (
	vbriOffset   = 36 // 4-byte frame header + 32 fixed bytes
	vbriMagic    = "VBRI"
	vbriMagicLen = 4
	// vbriHeaderLen is the size of the fixed VBRI header, from the magic
	// through the frames-per-TOC-entry field, before the variable-length TOC:
	// magic(4) + version(2) + delay(2) + quality(2) + bytes(4) + frames(4) +
	// tocEntries(2) + tocScale(2) + entrySize(2) + entryFrames(2) = 26.
	vbriHeaderLen = 26
)

// vbriHeader holds the fields parsed from a Fraunhofer VBRI tag frame. Like a
// Xing/Info tag frame, a VBRI frame carries stream metadata, not audio, so its
// payload is never decoded as samples. The TOC itself is validated against the
// frame but not kept: SeekToSample lands via the frameOffsets header walk and
// nothing reads it.
type vbriHeader struct {
	version     uint16
	delay       uint16
	quality     uint16
	bytes       uint32 // total stream size in bytes
	frames      uint32 // count of audio frames
	tocEntries  uint16 // number of TOC entries
	tocScale    uint16 // scale factor applied to TOC values
	entrySize   uint16 // bytes per TOC entry
	entryFrames uint16 // frames represented by each TOC entry
}

// parseVBRI inspects a frame for a Fraunhofer VBRI tag at the fixed offset 36
// and returns its parsed header by value, so parsing allocates nothing. It
// bounds-checks every read against len(frame) and returns a zero header and
// false rather than panicking on a short frame, a wrong magic, a zero-width TOC
// entry, or a TOC that overruns the frame.
func parseVBRI(frame []byte) (vbriHeader, bool) {
	if vbriOffset+vbriHeaderLen > len(frame) {
		return vbriHeader{}, false
	}
	if string(frame[vbriOffset:vbriOffset+vbriMagicLen]) != vbriMagic {
		return vbriHeader{}, false
	}

	p := vbriOffset + vbriMagicLen
	var vh vbriHeader
	vh.version = binary.BigEndian.Uint16(frame[p:])
	p += 2
	vh.delay = binary.BigEndian.Uint16(frame[p:])
	p += 2
	vh.quality = binary.BigEndian.Uint16(frame[p:])
	p += 2
	vh.bytes = binary.BigEndian.Uint32(frame[p:])
	p += 4
	vh.frames = binary.BigEndian.Uint32(frame[p:])
	p += 4
	vh.tocEntries = binary.BigEndian.Uint16(frame[p:])
	p += 2
	vh.tocScale = binary.BigEndian.Uint16(frame[p:])
	p += 2
	vh.entrySize = binary.BigEndian.Uint16(frame[p:])
	p += 2
	vh.entryFrames = binary.BigEndian.Uint16(frame[p:])
	p += 2

	if vh.entrySize == 0 {
		return vbriHeader{}, false // a zero-width entry cannot describe a TOC
	}
	// The TOC (tocEntries entries, entrySize bytes each) must fit in the frame.
	// Compute in uint64 so the product cannot overflow int on a 32-bit build
	// (both fields are uint16, so the product can exceed math.MaxInt32).
	tocLen := uint64(vh.tocEntries) * uint64(vh.entrySize)
	if uint64(p)+tocLen > uint64(len(frame)) {
		return vbriHeader{}, false
	}
	return vh, true
}
