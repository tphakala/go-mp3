# Provenance

## Decoder

The decoder in internal/dec is a function-by-function port of minimp3
(https://github.com/lieff/minimp3), dedicated to the public domain under
CC0-1.0. The port is pinned to upstream commit:

    ea99364f61c14656440e8d77e9c233ccf3124633

The vendored copy at tools/oracle/minimp3.h is byte-identical to that
commit's file (sha256 recorded in minimp3.h.sha256 and checked on every
oracle build). Dump hooks live only in tools/oracle/hooks.patch and are
applied into a build-time copy; the decoder port derives from the
pristine pin.

The synthesis window loop and the DCT-II also have SSE2 (amd64) and NEON
(arm64) forms in internal/dec (synth_kernel_*, dct_kernel_*), derived from
the same pinned file's scalar paths (tools/oracle/minimp3.h:1595-1626 and
1367-1426) and not from its SIMD branches, whose DCT-II store stage rounds
differently, and gated bit-identical to the pure-Go port.

internal/dec/insync.go is this project's own addition, not derived from
minimp3 or any other decoder: it lets the public Decoder keep a frame that
continues the stream when non-frame bytes follow it. The port's functions are
unchanged by it. internal/dec/coldstart.go is likewise this project's own,
not derived from minimp3 or any other decoder: it lets the public Decoder
decode a short run of frames that minimp3 cannot confirm, such as a few
frames before a tag, several short streams back to back, or the single frame
of a stream followed by padding. It only finds the run and leaves the port
unchanged; to check a single frame it calls the port's side-information
reader read-only and computes the CRC-16 defined by ISO/IEC 11172-3.

internal/tag, which recognizes ID3v1, ID3v2, APEv2 and Lyrics3 tags, is this
project's own code, written from the public ID3 and Lyrics3 (id3.org) and
APEv2 (hydrogenaudio) format descriptions. minimp3_ex.h, which also strips
tags, is not vendored and was not consulted, nor was any tagging library.

## Oracle build

Differential gates compare against a harness built from the vendored pin
with exactly these flags (the compiler and flags are part of the pin):

    cc -O2 -ffp-contract=off -DMINIMP3_NO_SIMD -DMINIMP3_FLOAT_OUTPUT -DMP3DUMP

## Encoder

The encoder in internal/enc is an independent implementation from ISO/IEC
11172-3 and published literature. No LGPL, GPL, or field-of-use-restricted
codec source (LAME, Shine, dist10, libmad, mpg123, FFmpeg, Helix) is
consulted during its development. LAME, ffmpeg, and mpg123 binaries are
used only as black-box compatibility and quality references. The
`tools/quality` harness drives the `lame` binary or, as the reference
encoder, `ffmpeg`'s libmp3lame (and, when present, `ffmpeg` for resampling
plus the `visqol` and `peaq-odg` scorers) through
`os/exec` only; no source of any of them is consulted, and the harness
decodes both encoders' output through this project's own decoder. Its
metrics in `internal/quality` are independent implementations of standard
published definitions.

Its normative tables are transcribed directly from the standard: Table B.7
Huffman code tables (internal/enc/hufftables.go), Table B.8 scalefactor
band widths (internal/enc/sfbtables.go), Table B.9 alias-reduction c
coefficients converted to cs/ca (internal/enc/mdcttables.go), and Annex C
Table 3-C.1 analysis window (internal/enc/fbtables.go), plus the
closed-form window and twiddle definitions of Annex C section C.1.5.1. All
of these are generated as exact hex float literals, cross-checked against
the decoder's independently derived (minimp3/CC0) copies by the
internal/dec `encx_` test suite, with no third-party encoder source
consulted at any point.

The quantizer's line loop runs through `f64.QuantizePow34Bands` from
github.com/tphakala/simd (MIT, same author), a generic implementation of the
ISO annex C power law, gated bit-identical against the in-repo reference.
The filterbank's partial sums and matrixing and the long, start and stop block
MDCT's inner products run through `f64.VecMat` from the same library, a
generic row-vector times matrix product, with the ISO tables unchanged and the
result gated bit-identical against the in-repo reference.
The psychoacoustic model's FFT butterfly stages run through
`f64.ButterflyComplexStage` and its spreading convolutions through
`f64.VecMat` from the same library, a generic radix-2 stage and the same
row-vector times matrix product, with the twiddle and spreading tables
unchanged and the result gated bit-identical against the in-repo reference.
The model's tables use the published Zwicker Bark scale, Terhardt threshold in
quiet and Schroeder spreading function; weighting each line's tone threshold
by its Bark width, taking each partition's lowest line and anchoring a
full-scale sine at 106 dB SPL are this project's own choices.

`CoderFast`'s outer loop (internal/enc/loopfast.go) adjusts every scalefactor
band whose quantization noise exceeds its allowed distortion and repeats the
rate loop, the distortion control (outer) loop Brandenburg describes ("MP3 and
AAC Explained", AES 17th International Conference, 1999). Its batch sizing, its
exact step (raising a band by the scalefactor steps its quantization noise at
the judged pass's gain needs), its futile-pass rule, its patience stop and its
escalation cap are this project's own. No encoder source was consulted.

## Float parity fallback sites

Sites where Go cannot reproduce the oracle bit-exactly are listed here with
reasons and the measured tolerance actually required.

- `internal/dec/encx_mdct_test.go`, `TestEncAliasCoefficientsMatchDec`
  (Task 3): `enc.AliasCA[5..7]` versus `gAA[1][5..7]` (float32 magnitude),
  measured 1/9/20 ULP. ISO/IEC 11172-3 Table B.9 publishes the `c`
  coefficients to only 2-4 significant decimal digits (e.g. `c[7] =
  -0.0037`), while minimp3's `g_aa[1]` literals carry 8 significant digits
  directly (`0.00369997f`) rather than being computed from `c` at compile
  time. Re-deriving `ca = c/sqrt(1+c*c)` from the low-precision published
  `c` cannot recover minimp3's extra digits, so the smallest-magnitude
  coefficients drift beyond the 1 ULP a straight float64-to-float32 rounding
  difference would explain. Asserted within 20 ULP (the measured worst
  case), not 1.
- `internal/dec/encx_mdct_test.go`, `TestEncMdctWindowMatchesDec`
  (Task 3): `enc.MDCTWindow` versus `gMdctWindow[0]` (float32), measured up
  to 2 ULP. Same root cause: minimp3's `g_mdct_window` literals are an
  8-digit decimal transcription (`0.04361938f`), not a `math.Sin` call, so a
  handful of entries round to a different nearest float32 than a
  full-precision `sin(pi/36*(i+0.5))` computation does. Asserted within
  2 ULP.
