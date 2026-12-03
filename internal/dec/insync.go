package dec

// InSyncFrameSize is go-mp3's own addition, not a port of minimp3. It returns
// the size of the frame at the start of mp3 when all of these hold, and 0
// otherwise:
//
//   - the frame continues the stream the previous DecodeFrame decoded: its
//     header matches the cached header (hdrCompare), so it starts exactly where
//     the previous frame ended;
//   - the whole frame is inside mp3, and its size exceeds the 4-byte header;
//   - the fast path in DecodeFrame would reject it only because the bytes after
//     it are not a matching header (it is neither exactly len(mp3) long nor
//     followed by a header of its stream);
//   - for a free-format header, which does not carry the frame size, no header
//     of the same format starts anywhere after the frame's own header in mp3,
//     since the latched size may belong to an earlier stream with another
//     frame size.
//
// minimp3 confirms a frame by the header that follows it, so the last frame
// before an ID3v1 or APEv2 tag, padding or junk is dropped, together with the
// decoder state, and the caller skips it. A caller that gets a nonzero size
// hands DecodeFrame exactly mp3[:size]: the fast path then accepts the frame
// because it ends exactly at the end of its input (decode.go's frameSize ==
// mp3Bytes check) and decodes it with the carried reservoir, overlap and
// filterbank state, bit-identical to the same frame followed by a header.
//
// It does not modify d. It is exported only because package mp3's public
// Decoder, the one caller, is in another package (the same reason Reset is).
func (d *Decoder) InSyncFrameSize(mp3 []byte) int {
	n := len(mp3)
	if n <= hdrSize || d.header[0] != 0xff || !hdrCompare(d.header[:], mp3) {
		return 0
	}
	size := hdrFrameBytes(mp3, d.freeFormatBytes) + hdrPadding(mp3)
	if size <= hdrSize || size >= n {
		return 0 // undecodable through the fast path, already exact, or cut short
	}
	if size+hdrSize <= n && hdrCompare(mp3, mp3[size:]) {
		return 0 // the fast path confirms it as is
	}
	if hdrIsFreeFormat(mp3) {
		// A free-format header does not carry the frame size, and the latched
		// size can be stale in either direction (a following stream with a
		// larger or smaller frame size), so the next header may sit before or
		// after the stale frame end. Keep the frame only when no header of this
		// format starts anywhere after its own header; otherwise the port's
		// resync decides, as it does without this rule. A lookalike header
		// inside the frame's own payload makes the rule defer too, and the
		// frame is then dropped as minimp3 drops it.
		for j := hdrSize; j+hdrSize <= n; j++ {
			if mp3[j] == 0xff && hdrCompare(mp3, mp3[j:]) { // sync byte first: a cheap prefilter
				return 0
			}
		}
	}
	return size
}

// HeaderCached is go-mp3's own addition, not a port of minimp3. It reports
// whether d holds the header of the frame it decoded last, so its next
// DecodeFrame may take the fast path. A miss, Reset and a frame with invalid
// side information clear it.
func (d *Decoder) HeaderCached() bool { return d.header[0] == 0xff }
