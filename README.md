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

The table above is for `CoderExhaustive`, the only coder when it was measured; the default coder is now `CoderFast`. `CoderFast` searches less. It raises a batch of the worst bands per iteration instead of one, stops 16 iterations after its last improvement (the limit drops to 4 at iteration 10 when the pass the loop is keeping has no fewer bands over their masking threshold than the first pass), and re-offers a frame's spare bits in at most two attempts where `CoderExhaustive` caps them at 64 calls. The gain depends on the material: audio that the rate loop settles in one or two passes (quiet or sparse recordings, tonal audio) costs about the same under both coders, and the gap opens on loud and dense audio.

The speed figures below are instructions retired (in billions, from macOS `/usr/bin/time -l`) by the encode alone, on an Apple silicon arm64 laptop, for the first 30 seconds of each recording from a local corpus (loud and quiet mono recordings, stereo music and a stereo mix): a full run minus a run that only reads the WAV file. Instruction counts repeat to well under 1%, where CPU time on a shared host varies by tens of percent between identical builds, so CPU time is not used here. The last column is each coder's count divided by that of ffmpeg's libmp3lame on the same input (120 seconds of looped input minus a start-up run, scaled to 30 seconds; it includes ffmpeg reading the WAV file). The Intel NUC7 and the Raspberry Pi 5 are not measured for `CoderFast`.

| input | kbps | CoderExhaustive Ginstr | CoderFast Ginstr | speedup | instructions vs libmp3lame: exhaustive / fast |
|---|---|---|---|---|---|
| loud_soundscape | 64 | 22.632 | 5.114 | 4.43x | 12.9x / 2.9x |
| loud_soundscape | 80 | 20.299 | 4.958 | 4.09x | 13.3x / 3.3x |
| loud_soundscape | 96 | 5.750 | 3.843 | 1.50x | 3.7x / 2.5x |
| loud_bn_chloris_chloris | 64 | 10.336 | 3.884 | 2.66x | 5.6x / 2.1x |
| loud_bn_chloris_chloris | 80 | 8.790 | 3.953 | 2.22x | 5.2x / 2.3x |
| loud_bn_parus_major | 64 | 15.652 | 4.302 | 3.64x | 9.7x / 2.7x |
| loud_bn_parus_major | 80 | 13.609 | 3.918 | 3.47x | 8.8x / 2.5x |
| mix_stereo | 96 | 27.082 | 7.553 | 3.59x | 6.9x / 1.9x |
| mix_stereo | 128 | 12.244 | 6.833 | 1.79x | 3.9x / 2.2x |
| st_blue_moon_beach | 96 | 32.128 | 7.653 | 4.20x | 8.7x / 2.1x |
| st_blue_moon_beach | 128 | 29.760 | 7.269 | 4.09x | 8.5x / 2.1x |
| st_eroica_scherzo | 96 | 14.046 | 7.479 | 1.88x | 3.8x / 2.0x |
| st_eroica_scherzo | 128 | 11.052 | 7.340 | 1.51x | 2.6x / 1.7x |
| st_goldberg_var1 | 96 | 12.360 | 7.676 | 1.61x | 3.6x / 2.2x |
| st_goldberg_var1 | 128 | 9.776 | 7.184 | 1.36x | 2.5x / 1.8x |
| soundscape | 96 | 1.878 | 1.881 | 1.00x | 1.2x / 1.2x |
| soundscape | 128 | 1.887 | 1.886 | 1.00x | 1.1x / 1.1x |
| bn_parus_major | 96 | 1.731 | 1.738 | 1.00x | 1.1x / 1.1x |
| bn_parus_major | 128 | 1.812 | 1.806 | 1.00x | 1.0x / 1.0x |

`CoderFast` is not faster on the quiet mono recordings measured at 96 and 128 kbps (1.00x), and gains 1.4x to 1.9x on the stereo piano and orchestra recordings. The stall rule in its patience stop stops some granule-channels that would have converged later, and for one measured row that costs more than it saves: loud_soundscape at 96 kbps takes 3.843 G instructions where a patience of 16 alone takes 3.592 G (about 7% more), and 8.99% of its granule-channels end over their masking threshold instead of 2.76%.

Quality is the log-spectral distance (LSD, lower is better), SNR and segmental SNR of the decoded stream against the source, from `tools/quality` on 6 second cases. The table gives `CoderFast` minus `CoderExhaustive` over 138 cases: the synthetic programs at 44.1 and 48 kHz, 14 loud 48 kHz recordings, and four stereo recordings. A negative LSD change is better. Pre-echo event counts are the same in all 138 cases.

| material | kbps | cases | mean LSD change (dB) | worst LSD change (dB) | mean SNR change (dB) | mean segmental SNR change (dB) |
|---|---|---|---|---|---|---|
| synthetic programs, 44.1 and 48 kHz | 64 | 22 | -0.51 | +0.32 | +0.18 | +0.12 |
| synthetic programs, 44.1 and 48 kHz | 96 | 22 | -0.34 | +0.63 | +0.46 | +0.14 |
| synthetic programs, 44.1 and 48 kHz | 128 | 22 | -0.08 | +0.36 | +0.04 | +0.10 |
| synthetic programs, 44.1 and 48 kHz | 192 | 22 | +0.07 | +0.42 | -0.03 | -0.41 |
| loud 48 kHz recordings | 64 | 14 | -0.52 | -0.07 | +3.62 | +3.44 |
| loud 48 kHz recordings | 80 | 14 | +0.19 | +0.53 | +3.31 | +3.15 |
| loud 48 kHz recordings | 96 | 14 | -0.12 | +0.21 | -0.76 | -0.71 |
| stereo music and mix | 96 | 4 | -0.67 | -0.15 | +2.94 | +2.45 |
| stereo music and mix | 128 | 4 | +0.40 | +0.77 | +2.37 | +1.96 |

`CoderFast` is within +0.23 dB LSD of `CoderExhaustive` in 121 of the 138 cases and has the lower LSD in 64 of them (equal in 12). The worst case is the stereo mix (`mix_stereo`) at 128 kbps and 48 kHz, +0.77 dB LSD (17.41 to 18.17). The cap on re-offers costs most on transients at high bitrate: at 192 kbps the transient and wide-stereo programs have up to 0.42 dB more LSD (the click train at 48 kHz drops from 27.1 to 24.2 dB SNR), and the mean segmental SNR change over the 22 synthetic cases at 192 kbps is -0.41 dB. `CoderFast` also leaves more granule-channels over their masking threshold than `CoderExhaustive` on loud and dense input, as the table below shows (first 30 seconds of each recording, counting a granule-channel when any band's noise ends above its masking threshold after the frame's re-offers). These are objective measurements only; no ViSQOL or PEAQ figure exists for `CoderFast`.

| input | kbps | granule-channels over their masking threshold, `CoderExhaustive` / `CoderFast` |
|---|---|---|
| loud_soundscape | 64 | 46.04% / 51.28% |
| loud_soundscape | 80 | 33.49% / 48.28% |
| loud_soundscape | 96 | 2.04% / 8.99% |
| loud_bn_chloris_chloris | 64 | 45.88% / 48.76% |
| loud_bn_chloris_chloris | 80 | 32.61% / 42.73% |
| loud_bn_parus_major | 64 | 31.73% / 46.00% |
| loud_bn_parus_major | 80 | 20.70% / 38.69% |
| mix_stereo | 96 | 40.85% / 48.32% |
| mix_stereo | 128 | 4.82% / 12.37% |
| st_blue_moon_beach | 96 | 73.22% / 74.70% |
| st_blue_moon_beach | 128 | 71.30% / 74.70% |
| st_eroica_scherzo | 96 | 71.74% / 73.06% |
| st_eroica_scherzo | 128 | 57.43% / 62.95% |
| st_goldberg_var1 | 96 | 68.47% / 69.92% |
| st_goldberg_var1 | 128 | 58.31% / 62.21% |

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

The snapshot was taken with the search `mp3.CoderExhaustive` now names. There
is no ViSQOL or PEAQ figure for `mp3.CoderFast`, the default coder; the Coders
part of [Encoder speed](#encoder-speed) has its objective measurements against
`CoderExhaustive`.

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
