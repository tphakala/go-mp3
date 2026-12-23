# go-mp3

Pure-Go MP3 (MPEG-1/2/2.5 Layer III) decoder and MPEG-1 Layer III encoder,
implemented without cgo. MIT licensed.

The decoder is usable today. Its port is validated bit-exactly against a
pinned minimp3 C oracle across amd64 and arm64; the public `Decoder` also
returns the last frame before trailing tags or junk once it is in sync with
the stream, which minimp3's frame loop drops. The encoder is an independent
implementation derived from ISO/IEC 11172-3 and published literature, never
from LAME, Shine, or other GPL/LGPL encoders; see PROVENANCE.md for licensing
provenance. It is a fixed-bitrate CBR encoder with a psychoacoustic model, a
bit reservoir, per-frame M/S joint stereo, and attack-driven short blocks
(block switching); quality at a given bitrate still lags a fully tuned
encoder like LAME, and further tuning is planned and measured against LAME
(see Quality measurement against LAME below). VBR is not planned.

## Decoding

`Decoder.DecodeFrame` decodes one MP3 frame at a time into interleaved
float32 PCM. Drive it in a loop, advancing by `FrameInfo.FrameBytes` after
each call:

```go
d := mp3.NewDecoder()
pcm := make([]float32, 1152*2) // up to 1152 samples/channel, interleaved

pos := 0
for pos < len(data) {
	n, info, err := d.DecodeFrame(data[pos:], pcm)
	if err != nil && !errors.Is(err, mp3.ErrUnsupported) {
		log.Fatal(err)
	}
	if n > 0 {
		// pcm[:n*info.Channels] holds this frame's samples.
	}
	if info.FrameBytes == 0 {
		break // no more data to search
	}
	pos += info.FrameBytes
}
```

A trailer after the last frame (an ID3v1 or APEv2 tag, padding, junk) is
consumed in one call that returns `n == 0` and `info.Layer == 0`, after the
last frame's samples. The `DecodeFrame` doc comment lists the exceptions.

`ErrUnsupported` marks a recognized Layer I or II frame, which this decoder
does not produce samples for; the caller can still advance past it using
`FrameBytes`. `pcm.Decoder` also wraps it when a stream changes its sample rate
after the first audio frame, unless the change follows the frames a Xing or
VBRI frame count counts, where the stream ends cleanly. See the `DecodeFrame`
doc comment for the full
breakdown of its return values.

## Encoding

`Encoder.EncodeFrame` feeds planar float32 PCM into the encoder, one
`FrameSize`-sample frame per call, and appends zero or more complete MP3
frames to the output: it holds a one-frame PCM lookahead for attack
detection and block switching, so the first call typically appends nothing,
and audio passed to call `n` comes back out no earlier than call `n+1`.
Configure a CBR bitrate (or leave it zero for the 128 kb/s default), then
drive it in a loop and drain at the end:

```go
e, err := mp3.NewEncoder(mp3.EncoderConfig{
	SampleRate: 44100,
	Channels:   2,
	Bitrate:    128000, // or leave 0 for the 128 kb/s default
})
if err != nil {
	log.Fatal(err)
}

var stream []byte
for pos := 0; pos < len(left); pos += mp3.FrameSize {
	end := min(pos+mp3.FrameSize, len(left))
	frame := [][]float32{left[pos:end], right[pos:end]}
	stream, err = e.EncodeFrame(stream, frame)
	if err != nil {
		log.Fatal(err)
	}
}
stream, err = e.EncodeFrame(stream, nil) // drain: flushes the held frame plus the final frame
if err != nil {
	log.Fatal(err)
}
```

Only the final frame of a stream may be shorter than `FrameSize` (1152
samples per channel); `EncodeFrame` zero-pads it and finalizes the stream,
so any further non-nil call returns `ErrEncoderFinalized` until `Reset`. The
nil drain call is always legal, including right after a short final frame:
it codes whichever real frame the encoder is still holding for its
lookahead (if any), then the final silence flush frame, so `N` non-nil
calls plus drain always total exactly `N+1` emitted frames.

Status: it produces valid, standard-compliant CBR MPEG-1 Layer III streams
(32/44.1/48 kHz, mono or stereo, the 14 legal CBR bitrates) with a
psychoacoustic model, a bit reservoir, per-frame M/S joint stereo, and
attack-driven short blocks, but quality at a given bitrate still lags a
fully tuned encoder like LAME; further tuning is planned and is measured
with the quality harness described below. VBR is not planned.

The raw frame encoder (`EncodeFrame`) writes no Xing/LAME header, so decoding
its output applies no gapless trim: the decoded stream carries `mp3.TotalDelay`
(1057) leading samples of algorithmic delay, measured per channel, unchanged by
the one-frame lookahead above (it shifts when frames come back from
`EncodeFrame`, not where they land in the decoded stream). `Encoder.TotalDelay()`
and `Encoder.Delay()` return `mp3.TotalDelay` and `mp3.EncoderDelay` respectively
for callers that only hold an `*Encoder`. For the interleaved output that means
discarding the first `TotalDelay * Channels` sample values (not `TotalDelay`
values) to align the decoded audio back to the original input.

The higher-level `pcm` encoder (`pcm.EncodeInterleaved` and the streaming
`pcm.NewEncoder`) writes a Xing/Info + LAME gapless tag by default, so an
encode then decode round trip through `pcm`, ffmpeg, or mpg123 is
sample-accurate with no manual delay drop: the decoded output has exactly the
input length. `EncodeInterleaved` always writes the tag; the streaming encoder
writes it when its sink is an `io.WriteSeeker` (it back-patches the leading
frame at `Close`), and leaves a plain `io.Writer` stream tagless.
`Config.OmitGaplessTag` opts out. `pcm.EncodeInterleavedContext(ctx, w, cfg, pcm)`
is the cancellable one-shot: it checks `ctx` between input frames and, with the tag
on, writes nothing to `w` once it sees cancellation (with `OmitGaplessTag` the
frames encoded so far are already on `w`, a truncated stream to discard). The
streaming encoder has no context method; write in frame-sized chunks and check
your context between `Write` calls.

## Encoder speed

Encoding cost depends on the material: of the programs below, a click train
over a tone costs the most, about 1.3 times as much as tonal audio at the same
bitrate, and noise-like audio about 1.1 times. Realtime factor
(seconds of audio encoded per second of wall time) on one core, for the first 6
seconds of each synthetic stereo program at 128 kbps and 44.1 kHz unless noted:

| Program                              | Intel NUC7 (i5-7260U) | Raspberry Pi 5 |
|--------------------------------------|-----------------------|----------------|
| tonal (a few partials)               | 461x                  | 232x           |
| tone plus low-level noise            | 409x                  | 221x           |
| transient (click train over a tone)  | 350x                  | 186x           |
| broadband noise                      | 412x                  | 222x           |
| broadband noise, 32 kbps at 48 kHz   | 401x                  | 204x           |

On ten files (three recordings, a louder copy of each, a stereo mix and three of
the synthetic programs) at 64, 96 and 128 kbps, on one core, go-mp3 encodes 4.4
to 8.4 times as fast as ffmpeg's libmp3lame at its default settings on the
i5-7260U, and 2.7 to 5.7 times as fast on the Raspberry Pi 5. LAME scores higher
on PEAQ at the same bitrate (see below).

CI runs a throughput gate (`task throughput:gate`) that fails when an encoder
change drops any of its programs below its floor, half the slowest realtime
factor that program reached on the CI runners.

## Audio quality

Quality is measured objectively, not by ear: music and recordings are encoded,
decoded, and scored against the original by two tools that weigh errors
differently.

- ViSQOL (MOS, 1-5, higher is better): predicted listening-test score; 4.5+ is
  effectively transparent.
- PEAQ (ITU-R BS.1387 ODG, 0 to -4, closer to 0 is better): audibility of
  impairment; 0 imperceptible, -1 audible but not annoying, -2 slightly
  annoying.

Snapshot (2026-12-23, LAME 3.101 beta 3 in CBR mode), mean over 10 second
excerpts with content up to 20 kHz, all at one level:

| Material                      | Bitrate  | go-mp3 ViSQOL / PEAQ | LAME ViSQOL / PEAQ |
|-------------------------------|----------|----------------------|--------------------|
| 10 stereo music tracks        | 64 kbps  | 4.02 / -3.15         | 3.72 / -2.35       |
|                               | 96 kbps  | 4.45 / -2.20         | 4.16 / -1.45       |
|                               | 128 kbps | 4.58 / -1.13         | 4.33 / -0.77       |
| 4 recordings (a soundscape,   | 64 kbps  | 4.03 / -2.04         | 3.49 / -1.75       |
| two owls, a stereo mix)       | 96 kbps  | 4.41 / -1.10         | 4.22 / -1.00       |
|                               | 128 kbps | 4.49 / -0.81         | 4.38 / -0.28       |

ViSQOL rates go-mp3 above LAME on this material. PEAQ puts it behind, on music
by about 0.8 grades at 64 and 96 kbps and 0.4 at 128 kbps, and that gap is what
the tuning works on. This is a small directional sample, not a full benchmark;
results vary with material and bitrate. The harness below runs the comparison
on any corpus, and a lame-free CI regression gate (`task quality:gate`) guards
go-mp3's own objective quality.

## Quality measurement against LAME

`task quality` (or `go run ./tools/quality`) encodes a deterministic
synthetic corpus (tones, pink noise, click trains, sweeps, bird-like chirps,
a speech-like program, and three stereo programs) through both this encoder
and a LAME reference (the `lame` binary, or ffmpeg's libmp3lame) at the same CBR bitrates, decodes both through this
project's `pcm` decoder, aligns them by normalized cross-correlation, and
writes
`tools/quality/out/report.md` plus a JSON twin. LAME is used strictly as a
black-box binary, driven either directly or through ffmpeg (see
PROVENANCE.md). The Go-native metrics are SNR,
band-limited SNR (bins at or below 16 kHz, so LAME's bitrate-dependent
lowpass is not counted as noise there), segmental SNR, log-spectral
distance, a pre-echo measure around detected attacks, and effective
bandwidth. Beside raw SNR, the report gives each encoder's least-squares
gain against the input and the SNR after removing it, because LAME's decode
sits about 5% below the input level at 64 to 160 kbps, which alone caps its
raw SNR near 26 dB; the drop is smaller at 192 and 224 kbps and gone from
256 kbps. The regression gate uses raw SNR.

When `visqol` (Google ViSQOL v3) and `peaq-odg` (a GstPEAQ front
end) are on PATH, ViSQOL MOS-LQO and PEAQ ODG columns are added; both are
optional, and both score at 48 kHz, so `ffmpeg` must also be on PATH for any
grid that is not already 48 kHz (the default is 44.1 kHz); without it those
two columns stay `n/a`. Both score only the content up to 20 kHz, about the
limit of hearing, at a normalized level (the reference peaks at -6 dBFS, or
lower where the decode would pass full scale); `-band` sets another limit in
Hz, and `-band 0` scores the full band. A reference encoder is required: `-reference auto`
(the default) uses `lame` when found and otherwise ffmpeg's libmp3lame, and
`-reference lame` or `-reference ffmpeg` forces one producer and fails if it
is missing. The report's "Reference encoder" line names which one produced the
run. The two producers use different CLI defaults, so their columns are not
interchangeable. Both encode at the case's sample rate (the `lame` binary is
passed `--resample`, since on its own it can lower the rate at low bitrates),
and a case fails when either stream decodes at another rate.

Flags reach the tool after `--` when going through task (`task quality --
-bitrates 128`), or directly with `go run`. `-corpus DIR` adds your own WAV
files, each measured only at its own sample rate, so include that rate in
`-rates` or the run stops with an error. `-bitrates`, `-rates` and `-programs` shape
the grid, `-seconds` sets the program length, `-keep` retains the
intermediate MP3 and WAV files under the work directory, `-reference` picks the
reference encoder, `-lame`, `-visqol` and `-peaq` take explicit binary paths,
and `-out` and `-json` redirect the two reports. To compare both producers,
run twice (`-reference lame` and `-reference ffmpeg`) with distinct `-out` and
`-json` paths. The default grid is the 11 synthetic programs at 44.1 kHz and
128/192/256/320 kbps, 6 seconds each. `task quality:smoke` runs the same
end-to-end check CI runs.

`-score-cache DIR` reuses ViSQOL and PEAQ scores across runs. A hit needs
the same scorer executable (by content digest and `--version` line), arguments
and 48 kHz WAV contents, and only finite scores are stored. A wrapper script is
identified by its own contents, so clear the cache after rebuilding the tool it
calls. Encoding, decoding, alignment, resampling to 48 kHz and the Go-native
metrics run on every case. The Markdown header counts cache hits when the flag is
set.

## Streaming decoder (package pcm)

The `pcm` package wraps the frame API above into a plain `io.Reader`: give
it an MP3 stream and read interleaved PCM back, without driving the
frame-by-frame loop yourself. It skips a leading ID3v2 tag, recognizes a
Xing/Info/VBRI tag frame and a LAME gapless extension as written by LAME,
ffmpeg or this package's encoder (excluding the tag frame from the output and
trimming the encoder delay plus the standard 529-sample decoder delay at the
head, and the padding less that same 529 at the tail, the same window ffmpeg
and mpg123 apply, so the output lines up sample for sample with the encoder's
input), recovers from mid-stream garbage, and decodes the last frame before a
trailing tag or junk (the package documentation lists the limits).

```go
import mp3pcm "github.com/tphakala/go-mp3/pcm"

d, err := mp3pcm.NewDecoder(r) // r is an io.Reader
if err != nil {
	log.Fatal(err)
}
fmt.Println(d.Info().SampleRate, d.Info().Channels, d.Info().Duration())

pcm, err := io.ReadAll(d) // interleaved little-endian S16 by default
// or: n, err := d.WriteTo(w)
```

Pass `mp3pcm.WithF32()` to `NewDecoder` for native interleaved little-endian
float32 output instead of the default 16-bit PCM. When the source is an
`io.Seeker`, `d.SeekToSample(n)` positions the decoder so the next `Read`
starts at per-channel sample `n` in the gapless-trimmed timeline.

`Info` holds the first audio frame's sample rate and channel count, and every
later frame is played in that layout. A frame with the other channel count is
converted: a mono frame in a stereo stream goes to both channels, and a stereo
frame in a mono stream becomes (L+R)*0.5. A frame of another sample rate ends
`Read` with an error that wraps `mp3.ErrUnsupported`, once every sample before
it is out (a stream with a frame count ends cleanly instead when the frame
follows the counted frames), and `SeekToSample` treats it as the end of the
stream.

The decoder is usable today. The encoder is a usable CBR encoder with a
psychoacoustic model, bit reservoir, M/S joint stereo, and short blocks,
though quality still lags a fully tuned encoder like LAME; see the Encoding
and Quality measurement sections above.
