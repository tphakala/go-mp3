// Package pcm is the high-level streaming PCM API for go-mp3: an MP3 stream
// (an io.Reader) in, interleaved little-endian PCM out through io.Reader and
// io.WriterTo. It wraps the frame-at-a-time mp3.Decoder with the buffering,
// ID3v2 skipping and format conversion a consumer that just wants samples
// would otherwise have to write by hand.
//
// It is shaped like the sibling pcm packages in go-flac, go-aac and go-wav so
// a consumer can switch codecs with the same call shape. The package name
// deliberately collides with those; import it with an alias:
//
//	import mp3pcm "github.com/tphakala/go-mp3/pcm"
//
// # Decoding
//
// NewDecoder reads far enough to establish the stream configuration, skipping a
// leading ID3v2 tag and syncing to the first audio frame (up to about 1 MiB of
// leading junk is skipped), and returns a Decoder whose Info is populated:
//
//	d, err := mp3pcm.NewDecoder(r)
//	if err != nil {
//	    // no decodable MP3 frame
//	}
//	pcm, err := io.ReadAll(d) // or io.Copy(w, d) via WriteTo
//
// Read accepts any buffer size, including ones that do not align to a whole
// sample; leftover bytes resume on the next call. The default output is
// interleaved little-endian signed 16-bit PCM (2 bytes per sample), matching
// go-aac and go-wav.
//
// Trailing metadata or junk after the last frame (an ID3v1, APEv2 or Lyrics3
// tag, padding) ends the stream after the last frame's audio unless one of the
// exceptions mp3.Decoder.DecodeFrame lists applies (a short stream its
// cold-start rule cannot confirm, for example frames after junk that end in
// padding). Short streams of one sample rate back to back decode one after
// another, as the frame API decodes them; the Xing/Info and LAME tags are read
// from the first stream only. When a frame of the same sample rate begins right
// where the first stream's counted frames end, the later streams play too, with
// the first stream's head trim and no tail trim, and a later stream's tag frame
// is decoded as audio, as ffmpeg and mpg123 play them; a stream of another
// sample rate there, or a tag or junk between the streams, ends the output at the
// first stream's gapless end. Every frame is played in the layout of the first
// audio frame (Info). A frame with another channel count is converted to it: a
// mono frame in a stereo stream goes to both channels, and a stereo frame in a
// mono stream becomes (L+R)*0.5, computed in float32 before any S16 conversion.
// A frame of another sample rate cannot be converted: without a frame count, or
// inside the counted frames, Read returns every earlier sample and then an error
// wrapping mp3.ErrUnsupported that names both rates, and returns it again on
// every later call. After the counted frames it is a clean end. SeekToSample
// treats such a frame as the end of the stream: a seek to or past it lands
// there, with a clean end after it, and a seek before it reads on to where Read
// ends. A run of frames of another sample rate none of which decodes to
// samples (a lone frame that relies on the bit reservoir, for one) is dropped
// by Read, which plays on, while the seek walk still ends there. A short stream that follows junk, or a tag larger
// than the 16 KiB window that does not begin where the next frame was
// expected, is found only by the cold-start rule's search step, which runs
// only when no stream the decoder confirms by itself follows in the window, and
// then supplies one stream until the decoder again finds a stream by its own
// search or is Reset, so such a stream may be skipped without an error (see
// mp3.Decoder.DecodeFrame). On a seekable source whose length can be measured,
// the tags recognized at the end of the stream (ID3v1,
// APEv2 with or without a header, Lyrics3, an ID3v2 tag with a footer, up to 8
// in any order) end the stream cleanly when the audio stops where they begin,
// whatever their size: no more of them is searched for frames than the search
// window that reached them (up to 16 KiB), and no more of them is read than the
// decoder's read-ahead buffer and the length probe looked at. The trailing tags
// are found when the decoder is created or Reset, so frames appended behind
// them later may not be decoded. On any source, a tag that begins where the
// next frame was expected (an ID3v1 or ID3v2 tag, an APEv2 tag with a header, a
// Lyrics3 tag), or right after a single frame there that the decoder does not
// accept, and each further such tag that begins where the previous one ends,
// raises the resync budget by the size it declares (for a Lyrics3 tag
// whose end is not yet in view, the largest size its format allows, and no
// further tag is followed); their bytes are still searched for frames, so a
// stream that continues after a tag decodes as before, and the decode restarts
// exactly at the end such a tag declares unless the search found a frame
// before it. Other trailing bytes are searched like mid-stream garbage, and
// more than the resync budget (about 128 KiB) of them ends in
// mp3.ErrCorruptStream after the audio: junk between the last frame and a tag
// counts together with the tag, and so does an APEv2 tag without a header on a
// source that cannot seek. A stream with a LAME gapless
// tag and a frame count ends at its last playable sample, unless a frame of
// the stream follows the counted frames (see above): what follows is not
// searched or decoded, and no more of it is read than the decoder's buffer had
// already read ahead and, on a seekable source, the length probe looked at;
// the check for a following frame reads the headers of the counted frames
// still ahead and of the frame after them, and the rest of that frame only
// when it has the stream's sample rate.
//
// Frames at the start of a stream that decode to no samples, as in a stream cut
// from a longer one where the first frames rely on the bit reservoir, emit
// nothing, as minimp3 and the ISO reference decoder do (ffmpeg and mpg123 emit
// silence for them).
//
// Pass WithF32 to NewDecoder (or to the DecodeInterleaved one-shots) to emit
// interleaved little-endian float32 (4 bytes per sample) instead.
//
// # Gapless trim
//
// A stream carrying a LAME gapless tag (as LAME writes it, as ffmpeg writes it
// with a Lavc or Lavf encoder string, and as this package's encoder writes it)
// is trimmed to its playable extent, so the decoded output lines up sample for
// sample with what went into the encoder. The window is the one ffmpeg and
// mpg123 apply, not the tag's own two fields: the head trim is the tag's
// encoder delay PLUS the standard 529-sample Layer III synthesis delay, and
// the tail trim is the tag's padding LESS that same 529, floored at zero.
// Info reports the raw tag fields in EncoderDelay and EncoderPadding, so those
// two do not describe the applied window on their own. Info.TotalSamples is the
// playable count. Taken from a Xing or VBRI frame count it equals the number of
// samples per channel Read emits, unless the stream runs on past the counted
// frames (clips joined back to back), when it stays the first clip's count, or
// holds fewer frames than it counts, when it is an upper bound, or has junk
// inside it, when it exceeds what Read emits by the frames the junk destroyed
// and the frames right after it that lost their bit reservoir;
// without one it is estimated from the audio byte length on a seekable source,
// and it is 0 when the length cannot be measured. The estimate counts frames by dividing the bytes from the first
// frame to the tags recognized at the end of the stream (leading junk excluded)
// by the nominal frame size of the first frame's bitrate (the first frame's own
// size for a free-format stream), which is exact for a CBR stream with the
// usual padding, and then leaves out the leading frames that decode to no
// samples and the LAME head trim, as Read does. It stays an estimate: bytes
// after the audio that are not a tag count as audio, and a VBR stream without a
// frame count is only approximated. SeekToSample does not rely on it.
//
// # Encoding
//
// NewEncoder wraps the root mp3.Encoder as an io.WriteCloser that consumes
// interleaved little-endian signed 16-bit PCM and writes a CBR MP3 stream:
//
//	e, err := mp3pcm.NewEncoder(w, mp3pcm.Config{
//	    SampleRate: 44100,
//	    Channels:   2,
//	    Bitrate:    128000, // zero selects the 128 kb/s default
//	})
//	// e.Write(interleavedS16); e.Close()
//
// Write accepts any chunk size, buffering across calls; Close flushes the final
// partial frame and drains the encoder's one-frame lookahead. EncodeInterleaved
// is the one-shot form for a caller that already holds the whole buffer, and
// EncodeInterleavedContext is the same with cancellation: it checks the context
// between input frames and, on the default tagged path, writes nothing to the
// sink once it sees cancellation.
//
// By default the encoder writes a leading Xing/Info + LAME gapless tag carrying
// the encoder delay and padding, so decoding an encoded stream (with this
// package, ffmpeg, or mpg123) is sample-accurate: the decoded output has exactly
// the input length, with the algorithmic delay and final padding trimmed.
// EncodeInterleaved always writes the tag, since it holds the whole input. The
// streaming NewEncoder writes it only when the sink is an io.WriteSeeker, since
// the leading frame's counts are known only at Close and are back-patched then;
// with a plain io.Writer the stream is tagless and its decode carries
// mp3.TotalDelay leading samples the caller must drop itself. Config.OmitGaplessTag
// forces a tagless stream in either case.
//
// # Reuse
//
// Decoder.Reset rebinds an existing Decoder to a new source, reusing its
// internal buffers and the wrapped mp3.Decoder, so a caller decoding many
// clips can pool decoders.
package pcm
