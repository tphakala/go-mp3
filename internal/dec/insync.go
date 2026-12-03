package dec

// InSyncFrameSize is go-mp3's own addition, not a port of minimp3. It returns
// the size of the frame at the start of mp3 whenever the fast path in
// DecodeFrame decodes that frame with the carried state when handed exactly
// mp3[:size], and 0 otherwise. That holds when the frame continues the stream
// the previous DecodeFrame decoded (its header matches the cached header,
// hdrCompare, so it starts exactly where the previous frame ended), its size
// exceeds the 4-byte header, the whole frame is inside mp3, and either:
//
//   - the fast path takes it as is: it fills mp3, or a header of its stream
//     follows it (decode.go's frameSize checks); or
//   - the fast path would reject it only because the bytes after it are not a
//     header of its stream (the in-sync rule). For a free-format header, which
//     does not carry the frame size, this needs no header of the same format
//     to start anywhere after the frame's own header in mp3, since the latched
//     size may belong to an earlier stream with another frame size.
//
// minimp3 confirms a frame by the header that follows it, so the last frame
// before an ID3v1 or APEv2 tag, padding or junk is dropped, together with the
// decoder state, and the caller skips it. A caller that gets a nonzero size
// hands DecodeFrame exactly mp3[:size]: the fast path then accepts the frame
// because it ends exactly at the end of its input (decode.go's frameSize ==
// mp3Bytes check) and decodes it with the carried reservoir, overlap and
// filterbank state, bit-identical to the same frame followed by a header. A 0
// means neither applies, which is when the cold-start rule's lead step
// (ColdStartLead) may look at mp3.
//
// It does not modify d. It is exported only because package mp3's public
// Decoder, the one caller, is in another package (the same reason Reset is).
func (d *Decoder) InSyncFrameSize(mp3 []byte) int {
	n := len(mp3)
	if n <= hdrSize || d.header[0] != 0xff || !hdrCompare(d.header[:], mp3) {
		return 0
	}
	size := hdrFrameBytes(mp3, d.freeFormatBytes) + hdrPadding(mp3)
	if size <= hdrSize || size > n {
		return 0 // undecodable through the fast path, or cut short
	}
	if size == n || (size+hdrSize <= n && hdrCompare(mp3, mp3[size:])) {
		return size // the fast path confirms it as is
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
