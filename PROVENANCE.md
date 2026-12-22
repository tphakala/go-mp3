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
band widths (internal/enc/sfbtables.go), and Annex C Table 3-C.1 analysis
window (internal/enc/fbtables.go), plus the closed-form window and twiddle
definitions of Annex C section C.1.5.1. All of these are generated as exact
hex float literals, cross-checked against the decoder's independently derived
(minimp3/CC0) copies by the internal/dec `encx_` test suite, with no
third-party encoder source consulted at any point.

The quantizer (internal/enc/quantlines.go) is in-repo code: it evaluates the
ISO annex C power law in float32 with an error bound worked out there, and its
kernels are gated bit-identical against the in-repo reference. The 3/4 power it
starts from runs through `f32.AbsPow34` from github.com/tphakala/simd (MIT, same
author), a generic primitive. The pair costs of the gain search's lower bound
(internal/enc/pairbound.go) were fitted to the project's own coded spectra under
the costs of the Table B.7 codes.
The analysis filterbank, the MDCT, the alias reduction and the psychoacoustic
model are kernels generated
by internal/enc/kernelgen from descriptions written for this project after the
standard (ISO/IEC 11172-3 C.1.3, C.1.5.1 and the coefficients c of Table B.9)
and published papers:
the folding of the filterbank's matrixing into a 32-point DCT-III
(K. Konstantinides, IEEE Signal Processing Letters 1(2), 1994), the recursive
cosine transforms (B. G. Lee, IEEE Trans. ASSP 32(6), 1984; K. R. Rao and
P. Yip, Discrete Cosine Transform, 1990; S.-W. Lee, IEEE Trans. Circuits and
Systems II 48(10), 2001; V. Britanak and K. R. Rao, IEEE Signal Processing
Letters 8(2), 2001) and the time-domain aliasing form of the MDCT (J. Princen,
A. Johnson and A. Bradley, ICASSP 1987). Tests check them against the
standard's formulas and against the decoder's inverse transforms.
The psychoacoustic model is model 2 of ISO/IEC 11172-3 (D.2.4). Its kernels
combine the annex's tonality index and required ratio into one power, which
they evaluate as a polynomial fitted for this project, and take the predicted
phase from products of unit phasors instead of angles; the perceptual entropy is
J. D. Johnston's (IEEE JSAC 6(2), 1988). Tests check them against the annex's
formulas in float64. The Fourier transform is `f32.RealFFT` from
github.com/tphakala/simd, a generic primitive; the `noasm` build runs a pure-Go
form (internal/enc/fft.go) of the operation order that library documents, a
self-sorting radix-8 transform (C. Van Loan, Computational Frameworks for the
Fast Fourier Transform, 1992).

The encoder's outer loop (internal/enc/loop.go) adjusts every scalefactor
band whose quantization noise exceeds its allowed distortion and repeats the
rate loop, the distortion control (outer) loop Brandenburg describes ("MP3 and
AAC Explained", AES 17th International Conference, 1999). Its exact step
(raising a band by the scalefactor steps its quantization noise at the judged
pass's gain needs), its futile-pass rule, its patience stop and its escalation
cap are this project's own. No encoder source was consulted.

## Float parity fallback sites

Sites where Go cannot reproduce the oracle bit-exactly are listed here with
reasons and the measured tolerance actually required.

- `internal/dec/encx_mdct_test.go`, `TestEncMdctWindowMatchesDec`
  (Task 3): `enc.MDCTWindow` versus `gMdctWindow[0]` (float32), measured up
  to 2 ULP. minimp3's `g_mdct_window` literals are an 8-digit decimal
  transcription (`0.04361938f`), not a `math.Sin` call, so a
  handful of entries round to a different nearest float32 than a
  full-precision `sin(pi/36*(i+0.5))` computation does. Asserted within
  2 ULP.
