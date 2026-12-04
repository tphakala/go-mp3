package pcm

// convertChannels converts the n per-channel samples the frame decoder left in
// sampleBuf from from channels to the stream's channel count (Info.Channels),
// in place, so frames of a stream that switches between mono and stereo come
// out in the layout of the first audio frame. A mono frame in a stereo stream
// goes to both channels, which is exact. A stereo frame in a mono stream becomes
// (L+R)*0.5, the sum rounded to float32 first and then halved, so no product
// feeds an addition and the result cannot depend on whether the compiler fuses
// multiply-adds. A frame that already has the stream's channel count is left
// alone. sampleBuf holds maxSamplesPerFrame samples of maxChannels channels, so
// the doubled mono frame fits.
func (d *Decoder) convertChannels(n, from int) {
	buf := d.sampleBuf
	switch {
	case from == 1 && d.info.Channels == 2:
		// Backwards, so a sample is read before its slot is overwritten.
		for i := n - 1; i >= 0; i-- {
			s := buf[i]
			buf[2*i], buf[2*i+1] = s, s
		}
	case from == 2 && d.info.Channels == 1:
		for i := range n {
			buf[i] = (buf[2*i] + buf[2*i+1]) * 0.5
		}
	}
}
