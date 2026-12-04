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
	Bitrate:    128000,        // or leave 0 for the 128 kb/s default
	Coder:      mp3.CoderFast, // or mp3.CoderExhaustive, or leave 0 for mp3.DefaultCoder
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

`EncoderConfig.Coder` (and `pcm.Config.Coder`) selects the rate-control search.
`mp3.CoderExhaustive` is the search every release up to v0.4.0 used.
`mp3.CoderFast` raises a batch of the worst bands per iteration, stops once the
loop has stopped improving, and re-offers a frame's spare bits in at most two
attempts; it produces different bytes, and the Coders part of
[Encoder speed](#encoder-speed) below has its measured speed and quality
against `CoderExhaustive`. A zero `Coder` selects `mp3.DefaultCoder`, which is
`mp3.CoderFast` and is allowed to change between releases, so name a coder to
keep a particular search: `mp3.CoderExhaustive` keeps the bytes of v0.4.0.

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

Encoding cost depends on the material: tonal and sparse audio is cheap, dense
broadband audio costs the most because the rate loop has to search harder.
Realtime factor (seconds of audio encoded per second of wall time) on one core,
for 6 second synthetic stereo programs at
128 kbps and 44.1 kHz unless noted:

| Program                              | Intel NUC7 (i5-7260U) | Raspberry Pi 5 |
|--------------------------------------|-----------------------|----------------|
| tonal (a few partials)               | 25.7x                 | 16.8x          |
| tone plus low-level noise            | 2.4x                  | 1.5x           |
| transient (click train over a tone)  | 6.7x                  | 4.3x           |
| broadband noise                      | 1.7x                  | 1.1x           |
| broadband noise, 32 kbps at 48 kHz   | 3.0x                  | 2.0x           |

Broadband noise is close to the worst case for this encoder. CI runs a
throughput gate (`task throughput:gate`) that fails when an encoder change drops
any of its programs below a realtime floor, so a slowdown cannot land unnoticed.

### Coders

The table above is for `CoderExhaustive`, the only coder when it was measured; the default coder is now `CoderFast`. `CoderFast` searches less. It raises a batch of the worst bands per iteration instead of one, stops 16 iterations after its last improvement, and re-offers a frame's spare bits in at most two attempts where `CoderExhaustive` caps them at 64 calls. The gain depends on the material: audio that the rate loop settles in one or two passes (quiet or sparse recordings, tonal audio) costs about the same under both coders, and the gap opens on loud and dense audio.

The speed figures below are instructions retired (in billions, from macOS `/usr/bin/time -l`) by the encode alone, on an Apple silicon arm64 laptop, for the first 30 seconds of each recording from a local corpus (loud and quiet mono recordings, stereo music and a stereo mix): a full run minus a run that only reads the WAV file. Instruction counts repeat to well under 1%, where CPU time on a shared host varies by tens of percent between identical builds, so CPU time is not used here. The last column is each coder's count divided by that of ffmpeg's libmp3lame on the same input (120 seconds of looped input minus a start-up run, scaled to 30 seconds; it includes ffmpeg reading the WAV file). The Intel NUC7 and the Raspberry Pi 5 are not measured for `CoderFast`.

| input | kbps | CoderExhaustive Ginstr | CoderFast Ginstr | speedup | instructions vs libmp3lame: exhaustive / fast |
|---|---|---|---|---|---|
| loud_soundscape | 64 | 22.601 | 8.173 | 2.77x | 12.9x / 4.7x |
| loud_soundscape | 80 | 20.357 | 7.894 | 2.58x | 13.4x / 5.2x |
| loud_soundscape | 96 | 5.727 | 3.576 | 1.60x | 3.6x / 2.3x |
| loud_bn_chloris_chloris | 64 | 10.335 | 5.314 | 1.95x | 5.6x / 2.9x |
| loud_bn_chloris_chloris | 80 | 8.761 | 5.453 | 1.61x | 5.2x / 3.2x |
| loud_bn_parus_major | 64 | 15.631 | 6.424 | 2.43x | 9.7x / 4.0x |
| loud_bn_parus_major | 80 | 13.534 | 5.883 | 2.30x | 8.8x / 3.8x |
| mix_stereo | 96 | 27.000 | 9.047 | 2.98x | 6.9x / 2.3x |
| mix_stereo | 128 | 12.244 | 7.153 | 1.71x | 3.9x / 2.3x |
| st_blue_moon_beach | 96 | 32.043 | 11.226 | 2.85x | 8.7x / 3.0x |
| st_blue_moon_beach | 128 | 29.643 | 10.310 | 2.88x | 8.5x / 3.0x |
| st_eroica_scherzo | 96 | 14.042 | 8.872 | 1.58x | 3.9x / 2.4x |
| st_eroica_scherzo | 128 | 11.008 | 8.108 | 1.36x | 2.6x / 1.9x |
| st_goldberg_var1 | 96 | 12.311 | 8.608 | 1.43x | 3.6x / 2.5x |
| st_goldberg_var1 | 128 | 9.732 | 7.652 | 1.27x | 2.5x / 1.9x |
| soundscape | 96 | 1.883 | 1.885 | 1.00x | 1.2x / 1.2x |
| soundscape | 128 | 1.872 | 1.874 | 1.00x | 1.1x / 1.1x |
| bn_parus_major | 96 | 1.736 | 1.735 | 1.00x | 1.1x / 1.1x |
| bn_parus_major | 128 | 1.799 | 1.796 | 1.00x | 1.0x / 1.0x |

`CoderFast` is not faster on the quiet mono recordings measured at 96 and 128 kbps (1.00x), and gains 1.3x to 1.6x on the stereo piano and orchestra recordings.

Quality is the log-spectral distance (LSD, lower is better), SNR and segmental SNR of the decoded stream against the source, from `tools/quality` (the synthetic programs are 6 seconds long, recordings are measured whole). The table gives `CoderFast` minus `CoderExhaustive` over 138 cases: the synthetic programs at 44.1 and 48 kHz, 14 loud 48 kHz recordings, and four stereo recordings. A negative LSD change is better. Pre-echo event counts are the same in all 138 cases.

| material | kbps | cases | mean LSD change (dB) | worst LSD change (dB) | mean SNR change (dB) | mean segmental SNR change (dB) |
|---|---|---|---|---|---|---|
| synthetic programs, 44.1 and 48 kHz | 64 | 22 | -0.13 | +0.25 | +0.09 | +0.01 |
| synthetic programs, 44.1 and 48 kHz | 96 | 22 | -0.27 | +0.14 | +0.35 | +0.08 |
| synthetic programs, 44.1 and 48 kHz | 128 | 22 | -0.08 | +0.24 | -0.09 | -0.01 |
| synthetic programs, 44.1 and 48 kHz | 192 | 22 | +0.09 | +0.47 | -0.45 | -0.48 |
| loud 48 kHz recordings | 64 | 14 | -0.55 | -0.13 | +0.37 | +0.74 |
| loud 48 kHz recordings | 80 | 14 | +0.07 | +0.31 | -0.10 | +0.24 |
| loud 48 kHz recordings | 96 | 14 | -0.07 | +0.82 | +0.00 | +0.04 |
| stereo music and mix | 96 | 4 | -0.69 | -0.20 | +0.98 | +0.99 |
| stereo music and mix | 128 | 4 | +0.14 | +0.59 | +0.52 | +0.64 |

`CoderFast` is within +0.23 dB LSD of `CoderExhaustive` in 126 of the 138 cases and has the lower LSD in 63 of them. The worst case is one loud recording (`loud_bn_cyanistes_caeruleus`) at 96 kbps, +0.82 dB LSD. The cap on re-offers costs most on transients at high bitrate: at 192 kbps the transient and wide-stereo programs have up to 0.47 dB more LSD (the click train at 48 kHz drops from 27.1 to 24.1 dB SNR), and the mean SNR change over the 22 synthetic cases at 192 kbps is -0.45 dB. `CoderFast` also leaves more granule-channels over their masking threshold than `CoderExhaustive` on loud and dense input, as the table below shows (first 30 seconds of each recording, counting a granule-channel when any band's noise ends above its masking threshold after the frame's re-offers). The perceptual scores follow that table.

| input | kbps | granule-channels over their masking threshold, `CoderExhaustive` / `CoderFast` |
|---|---|---|
| loud_soundscape | 64 | 46.04% / 50.96% |
| loud_soundscape | 80 | 33.49% / 47.88% |
| loud_soundscape | 96 | 2.04% / 2.76% |
| loud_bn_chloris_chloris | 64 | 45.88% / 48.60% |
| loud_bn_chloris_chloris | 80 | 32.61% / 40.41% |
| loud_bn_parus_major | 64 | 31.73% / 43.65% |
| loud_bn_parus_major | 80 | 20.70% / 35.89% |
| mix_stereo | 96 | 40.85% / 48.00% |
| mix_stereo | 128 | 4.82% / 11.05% |
| st_blue_moon_beach | 96 | 73.22% / 74.37% |
| st_blue_moon_beach | 128 | 71.30% / 74.37% |
| st_eroica_scherzo | 96 | 71.74% / 73.02% |
| st_eroica_scherzo | 128 | 57.43% / 62.63% |
| st_goldberg_var1 | 96 | 68.47% / 69.60% |
| st_goldberg_var1 | 128 | 58.31% / 61.91% |

ViSQOL (MOS-LQO, 1 to 5) and PEAQ (ODG, 0 to -4), both higher is better, scored against the source on an amd64 Linux host, with LAME 3.101 beta 3 at the same bitrate for scale. The material is 14 quiet mono field recordings, the 14 loud mono recordings, the four stereo recordings (all measured whole) and the 11 synthetic programs at 48 kHz. Each cell is a mean; the PEAQ means count only the cases where PEAQ gave a score for all three encoders, which the last column counts.

| material | kbps | cases | ViSQOL: `CoderExhaustive` / `CoderFast` / LAME | PEAQ: `CoderExhaustive` / `CoderFast` / LAME | PEAQ cases |
|---|---|---|---|---|---|
| quiet mono recordings | 64 | 14 | 3.51 / 3.52 / 3.60 | -2.75 / -2.77 / -1.00 | 14 |
| quiet mono recordings | 96 | 14 | 4.20 / 4.20 / 3.99 | -1.22 / -1.22 / -0.10 | 14 |
| quiet mono recordings | 128 | 14 | 4.47 / 4.47 / 4.20 | -0.76 / -0.76 / 0.11 | 14 |
| loud mono recordings | 64 | 14 | 3.86 / 3.86 / 3.69 | -3.30 / -3.37 / -1.77 | 14 |
| loud mono recordings | 96 | 14 | 4.24 / 4.25 / 4.02 | -1.91 / -1.92 / -0.22 | 14 |
| loud mono recordings | 128 | 14 | 4.48 / 4.48 / 4.18 | -1.14 / -1.14 / 0.03 | 14 |
| stereo recordings | 64 | 4 | 3.86 / 3.86 / 3.86 | -2.90 / -2.94 / -2.65 | 4 |
| stereo recordings | 96 | 4 | 4.09 / 4.08 / 4.40 | -2.94 / -2.99 / -2.04 | 4 |
| stereo recordings | 128 | 4 | 4.23 / 4.21 / 4.39 | -2.86 / -2.95 / -0.87 | 4 |
| synthetic programs, 48 kHz | 64 | 11 | 4.30 / 4.30 / 4.06 | -2.01 / -1.96 / -0.84 | 9 |
| synthetic programs, 48 kHz | 96 | 11 | 4.43 / 4.43 / 4.29 | -1.94 / -2.06 / -0.49 | 7 |
| synthetic programs, 48 kHz | 128 | 11 | 4.57 / 4.57 / 4.35 | -0.84 / -0.92 / 0.05 | 5 |

`CoderFast` is within 0.05 MOS of `CoderExhaustive` in 118 of the 129 cases. PEAQ scored both coders in 117 cases: `CoderFast` is within 0.05 ODG in 75 of them, lower in 32 and higher in 10, with a mean change of -0.02. Its largest PEAQ drops are the speech-like program at 96 kbps (-0.71) and one loud recording at 96 kbps (-0.48). Both coders trail LAME on PEAQ by a wide margin on loud and stereo input; that is the gap the next section describes, and it does not come from the choice of coder.

## Audio quality

go-mp3 is the newest and least-tuned encoder in this family. It reproduces the
waveform faithfully (high SNR), but its psychoacoustic model is less mature than
LAME's, so its PEAQ score can trail LAME, most visibly on dense material and at
low bitrate. At 128 kbps on typical content the two are close; the gap widens as
the bitrate drops, and go-mp3 is slower than LAME. The encoder is actively being
tuned, and the harness below measures it against LAME on every run.

Quality is measured objectively, not by ear: real 48 kHz recordings are encoded,
decoded, and scored against the original.

- ViSQOL (MOS, 1-5, higher is better): predicted listening-test score; 4.5+ is
  effectively transparent.
- PEAQ (ITU-R BS.1387 ODG, 0 to -4, closer to 0 is better): audibility of
  impairment; 0 imperceptible, -1 audible but not annoying, -2 slightly
  annoying.
- SNR and spectral distance (dB): raw fidelity. A high SNR alone does not
  guarantee good perceived quality.

Snapshot (2026-09-05), 128 kbps, decoded output scored against the source:

| Clip              | go-mp3 ViSQOL / PEAQ | LAME ViSQOL / PEAQ |
|-------------------|----------------------|--------------------|
| nature soundscape | 4.66 / -0.91         | 4.62 / -0.06       |
| pygmy owl         | 4.47 / -0.13         | 4.38 / -0.11       |

The snapshot was taken with the search `mp3.CoderExhaustive` now names. The
Coders part of [Encoder speed](#encoder-speed) has ViSQOL and PEAQ for both
coders on a larger set.

ViSQOL sometimes favours go-mp3 while PEAQ favours LAME; the PEAQ gap is the
honest signal that go-mp3's noise shaping still lags LAME. This is a small
directional sample, not a full benchmark; results vary with material and
bitrate. The harness below reproduces this against a full corpus, and a
lame-free CI regression gate (`task quality:gate`) guards go-mp3's own
objective quality.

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
bandwidth. When `visqol` (Google ViSQOL v3) and `peaq-odg` (a GstPEAQ front
end) are on PATH, ViSQOL MOS-LQO and PEAQ ODG columns are added; both are
optional, and both score at 48 kHz, so `ffmpeg` must also be on PATH for any
grid that is not already 48 kHz (the default is 44.1 kHz); without it those
two columns stay `n/a`. A reference encoder is required: `-reference auto`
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
`-rates` or the file is skipped. `-bitrates`, `-rates`, `-programs` and `-coders` shape
the grid, `-seconds` sets the program length, `-keep` retains the
intermediate MP3 and WAV files under the work directory, `-reference` picks the
reference encoder, `-lame`, `-visqol` and `-peaq` take explicit binary paths,
and `-out` and `-json` redirect the two reports. To compare both producers,
run twice (`-reference lame` and `-reference ffmpeg`) with distinct `-out` and
`-json` paths. The default grid is the 11 synthetic programs at 44.1 kHz and
128/192/256/320 kbps, 6 seconds each, under the default coder
(`-coders exhaustive,fast` measures both). `task quality:smoke` runs the same
end-to-end check CI runs.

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
