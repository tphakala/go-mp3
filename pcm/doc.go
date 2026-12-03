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
// leading ID3v2 tag and syncing to the first audio frame, and returns a
// Decoder whose Info is populated:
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
// padding). Short streams back to back decode one after another, as the frame
// API decodes them; the Xing/Info and LAME tags are read from the first stream
// only, so a gapless tag there ends the output at the end of that stream, and a
// later stream's tag frame is decoded as audio. A short stream that follows
// junk, or a tag larger than the decoder's 16 KiB search window, is found only
// by the cold-start rule's search step, which runs only when no stream the
// decoder confirms by itself follows in the window, and then supplies one
// stream until the decoder again finds a stream by its own search or is Reset,
// so such a stream may be skipped without an error (see
// mp3.Decoder.DecodeFrame). A tag that begins where the next
// frame was expected (an ID3v1 or ID3v2 tag, an APEv2 tag with a header, a
// Lyrics3 tag) raises the resync budget by the size it declares (for a Lyrics3
// tag whose end is not yet in view, the largest size its format allows), so a
// trailer made of such a tag ends the stream cleanly; its bytes are still
// searched for frames, so a stream that continues after the tag decodes as
// before. Other trailing bytes (junk, padding, an APEv2 tag without a header)
// are searched like mid-stream garbage, and more than the resync budget (about
// 128 KiB) of them ends in mp3.ErrCorruptStream after the audio. A stream with
// a LAME gapless tag and a frame count ends at its last playable sample: what
// follows is not searched or decoded, and no more of it is read than the
// decoder's buffer had already read ahead.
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
// two do not describe the applied window on their own. Info.TotalSamples is
// the playable count. Taken from a Xing or VBRI frame count it equals the
// number of samples per channel Read emits; without one it is estimated from
// the audio byte length on a seekable source, and it is 0 when the length
// cannot be measured. The estimate divides the audio bytes, less the trailing
// tags recognized from the end of the stream (ID3v1, APEv2, Lyrics3, an ID3v2
// tag with a footer), by the size of the first audio frame, so it is
// approximate: frames of one bitrate can differ by a padding byte (at 44.1 kHz
// many do), which makes the error grow with the stream's length, and other
// bytes after the audio count as audio.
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
