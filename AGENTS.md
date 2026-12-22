# AGENTS.md

Orientation for coding agents and automated reviewers working on this repository. README.md is the user-facing reference (API examples, quality comparison, benchmarks); PROVENANCE.md is the clean-room record; this file is the map for changing and reviewing the code.

## What this is

`github.com/tphakala/go-mp3` is a pure-Go MP3 codec: an MPEG-1/2/2.5 Layer III decoder and an MPEG-1 Layer III CBR encoder, without cgo. It is MIT licensed and a sibling to go-flac, go-opus, go-aac and go-wav. It aims to:

1. **Build anywhere Go builds.** No cgo, no system codec library. SIMD kernels are optional and gated by a build tag.
2. **Produce identical bytes on every architecture.** The decoder port's output is bit-exact against the pinned minimp3 oracle on amd64 and arm64, and the public decoder additionally keeps in-sync frames the oracle drops (see Decoder details); encoder output is bit-exact against committed goldens on both, with and without SIMD.
3. **Stay clean-room.** The decoder port derives only from minimp3 (CC0-1.0), and the in-sync and cold-start rules on top of it are the project's own; the encoder only from ISO/IEC 11172-3 and published papers, so the whole module can be MIT.

| Component | Package | Status |
|---|---|---|
| Frame decoder | `mp3` (`NewDecoder`, `DecodeFrame` returning `(n, FrameInfo, error)`, `Reset`; sentinels `ErrCorruptStream`, `ErrUnsupported`) | complete: MPEG-1/2/2.5 Layer III to float PCM, the port bit-exact against the oracle on amd64 and arm64 across the fixtures and the ISO conformance corpus, plus the in-sync rule that keeps the last frame before a trailer, and the cold-start rule that decodes short streams before a tag, back to back and in front of a longer stream, fuzzed, resync-tested, zero-alloc in steady state |
| Streaming container | `pcm` (`NewDecoder`, `Read`, `WriteTo`, `SeekToSample`, `Reset`, `Info`, `WithF32`; `DecodeInterleaved`, `DecodeInterleavedLimit`) | complete: ID3v2 skip, trailing tags and junk decoded through with the exceptions the `DecodeFrame` godoc lists; a seekable stream ending cleanly at the tags recognized at its end, whatever their size; on any source a trailing tag that starts where the next frame was expected, and each tag after it, raising the resync budget by its declared size; other trailing bytes over the resync budget (about 128 KiB) ending in `ErrCorruptStream` unless a LAME gapless tag already ended the stream; a CBR duration estimate (nominal frame size, trailing tags excluded, trailing junk counted) that `SeekToSample` never treats as the end, S16 by default or float32 via `WithF32`, every frame played in the first audio frame's layout (a frame with the other channel count converted: mono duplicated to both channels, stereo averaged as (L+R)*0.5; a frame of another sample rate ending `Read` with an error wrapping `mp3.ErrUnsupported`, a clean end after a frame count, and the seek walk stopping there), Xing/Info/VBRI/LAME tag parsing (CRC-protected tag frames included), gapless trim (clips joined back to back after a frame count playing through with the first clip's head trim), bounded resync, clean-end and truncation detection, bit-exact `SeekToSample` |
| Frame encoder | `mp3` (`NewEncoder`, `EncodeFrame`, `Reset`, `Drained`, `Delay`, `TotalDelay`, `Stats`, `EncoderConfig`) | complete: CBR MPEG-1 Layer III at 32/44.1/48 kHz, mono or L/R stereo, the 14 legal CBR bitrates; quality tuning is the open work |
| Streaming encoder | `pcm` (`NewEncoder`, `EncodeInterleaved`, `EncodeInterleavedContext`, `Config`) | complete: writes a Xing/Info + LAME gapless tag by default, cancellable one-shot |
| Quality harness | `tools/quality`, metrics in `internal/quality` | complete: black-box comparison against LAME (`lame` binary or ffmpeg's libmp3lame, `-reference auto\|lame\|ffmpeg`), plus a lame-free regression gate in CI |

Non-goals: Layer I and II decoding, VBR encoding.

### Decoder details

- Gapless trim applies encoder delay plus the standard 529-sample decoder delay at the head and the padding less that delay at the tail, clamped at zero: the window ffmpeg and mpg123 apply. `Info` reports the raw tag fields, not the applied window.
- In-sync rule (`internal/dec/insync.go`, outside the port, applied only by `mp3.Decoder.DecodeFrame`): a frame that matches the cached header and lies complete in the input is handed to the port as exactly its own bytes, so the fast path decodes it with the carried state even when non-frame bytes (a tag, padding, junk) follow it. minimp3 drops such a frame, so the public decoder differs from the oracle there, and on corrupt or spliced input; the oracle differentials exercise the port alone. A free-format frame is kept only when no header of the same format starts anywhere after its own header in the input, since the latched frame size may be stale in either direction; a lookalike header inside the frame's payload makes the rule defer, and the frame is then dropped as minimp3 drops it. Cold start is covered by the cold-start rule below.
- Cold-start rule (`internal/dec/coldstart.go`, outside the port, applied only by `mp3.Decoder.DecodeFrame`): with no cached header, minimp3 confirms a frame only by a chain of up to 10 following headers that reaches the end of the input, or by a single frame that fills it, so a short stream before a trailer decodes to nothing, and its search skips a short stream in front of one it can confirm. The rule supplies runs of 1 to 10 non-free-format Layer III frames, each starting where the previous one ends, in two steps. `lead` is the start of the input, or the end of up to 8 leading recognized tags (ID3v1, ID3v2, APEv2 with a header, Lyrics3); a leading tag that reaches the end of the input, or whose end is not in it, means no run, so the body of such a tag is never scanned for frames. (1) The lead step (`ColdStartLead`) runs before the port whenever neither the fast path nor the in-sync rule takes the frame at the start of the input (`InSyncFrameSize` returns 0): a run at `lead` that ends where a recognized tag begins, at the end of the input, at bytes that are not a frame of the run, or 1 to 3 bytes before the end. It is declined when minimp3 confirms the run there itself (2 or more frames leaving fewer than 4 bytes, or one frame that fills the input from its first byte). The decoder state is cleared and the port is handed exactly the run, so it decodes as a fresh Decoder decodes the same bytes. After a call that found no frame the input may start anywhere (pcm's tail of a discarded window), so the step is then taken only when the input begins with a recognized tag, or when that call's input began with a non-free-format Layer III header whose frame ran past its end (`ColdStartCut`), so an append-and-retry at the same position gets this step as a fresh Decoder does (pcm never hands such an input while its source has bytes). It never scans: its cost is up to 8 leading tags (a Lyrics3 one scans at most 16 KiB for its end marker), plus at most 10 header steps and one side information parse. (2) The search step (`ColdStartSpan`) runs only after the port found no frame: a run of 2 to 10 frames at `lead` whatever follows it, a run anywhere from `lead` that ends where a recognized tag begins, or a single frame that ends at the end of the input. It supplies at most one run until minimp3 finds a frame by its own search (or Reset), so a caller looping over one large buffer does linear work; a search that finds nothing does not count, and a lead-step supply never reopens it. A run of one frame, in either step, needs valid side information, main_data_begin 0 and, when protected, a matching ISO/IEC 11172-3 CRC-16; random bytes at a position where a frame is expected pass the lead step about once in 96 million positions. `pcm`'s `SeekToSample` hands its first decode after a reseek exactly the frame its header walk located, which the port takes itself. Not covered: frames after junk that end in junk or padding; a run after junk when minimp3 confirms a later stream in the input (in pcm, also a stream its read window cuts); a run after junk once the search step was used, until minimp3 finds a frame on its own or Reset; a single frame after junk before an APEv2 tag without a header; a single frame whose main_data_begin is not 0, whose side information is invalid or whose CRC does not match; more than 8 leading tags; after a leading Lyrics3 tag longer than 16 KiB, a run only by the search step (a crafted Lyrics3v2 tag longer than 16 KiB with `LYRICSEND` in its first 5,120 bytes reads as Lyrics3v1, so a frame run inside it can decode); in pcm, a short stream after a tag larger than its 16 KiB window when a confirmable stream follows; after a call that found no frame, unless its input began with a frame cut short by its end, a run at the start of the input without a leading tag only by the search step, so not after that step was used until minimp3 finds a frame on its own or Reset, and never a single frame that ends in junk; free-format and Layer I/II short streams.
- Leading frames that decode to no samples (a stream cut where its first frames rely on the bit reservoir) emit nothing, as minimp3 and the ISO references drop them, but keep their place in the raw timeline that pcm's gapless window, Xing/VBRI totals and `SeekToSample` count in, so `SeekToSample(0)` is `Read`'s first sample and an exact `TotalSamples` equals what `Read` emits, unless frames of the stream follow the counted ones, the stream holds fewer frames than it counts, or junk inside the stream destroyed frames or cost the frames after it their bit reservoir. Such frames of the stream's sample rate that decode to no samples in the middle of the stream keep their place in `Read`'s timeline, so the tail trim and the run-on check stay on the right frame after junk. pcm tracks the absolute offset of its buffer, anchors the seek walk at the first frame of the run that reaches the first audio with no byte gap or format change (resetting the frame decoder after a Xing or VBRI tag frame, so its bytes never become bit reservoir), and on a seekable source ends the stream at a miss exactly where `tag.TrailerStart` says the trailing tags begin. `SeekToSample` clamps only on an exact total, and only when no frame of the stream follows the counted frames; a stream that holds fewer frames than it counts, or ends in its trailing tags, lands where `Read` ends. A walk that stopped at junk inside the stream decides nothing about a frame following the counted ones, so a later `Read` decides as it would have without the seek.
- Bounded resync surfaces `ErrCorruptStream`. A short final frame at true end of stream is reported as corruption, not silently accepted: at that point lost data and a legitimately short frame cannot be told apart.

### Encoder details

Constants: `FrameSize` = 1152, `DefaultBitrate` = 128000, `EncoderDelay` = 528, `TotalDelay` = 1057. Sentinels `ErrEncoderNotInitialized`, `ErrEncoderFinalized`.

The pipeline is the analysis filterbank, forward MDCT and alias reduction (all three in float32), a power-law quantizer with ISO B.7 Huffman, framing plus inner rate control plus a bit reservoir, psychoacoustic model 2, per-frame M/S joint stereo, and attack-driven short blocks. The inner rate loop picks each granule's global_gain by an exact upward scan: the smallest gain whose coding fits the budget. The scan starts at the first gain a partition-free lower bound on the Huffman bits (`pairBound`, `internal/enc/pairbound.go`) admits, found by a search that narrows an interval because that bound never increases with the gain (`firstWithin`). A per-call `quantCache` (`gaincache.go`) holds the 3/4 power of every line in float32, scaled by each band's amplification only when that changes (`setAmp`), so quantizing at a gain is one uniform pass over the 576 lines (`quantizeAt`); a line float32 cannot decide is reported and its band redone in float64, so the lines are exactly `quantizeBandGo`'s (proof in `quantlines.go`). The cache keeps each band's quantization noise per exponent (`noiseOf`, which the outer loop and the masking escalation use instead of measuring all 576 lines again, and which the escalation seeds from the final noise of the outer loop's call; the outer loop's exact step reads and fills the same entries through `bandNoiseAt`, which quantizes the band when its noise is not remembered; the remembered case, `rowNoiseHit`, is small enough to inline), and each band's largest usable exponent (`qMax`, which `minGain` and the exact step's clipping test read). The bound search's probes begin at the answer of an earlier search (the cache's `hint`, which survives `reset` because it only steers probes). The scan skips the region search at steps a tighter sound bound (`part3LowerBound`) proves over budget; the long-block region search that does run is capped at what the step has left after the count1 region and prunes splits with a per-band cheapest-table floor, never changing the winner.

The outer loop, `outerLoop` (`loop.go`), takes every fixable violator per iteration and raises each one below its slen cap by the smallest number of scalefactor steps whose cached noise at the judged pass's global gain meets its threshold (to its slen cap when none does or a probe would clip; a band at its cap takes the scalefac_scale switch, which is the whole iteration, or a subblock_gain step, which is all its short window gets that iteration, or is given up as unfixable), ends at a futile pass, keeping the best pass before it, and stops `loopPatience` (2) iterations after its last improvement. The masking-driven escalation (`escalateForMasking`) is capped at `maskEscalationMaxCalls` (2), checked before each attempt, so a frame makes at most 3 `escTryBudget` calls; `TestEscalationKeepsBestCoding` checks it never leaves a granule-channel worse than its first coding or any coding of its last attempt. The loop is a pure function of its inputs.

The raw frame encoder's stream is tagless (no Xing or LAME header). The `pcm` encoder (`pcm.EncodeInterleaved`, and `pcm.NewEncoder` when its sink is an `io.WriteSeeker`) writes a Xing/Info + LAME gapless tag by default, so an encode then decode round trip is sample-accurate; `pcm.Config.OmitGaplessTag` opts out.

Quality at a given bitrate still lags a fully tuned encoder like LAME. See Next work.

### API stability

The public API is not stable before v1.0.0. Exported types, functions, struct fields and error types may change in any v0.x release when a cleaner design calls for it, and such a change ships as a minor version bump with a note in the release. Prefer the better API over compatibility: do not add deprecated aliases, compatibility shims or wrapper functions to keep an old signature working, and do not bend a design to avoid a breaking change. A changed signature still needs every caller in this repo updated, plus the README and godoc.

That freedom is bounded by the sibling codecs. go-mp3 is one of a family (go-flac, go-opus, go-aac, go-wav) that callers such as go-m4a, go-audio-testkit and BirdNET-Go use interchangeably, so the API follows their established shape rather than inventing its own:

- The `pcm` package carries the shared surface: `NewDecoder(r, opts...)` returning a `*Decoder` that is an `io.Reader` and `io.WriterTo` with `Info` and `Reset`; `NewEncoder(w, cfg)` with a `Config`; the one-shot `DecodeInterleaved`, `DecodeInterleavedLimit` (bounded by `DefaultMaxDecodedBytes`, `maxBytes <= 0` meaning unbounded, overflow returning a wrapped `ErrDecodeLimit`) and `EncodeInterleaved(w, cfg, pcm)`. go-mp3 also offers `EncodeInterleavedContext(ctx, w, cfg, pcm)`, the cancellable one-shot; the siblings do not have it yet. Interleaved little-endian S16 is the default sample layout.
- Functional options are `Option func(*config)` with `With...` constructors.
- Sentinel errors are prefixed with the package path (`go-mp3:`, `go-mp3/pcm:`, `go-mp3/enc:`), matching the siblings' `go-flac/pcm:` style.
- A failed `Reset` must never leave a decoder or encoder that keeps working on the previous stream's state.
- Helpers such as the capped writer are duplicated per module on purpose; do not introduce a shared helper module between the codecs.

Before adding, renaming or reshaping an exported symbol, check how go-flac, go-opus and go-aac spell the same concept and match it. Diverge only where the format genuinely differs (an option that has no meaning for MP3), and say why in the PR. When a better design applies to the whole family, change the siblings in step rather than letting go-mp3 drift.

The design rules below are not part of this: they are the library's contract and hold across every release.

## Design rules you must not break

A change that violates one is wrong even if tests pass.

1. **MIT provenance.** The decoder port derives only from the pinned minimp3 (CC0-1.0) vendored under `tools/oracle/`, and `internal/dec/insync.go` and `internal/dec/coldstart.go` are the project's own additions with no other source (coldstart.go's CRC-16 check follows ISO/IEC 11172-3); `internal/tag` is the project's own, written from public tag format descriptions only; the encoder derives only from ISO/IEC 11172-3 and published papers. Never open LAME, Shine, dist10, libmad, mpg123, FFmpeg or Helix source. LAME, ffmpeg, mpg123 and the harness's optional `visqol` and `peaq-odg` scorers are black-box binaries only. See PROVENANCE.md.
2. **Two separate provenance tracks.** `internal/enc` must never import `internal/dec`. The one sanctioned exception is test code in `internal/dec` (the `encx_*_test.go` files) that imports `internal/enc` to check the forward transforms against the decoder's inverse.
3. **ISO conformance vectors are never committed.** They are fetched by `scripts/fetch-vectors.sh` into the gitignored `testdata/vectors/`.
4. **Bit-exactness discipline for all DSP code.** Block FMA fusion with an explicit `float32(a*b)` (or `float64(a*b)`) conversion on any product feeding a `+` or `-`. A bare two-statement local (`t := a*b; t + c`) does NOT block fusion in Go: the compiler fuses across statements (verified via `GOARCH=arm64 go build -gcflags=-S`). The amd64 default `GOAMD64=v1` has no FMA instruction, so fusion bugs are invisible there and only the arm64 legs in CI catch them. Match C double-promotion and upstream operation order in the decoder port.
5. **Deterministic math in the encoder.** `math.Log`, `Exp`, `Exp2`, `Pow` and other libm transcendentals are not cross-arch bit-portable and are banned from `internal/enc` production code by the `EncNoLibmTranscendentals` ruleguard rule (`rules/detmath.go`); `internal/enc/kernelgen` may call them, because it runs at generation time and rounds its constants to float32, and `TestCommittedKernelsMatchGenerator` checks its output on both architectures. Use `plog`/`pexp2` (`internal/enc/detmath.go`), the literal hex-float tables, `sqrt(x*sqrt(x))` for x^0.75 and `Ldexp` plus `pow2Quarter` for 2^(q/4). Tests may use the stdlib as a reference with stated tolerances.
6. **The encoder is golden-neutral.** Any change to production encoder code must keep output bit-exact against the committed goldens on amd64 and arm64, with and without the `noasm` tag, unless the PR is an explicit quality-tuning PR, which re-freezes the goldens on purpose and carries a before/after `task quality` summary in its description.
7. **Zero allocations in steady state.** `DecodeFrame`, `EncodeFrame` and the internal decode and encode paths are allocation-free after warm-up, and so is `pcm.Decoder.Reset` once the Decoder has seen a source of the same shape; alloc tests guard this. Error paths may allocate.
8. **SIMD stays mp3-local and optional.** The kernels in `internal/enc` (`quantlines_kernel_*`, `pairbound_kernel_*`, `rangecost_kernel_*`, `prefixcost_kernel_*`: AVX2 and NEON with a pure-Go reference) are gated by the `noasm` tag: the default build links them, `-tags noasm` compiles the pure-Go dispatcher. `github.com/tphakala/simd` may be used where a generic primitive fits, but mp3-specific fused kernels (bit-exact Huffman and DSP logic) live in this repo and are never pushed up into the simd library. Each kernel carries a differential parity and fuzz test against its reference. The decoder has two mp3-local kernels in `internal/dec`, the synthesis window loop (`synth_kernel_*`) and the DCT-II (`dct_kernel_*`), SSE2 (the amd64 baseline, no feature check) and NEON, written from the scalar paths of the pinned minimp3 and never its SIMD branches (its SIMD DCT-II stores in a different association and is not bit-identical), each gated bit-identical to its pure-Go reference (`synthLoopStereoGo`, `synthLoopMonoGo`, `mp3dDctIIGo`) by a parity and fuzz test (`TestSynthLoopParity` and `FuzzSynthLoopParity`, `TestDctIIParity` and `FuzzDctIIParity`); `TestKernelDispatch` pins which of the two a build runs. `-tags noasm` compiles the references, and the decoder's production code links no simd code in either build. The power-law quantizer is an mp3-local float32 kernel (`quantlines_kernel_*`, reference `quantizeLinesGo`) that reports the lines it cannot decide; the exact float64 rule `quantizeBandGo` (`quantize.go`) redoes their bands. `TestQuantLinesParity` and `FuzzQuantLinesParity` gate the kernels against the reference, `TestQuantLinesExact` the reference against the exact rule, and `TestReportedLinesAreRedone` the callers. The whole-granule `quantizeGranuleGo` (`quantize_test.go`) is a test helper on the exact rule, used by the quantizer tests and the linear rate-loop oracle. The gain search's bound (`pairbound_kernel_*`, reference `pairBoundGo`) is gated by `TestPairBoundParity` and `FuzzPairBoundParity`, and `TestPairBoundTables` checks that no table entry exceeds a pair's cost. The lines both start from are prepared with the generic `f32.AbsPow34`, `f32.Scale` and `f64.MaxAbs` (`lines_simd.go`) on the default build and in plain Go (`lines_noasm.go`) under `noasm`, so that build links no simd kernel in the rate loop. The filterbank, the MDCT and the alias reduction run on mp3-local float32 kernels that `internal/enc/kernelgen` generates from one description each (`kernelgen/kernels.go`): `analysis_kernels.go` holds the pure-Go forms, which `noasm` compiles, `analysis_kernels_amd64.s` the AVX2 and SSE2 ones and `analysis_kernels_arm64.s` the NEON ones. Never edit an `analysis_kernels*` file other than the tests by hand: change the description, run `go generate ./internal/enc` and commit both (the steps are in the package comment of `kernelgen/main.go`); `TestCommittedKernelsMatchGenerator` fails when they differ. `TestAnalysisKernelParity` and `FuzzAnalysisKernelParity` gate every assembly form bit-identical to the pure-Go one, `TestFilterbankMatchesDefinition` and `TestMDCTMatchesDefinition` check the result against the ISO formulas in float64, and `internal/enc`'s `TestKernelDispatch` pins which form a build runs. The psychoacoustic model's FFT stages (`fft_simd.go`) call the generic `f64.ButterflyComplexStage` and its long and short spreading convolutions (`psymodel_simd.go`) call `f64.VecMat` on the default build, and run the pure-Go loops in `fft_noasm.go` and `psymodel_noasm.go` under `noasm`; `TestFFTParity`, `FuzzFFTParity`, `TestPsySpreadParity` and `FuzzPsySpreadParity` gate every build against a reference in the test files. simd ignores `noasm`; its run-time `SIMD_DISABLE=all` selects simd's portable path and, on amd64, turns off this package's AVX2 kernels too (the analysis kernels then run their SSE2 forms, the others the Go references), and must leave the goldens unchanged (CI runs that).
9. **The `[40]` arrays of the region search stay `[40]`.** `pb [40]int` (from `pairBoundaries`, used by `chooseRegionsWithin`, `chooseRegionsWSC1`, `writeSpectrum` and both prefix-cost kernels), `prefixCost [40][32]int32` (declared in `chooseRegionsWithin` and `chooseRegionsWSC1`, filled by `bigValuesPrefixCostGo`, the escape-family step and both prefix-cost kernels) and `bandFloor [40]int` (`chooseRegionsWithin`, read at index `lay.nBands`) are indexed up to `lay.nBands`, which reaches 39 for a `blockLong`-typed granule over a short layout (as in `TestOuterLoopShortConverges`). A smaller first dimension panics in Go and, in the assembly kernels, writes out of bounds. The `tail`/`tailSet` memo is indexed by `c = r0+r1+2 <= 24` (`r0 <= 15`, `r1 <= 7`), so 40 is not load-bearing there; it is sized to match `pb` by convention and must never be smaller than 25.

## Layout

```
doc.go                 Package mp3 godoc
decoder.go             Public frame decoder (wraps internal/dec)
encoder.go             Public frame encoder, EncoderConfig (wraps internal/enc)
compat_test.go         ffmpeg/mpg123 decode-compatibility grid (MP3_REQUIRE_COMPAT)
decoder_fuzz_test.go   FuzzDecoderAPI: the public Decoder's in-sync and cold-start rules under fuzzing

internal/bits/         Bit reader and writer
internal/dec/          minimp3 port: header, sideinfo, scalefactors, huffman, stereo, reorder,
                       imdct, synth; SSE2/NEON kernels for the synthesis window loop and the
                       DCT-II in synth_kernel_* and dct_kernel_* (_amd64.s, _arm64.s,
                       _fallback.go); dumps_test.go and conformance_test.go are the oracle and
                       ISO differentials;
                       encx_*_test.go check encoder transforms against the decoder's inverse;
                       insync.go and coldstart.go are the project's own in-sync and cold-start
                       rules, outside the port, used only by the public Decoder
internal/enc/          Clean-room encoder: filterbank, mdct, psymodel (model 2), blockswitch,
                       stereo, quantize, loop (rate control), huffman, reservoir, frame;
                       detmath.go plus the *tables.go hex-float tables; SIMD kernels in
                       quantlines_kernel_*, pairbound_kernel_*, rangecost_kernel_* and
                       prefixcost_kernel_* (_amd64.s, _arm64.s, _fallback.go);
                       kernelgen/, which generates the filterbank and MDCT kernels in
                       analysis_kernels* (Go, _amd64.s, _arm64.s, _fallback.go);
                       quantlines.go (the float32 quantizer and its proof), its line preparation in
                       lines_simd.go and lines_noasm.go;
                       the psychoacoustic FFT stage and spreading simd forms in fft_simd.go and
                       psymodel_simd.go, their noasm forms in fft_noasm.go and psymodel_noasm.go;
                       gaincache.go (the rate loop's scaled lines, its gain search and each
                       band's noise per exponent), and the monotone bit bound in pairbound.go
internal/quality/      Harness metrics: alignment, SNR family (raw and gain-compensated),
                       log-spectral distance, pre-echo, synthetic programs, WAV I/O
internal/testsignal/   Deterministic test signals shared by tests
internal/tag/          Tag recognition from public format descriptions: ID3v1, ID3v2, APEv2,
                       Lyrics3 at the start of bytes and at the end of a stream; tagtest builds
                       them for tests

pcm/                   Streaming decoder (Read, WriteTo, SeekToSample), one-shot decode and
                       encode, streaming encoder, ID3, Xing/Info, VBRI and LAME tag parse and write

tools/oracle/          Pinned minimp3.h (sha256 checked), hooks.patch, mp3dump.c, build and dump
                       scripts; build/, dumps/, mutated/ are generated and gitignored
tools/quality/         `task quality` CLI with optional -score-cache for external perceptual
                       scores, the CI regression gate and testdata/baseline.json
tools/speed/           `task speed` CLI: encoder realtime factor and output hashes on WAV files,
                       optional ffmpeg libmp3lame timing as a black box; testdata/output-hashes.txt
                       is the reference list its -check mode verifies against a local corpus
scripts/               fetch-vectors.sh (ISO vectors), gen-fixtures.sh (fixtures via ffmpeg + lame)
rules/                 gocritic ruleguard matchers (build tag `ruleguard`, lint-only)
testdata/fixtures/     Committed LAME-encoded fixtures, one go-mp3-encoded stream whose frames use their
                       main data to the last bit (fill48s_64.mp3, made by an encoder search that no
                       longer exists, so it cannot be regenerated; note in scripts/gen-fixtures.sh)
                       and two corrupt streams
```

## Testing approach

- **Decoder oracle differentials.** Every ported decoder unit has an oracle dump hook (patch-based, in `tools/oracle/hooks.patch`, never editing the pristine `minimp3.h`) and a differential test that byte-compares Go output against the oracle. `task oracle:build` then `task oracle:dump` regenerates the gitignored dumps; the differential tests skip without them, or fail loudly under `MP3_REQUIRE_DUMPS=1`. `task diff` fetches vectors, builds and dumps the oracle, and runs the oracle and conformance tests. The Oracle workflow runs this on both arches, for `internal/dec` also under `-tags noasm`. `internal/dec/insync.go` and `internal/dec/coldstart.go` are not ports and have no oracle counterpart, since minimp3 drops the frames they keep; the public-API tests in `decoder_test.go` (`TestDecodeFrameTrailingBytes`, `TestDecodeFrameShortStreamBeforeTrailer`, `TestDecodeFrameConcatenatedStreams`) and `pcm` (`TestColdStartShortStream`, `TestColdStartTagVectorsConformance`, `TestColdStartConcatenated`) pin them against the tagless decode instead, and `TestDecodeFrameAppendAndRetry` pins a retry against a new Decoder's walk over the full buffer. Two dump-free gates run in the default test job (`go test ./...` on amd64 and arm64) and in the `noasm` job (`go test -tags noasm ./internal/enc ./internal/dec`) and pin the port to frozen sha256 values without oracle dumps: `TestSynthGranuleGolden` (`mp3dSynthGranule` over deterministic granules, including a signed-zero trap for the window step's operand order) and `TestDecodeFixturesPCMHash` (the port's float output over `testdata/fixtures`, corrupt streams included; it changes when a fixture is added, replaced or renamed, or when the port's output on one changes; the oracle tests with `MP3_REQUIRE_DUMPS=1` decide whether that is a port bug). `testdata/fixtures/fill48s_64.mp3` is go-mp3's own 64 kbps output, produced by an encoder search that no longer exists and so not regenerable from the current tree, and covers a Huffman code ending on the last bit of a frame's main data, where the port reads the real bits before the limit and zeros past it.
- **Streaming conformance.** `pcm`'s `TestStreamingConformance` requires `Read` to reproduce the frame API's float32 output on every Layer III vector, with the frame API's output converted to the first frame's channel count (`l3-he_mode` switches between mono and stereo and decodes in full) and cut at a change of sample rate. The exception maps in `conformance_test.go` are permissions: `streamingTruncatedTailOK` (vectors ending in a cut frame, which `Read` may end with `ErrCorruptStream`) and `streamingFormatChangeOK` (`l3-nonstandard-he_44_48khz`, which `Read` must end with the `mp3.ErrUnsupported` error at its rate change; the test fails when a listed vector ends cleanly). `TestDecodeFixturesS16Hash` freezes one sha256 over the default S16 output of `testdata/fixtures`, corrupt streams included.
- **Fuzzing.** Every `Fuzz*` target replays its `f.Add` seeds in the plain test run. `.github/workflows/fuzz.yml` mutation-fuzzes them nightly and on `workflow_dispatch` (optional `fuzztime` override, at most 5m), one `go test <pkg> -run '^$' -fuzz '^<Target>$'` per target: the decoder targets (`FuzzDecoderAPI`, `FuzzDecodeFrame`, `FuzzStreamDecode`) for 3 to 4 minutes, `FuzzEncoderAPI` and `FuzzEncodeValidate` for 1 minute, the `internal/enc` and `internal/dec` kernel parity targets for 30 seconds each on amd64 and arm64, all with `-fuzzminimizetime 10s` so minimizing a large input does not use up a short budget. Each run resumes the corpus the previous one left in the Go fuzz cache (`actions/cache`). A failing input is uploaded as the `fuzz-failures-<id>` artifact (the package's `testdata/fuzz/`); that directory is gitignored, so turn the input into an `f.Add` seed or a regression test. A pull request that changes the workflow file runs it with a 10 second budget. A new `Fuzz*` target needs an entry in the workflow's matrix. `FuzzDecoderAPI` drives the public `mp3.Decoder`, so it reaches the in-sync and cold-start rules, both as a whole-buffer walk and as a caller that appends to a short window and retries, and checks that a walk after `Reset` matches a new Decoder's.
- **Encoder goldens.** `TestEncodeGolden`, `TestEncodeGoldenTransient`, `TestEncodeGoldenForcedLR` and `TestEncodeGoldenShortPaths` in `internal/enc` (`encoder_test.go`, `encoder_lrguard_test.go`, `encoder_golden_short_test.go`) freeze sha256 of full encoded streams; the last one covers short-block runs (stereo, mismatched channel block types, M/S frames with short granules) through the rate loop. Each row has one hash. `TestEncodeGoldenForcedLR` pins the L/R coding path with the M/S decision forced off. `TestEscalationKeepsBestCoding` checks the masking-driven escalation against Stage 1 codings it builds on real frame state. With them every encoder unit lands with a round-trip SNR gate, a zero-alloc `EncodeFrame` gate, structural validation, and the ffmpeg/mpg123 compat gate in CI.
- **Quality gate.** `TestQualityBaseline` (`MP3_QUALITY_BASELINE=1`, `task quality:gate`) re-measures go-mp3's own objective quality on a small deterministic corpus (six programs at 64, 96, 128 and 320 kbps) and fails when a metric regresses past tolerance against `tools/quality/testdata/baseline.json`. It needs no external binary and runs in the test job on both arches. Refresh the baseline deliberately with `task quality:gate:update` on amd64 and review the diff. `TestQualityGateStepRunsWholeSuite` reads ci.yml and fails unless a step sets the gate env and every such step runs `go test ./...` without a package list or a `-run`/`-skip` filter; the compat step runs it too, and it fails unless a step other than the gate step selects it, so an edit that drops `./tools/quality` from the gate step is still caught in CI unless the same edit also drops the guard from the compat step's `-run` filter. Under GitHub Actions, `TestQualityGateActivatedInCI` fails when the job running the suite lacks the gate env, and a `TestMain` in `tools/quality` fails the step when the gate env is set but `TestQualityBaseline` was filtered out. `TestTasksMatchCI` keeps `task compat`, `task quality:smoke` and `task throughput:gate` identical to their CI steps.
- **Throughput gate.** `TestThroughputGate` (`MP3_THROUGHPUT_GATE=1`, `task throughput:gate`) encodes five deterministic 12 s programs and fails when one is under its realtime-factor floor (half the slowest factor measured on the CI runners), aborting early so a failing run costs seconds. CI runs it in its own `-p 1` step on both arches; `TestThroughputGateActivatedInCI` fails if the ci.yml env line disappears. The floors and their measurements are documented in `throughput_gate_test.go`.
- **External binaries** are opt-in hard requirements: `MP3_REQUIRE_COMPAT=1` (ffmpeg and mpg123), `MP3_REQUIRE_LAME=1`, `MP3_REQUIRE_FFMPEG=1`. Without them those tests skip.
- **Alignment gotcha.** A perfectly stationary periodic program cannot be aligned by cross-correlation (every lag one period apart scores the same), which is why the corpus gives its tonal programs a slow amplitude envelope and why the aligner normalizes by both windows' energy. Removing either brings back a silently misaligned measurement, not a test failure.

New behaviour gets a test. Bug fixes get a regression test that fails before the fix. A test must be able to fail: check that the assertion would break if the fixed line were reverted.

## Commands

Go 1.27, golangci-lint v2.16.0 (pinned in `GOLANGCI_LINT_VERSION` in `.github/workflows/ci.yml`). Tasks are in `Taskfile.yml`.

The project targets the latest stable Go release and the latest tooling, not the oldest version that still works:

- `go.mod` says `go 1.27` with no patch release and no `toolchain` line, and CI's `GO_VERSION: '1.27'` (in `ci.yml`, `oracle.yml` and `fuzz.yml`) resolves to the newest patch on every run because every `actions/setup-go` step sets `check-latest: true`. Never pin a patch release. When a new minor ships, bump `go.mod` and all three workflows together.
- golangci-lint is pinned to its newest release in `GOLANGCI_LINT_VERSION` in `ci.yml` and in this file, and bumped by hand when a release ships. Fix any new findings in the same change rather than disabling the linter.
- Dependabot (`.github/dependabot.yml`, identical to the sibling codecs) opens weekly PRs for Go modules (minor and patch grouped) and GitHub Actions; merge them once CI passes. It does not see the golangci-lint pin.

```
task check               # build, vet, golangci-lint, test (must be green before every commit)
task test                # go test ./... -timeout 20m (the suite is compute-heavy)
task lint
go test -tags noasm ./internal/enc ./internal/dec -timeout 20m      # pure-Go fallback, as CI runs it
SIMD_DISABLE=all go test ./internal/enc -run 'Golden|Quant|Parity|KernelDispatch'   # simd's portable paths, as CI runs it
go test ./internal/dec -run '^$' -fuzz '^FuzzDecodeFrame$' -fuzztime 60s   # one target and one package per run
task diff                # vectors + oracle build + dumps + oracle/conformance tests
task compat              # ffmpeg/mpg123 compat grid, pcm gapless cross-check and the sample-level ffmpeg cross-decode of go-mp3's own streams, as CI runs it (fails if either is missing)
task quality -- <flags>  # full LAME comparison (lame or ffmpeg libmp3lame), report in tools/quality/out/
task quality:smoke       # harness end to end against lame plus the ffmpeg cross-check, as CI runs it
task quality:gate        # the lame-free regression gate CI runs
task quality:gate:update # refresh the committed baseline (deliberate, on amd64)
task throughput:gate     # encoder realtime-factor floors, as CI runs it
task speed -- <flags> <wav>...        # realtime factor and output sha256 per file and bitrate; -ref adds ffmpeg libmp3lame
task speed -- -check -corpus <dir>    # verify the committed output hashes against a local WAV corpus
```

CI runs the test, `noasm` and compat jobs on amd64 and arm64 (`ubuntu-24.04-arm`); the arm64 legs are the FMA and float-parity gate. For local arm64 runs, cross-compile the test binaries and run them on real arm64 hardware rather than under QEMU.

## Conventions

- Cut a feature branch from `main`, one PR per grouped unit. Scaffolding and rules (this file, linter config, CI, README) may commit straight to `main`; everything that changes behaviour or a public symbol goes through a PR.
- Squash-merge each PR with a Conventional Commits subject and the PR number appended (`feat(pcm): ... (#72)`); no merge commits.
- Lint config is `.golangci.yaml`, the shared standard of the codec family (gocritic with ruleguard, revive, errorlint, exhaustive with `default` counting as exhaustive, gocognit 50).
- Write idiomatic, current Go (range-over-int for counting loops and so on). A faithful port that is genuinely complex may carry a justified `//nolint:gocognit,gocyclo`.
- Comments explain why (the ISO clause, the minimp3 function, the fusion or determinism hazard being avoided). Match the existing density.
- Text style: no em or en dashes anywhere (code, comments, docs, commit messages); use commas, colons, parentheses or a plain hyphen.

## Review guidance

For CodeRabbit, Copilot and human reviewers.

Flag these, they are real defects here:

- Any break of the design rules above, above all a product feeding `+` or `-` without an explicit float conversion, a libm transcendental in `internal/enc`, or an `internal/enc` import of `internal/dec`.
- A change to production encoder code that moves the goldens outside a declared quality-tuning PR, or a quality-tuning PR without a before/after `task quality` summary.
- A change to a ported decoder unit without a matching oracle differential, or a differential that cannot fail.
- An allocation on the steady-state decode or encode path.
- A SIMD kernel without a parity test against its pure-Go reference, or one that changes output with `-tags noasm`.
- An exported API that diverges from the go-flac/go-opus/go-aac shape without a stated reason.
- A committed ISO vector, oracle dump or generated output.

Intentional, do not flag:

- Explicit `float32(a*b)` and `float64(a*b)` conversions that look redundant; they block FMA fusion.
- Hex-float literal tables in `internal/enc` instead of computed values; they are what keeps output cross-arch identical.
- `//nolint:gocognit,gocyclo` on faithful minimp3 ports and the rate loop.
- The `[40]` dimension of the `tail` memo in `chooseRegionsWithin`, kept equal to `pb` although its loop bounds keep the index within 24 (the `pb` and `prefixCost` first dimensions are the load-bearing ones).
- `math.Log`, `math.Exp` and similar in test files.
- Tests that skip when oracle dumps, vectors or external binaries are missing; CI sets the `MP3_REQUIRE_*` variables where it matters.
- Duplicated helpers (capped writer, decode limits) that also exist in sibling modules.
- Breaking changes to the exported API before v1.0.0 (see API stability), and the absence of deprecated aliases or shims for the old form.

## Next work

Encoder quality tuning against LAME. The README's quality snapshot shows go-mp3 level with or ahead of LAME on ViSQOL but about one PEAQ grade behind at 128 kbps, the signature of a psychoacoustic model that does not spend its bits where they matter rather than a coding-noise problem. Aim the tuning there. Every tuning PR re-runs the harness, reports the per-bitrate deltas in its description, re-freezes the encoder goldens and the quality baseline deliberately, and runs the arm64 leg.

The remaining encoder speed work is in the inner search, the quantizer and the analysis front end.

## Things that do not belong in the repo

- ISO conformance vectors (`testdata/vectors/`), the local WAV corpus (`testdata/corpus/`), oracle builds and dumps, fuzz corpora and harness output (`tools/quality/out/`).
- Planning documents (`docs/`), local assistant notes (`*.local.md`), and editor and agent state (`.serena/`, `.codegraph/`, `.superpowers/`).
- Build outputs (`*.test`, `*.exe`, profiles, coverage).
