package pcm

import (
	"bytes"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	mp3 "github.com/tphakala/go-mp3"
)

// vectorPaths returns every ISO conformance vector under testdata/vectors,
// resolved relative to the pcm package directory the same way
// internal/dec's vectorPaths (conformance_test.go there) resolves
// testdata/fixtures. Fetched by scripts/fetch-vectors.sh and gitignored
// (ISO-copyrighted material is never committed).
func vectorPaths(t *testing.T) []string {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join("..", "testdata", "vectors", "*.bit"))
	if err != nil {
		t.Fatalf("globbing vectors: %v", err)
	}
	return matches
}

// requireVectors skips the test when no vectors are present locally, and
// fails loudly instead under MP3_REQUIRE_DUMPS: the same convention
// dumps_test.go and internal/dec's conformance_test.go already use, so a
// plain checkout (nothing fetched) is a quiet skip while oracle.yml (which
// fetches the corpus before running tests with MP3_REQUIRE_DUMPS=1) proves
// this coverage actually ran rather than silently reporting green on
// nothing.
func requireVectors(t *testing.T, vectors []string) {
	t.Helper()
	if len(vectors) > 0 {
		return
	}
	if os.Getenv("MP3_REQUIRE_DUMPS") != "" {
		t.Fatal("conformance vectors required but none found (run scripts/fetch-vectors.sh first)")
	}
	t.Skip("no conformance vectors found (run scripts/fetch-vectors.sh first)")
}

// vectorLayer decodes a vector's first frame with the low-level frame API
// and returns its Layer (1, 2, or 3, or 0 if no frame header was found at
// all). This is a runtime check rather than a duplicated static skip-list:
// internal/dec's layer1And2Vectors is the authoritative record of which
// vectors are Layer I/II only, built by inspection there, but re-deriving a
// second copy of that list here would drift the moment one side changed;
// asking the frame API directly for THIS vector's own bytes cannot drift.
func vectorLayer(t *testing.T, data []byte) int {
	t.Helper()
	d := mp3.NewDecoder()
	scratch := make([]float32, 1152*2)
	_, fi, err := d.DecodeFrame(data, scratch)
	if err != nil && !errors.Is(err, mp3.ErrUnsupported) {
		t.Fatalf("decoding vector's first frame: %v", err)
	}
	return fi.Layer
}

// streamingTruncatedTailOK lists ISO vectors whose raw bytes end in a
// syntactically valid MPEG frame header (correct sync, version, layer,
// bitrate, and sample-rate fields) whose declared length overruns the
// remaining bytes: a genuinely truncated final frame. mp3.DecodeFrame,
// called with the whole remaining buffer in one shot, treats this
// tolerantly (it reports no samples for it and stops, exactly as it does
// for any other unconfirmable tail); pcm.Decoder's streaming layer is
// deliberately stricter here (Task 6) and reports mp3.ErrCorruptStream,
// because at true end of stream there is no way to tell a legitimately
// short final frame from data lost in transit. This is the same "the Go
// behavior is the correct, safer one" principle Task 12's
// carry-forward note already establishes for reservoir-boundary
// truncation; TestStreamingConformance still requires that every sample
// pcm.Decoder DID emit before hitting that tail is bit-exact against the
// frame-API ground truth, so this only relaxes "must reach a clean EOF",
// never "must not corrupt anything." Verified against this repo's fetched
// vector corpus: every ISO vector in this set is a whole number of real
// audio frames (its Info().TotalSamples divides evenly by 1152/576) plus a
// short, non-contributing trailing header, so the emitted sample count is
// unaffected either way.
//
// Membership is a permission, not an assertion (requireAcceptableReadOutcome
// accepts a clean end from any vector), so an entry that no longer truncates
// must be removed rather than left as a silent licence. l3-nonstandard-big-iscf
// was such an entry: its 155-byte tail begins with a free-format header (bitrate
// index 0), whose length is not derivable, so the truncation verdict it used to
// get came from an unrelated header pattern 13 bytes deeper into the tail, not
// from a promised-but-cut frame. It now ends cleanly and is listed here no
// longer; a return to mp3.ErrCorruptStream there is a regression and fails.
var streamingTruncatedTailOK = map[string]bool{
	"l3-compl":    true,
	"l3-sin1k0db": true,
	"l3-nonstandard-compl-sideinfo-bigvalues": true,
	"l3-nonstandard-compl-sideinfo-blocktype": true,
	"l3-nonstandard-compl-sideinfo-size":      true,
}

// streamingFormatChangeOK lists ISO vectors whose stream changes its sample
// rate after the first audio frame: pcm.Decoder returns every sample of the first
// rate and then an error wrapping mp3.ErrUnsupported, where the frame API goes
// on in the new rate. TestStreamingConformance compares what Read emitted with
// the frame API's samples before the first frame of the other rate. A change of
// channel count is not an exception: pcm converts those frames to the first
// frame's layout (l3-he_mode switches between mono and stereo and decodes in
// full). Membership is a permission, but a listed vector that reads to a clean
// end fails, so an entry that no longer ends in the error must be removed.
var streamingFormatChangeOK = map[string]bool{
	"l3-nonstandard-he_44_48khz": true,
}

// streamingConstructionGap lists ISO vectors where pcm.NewDecoder fails
// wholesale, before a single sample is emitted, despite the frame API decoding
// real, oracle-verified audio from those same bytes: a known pcm.Decoder
// construction-robustness gap, not a missing ground truth. The map value is the
// exact interleaved sample count decodeAllFloat32ViaFrameAPI returns for that
// vector; skipOrFailConstructionError asserts both halves of the known state
// (NewDecoder fails with mp3.ErrCorruptStream, and the frame API's count matches
// the pinned value) before skipping, so a later fix that closes a gap makes the
// assertion fail loudly and forces the entry's removal rather than silently
// passing over a closed gap.
//
// It is currently empty. Its last entry, l3-nonstandard-big-iscf, had a first
// frame whose FrameBytes (a large leading FrameOffset plus its body) overran the
// steady decode window, so DecodeFrame locked onto a spurious sub-window sync and
// construction failed wholesale. The decodeWindow fix (a wide first-frame window)
// closed that gap: the vector now constructs and emits its two real frames
// bit-exact, and its trailing bytes read as a clean end: its tail's offset-0
// header is free-format and unsizable, so truncatedFrame reports no truncation
// and the vector is no longer in streamingTruncatedTailOK. Kept for the next
// vector that reopens a construction gap.
var streamingConstructionGap = map[string]int{}

// streamingNoAudioSkip lists ISO vectors this decoder's streaming layer
// correctly refuses to construct a Decoder for (mp3.ErrCorruptStream at
// NewDecoder, before any Read), each for a specific, verified reason: these
// never produce any usable audio in the first place, on either side, unlike
// streamingConstructionGap above. It is currently empty: every vector this
// decoder declines to construct that also has zero frame-API samples (the
// lone-Xing-tag vectors l3-nonstandard-vbrtag-{empty,noframes,only}, and
// several others with no decodable frame at all) is already handled by
// TestStreamingConformance's generic "frame API also finds nothing" skip
// path, so nothing currently needs an entry here. Kept for the next vector
// that does.
var streamingNoAudioSkip = map[string]string{}

// TestStreamingConformance decodes every Layer III ISO conformance vector
// through pcm.Decoder end-to-end (WithF32, so the comparison is exact
// float32 bits, not S16 quantization) and requires it to reproduce the
// low-level frame API's own decode of the same bytes (converted to the first
// frame's channel count, and cut at a change of sample rate, as pcm.Decoder
// documents; see decodeFramesViaFrameAPI): this is what proves
// the streaming/packing layer built on top of the verified frame API (see
// internal/dec's TestConformanceVectors) adds nothing of its own. Layer I/II
// vectors are skipped (outside this decoder's scope, like everywhere else
// in this repo). For the one tag-bearing (LAME) vector in the corpus, it
// additionally requires the emitted length to match the ISO .pcm reference
// exactly: the gapless-trim conformance gate TestGaplessTrim already checks,
// now proven at the streaming layer specifically.
func TestStreamingConformance(t *testing.T) {
	vectors := vectorPaths(t)
	requireVectors(t, vectors)

	for _, fx := range vectors {
		name := strings.TrimSuffix(filepath.Base(fx), ".bit")
		t.Run(name, func(t *testing.T) {
			checkStreamingConformance(t, fx, name)
		})
	}
}

// checkStreamingConformance is TestStreamingConformance's per-vector body,
// split out so each concern (construction-failure classification, the
// read-outcome check, the gapless window, the bit-exact comparison) is its
// own small, separately readable function.
func checkStreamingConformance(t *testing.T, fx, name string) {
	t.Helper()
	raw, err := os.ReadFile(fx)
	if err != nil {
		t.Fatalf("reading %s: %v", fx, err)
	}

	if layer := vectorLayer(t, raw); layer != 3 {
		t.Skipf("Layer %d content, outside this decoder's Layer III scope", layer)
	}

	// Independent ground truth: the frame-API decode of the same raw bytes,
	// tag frame excluded (decodeAllFloat32ViaFrameAPI, options_test.go), with
	// no assumed gapless trim (delay=padding=0 here). The real trim, when one
	// applies, is intersected in below from the streaming Decoder's own
	// gaplessStart/gaplessEnd rather than reconstructed from
	// Info().EncoderDelay/Padding, so it stays correct even for a
	// hypothetical vector whose total is unknown (where the tail is never
	// trimmed despite a nonzero EncoderPadding; see applyLAME in decoder.go).
	all, _, rateChanged := decodeFramesViaFrameAPI(t, raw)

	sd, cerr := NewDecoder(bytes.NewReader(raw), WithF32())
	if cerr != nil {
		skipOrFailConstructionError(t, name, cerr, len(all))
		return
	}

	gotBytes, rerr := io.ReadAll(sd)
	if streamingFormatChangeOK[name] {
		if !rateChanged || !errors.Is(rerr, mp3.ErrUnsupported) {
			t.Fatalf("ReadAll = %v (frame API rate change: %v), want an error wrapping mp3.ErrUnsupported at the sample rate change: "+
				"remove the streamingFormatChangeOK entry for %s if it no longer applies", rerr, rateChanged, name)
		}
		t.Logf("streaming decode ended at the sample rate change with %v; requiring every sample before it to be bit-exact", rerr)
	} else {
		requireAcceptableReadOutcome(t, name, rerr)
		if rateChanged {
			t.Fatalf("the frame API changes sample rate in %s but the decode ended with %v: list it in streamingFormatChangeOK", name, rerr)
		}
	}
	got := float32BytesFromLE(t, gotBytes)

	want := gaplessTrim(all, sd)
	assertF32Equal(t, got, want, "streaming decode vs frame-API ground truth")

	if sd.info.EncoderDelay == 0 && sd.info.EncoderPadding == 0 {
		return // no gapless trim on this vector: nothing further to check
	}
	checkPCMReferenceLength(t, name, sd.info.Channels, len(want)/sd.info.Channels)
}

// skipOrFailConstructionError classifies a NewDecoder failure: either a
// documented exception (streamingNoAudioSkip), a case where the frame API
// finds no audio either (an acceptable skip), or an unexpected failure the
// frame API disagrees with (a hard failure).
func skipOrFailConstructionError(t *testing.T, name string, cerr error, frameAPISamples int) {
	t.Helper()
	if wantSamples, ok := streamingConstructionGap[name]; ok {
		if !errors.Is(cerr, mp3.ErrCorruptStream) {
			t.Fatalf("NewDecoder = %v, want mp3.ErrCorruptStream: the documented construction gap for %s "+
				"no longer reproduces; remove its streamingConstructionGap entry", cerr, name)
		}
		if frameAPISamples != wantSamples {
			t.Fatalf("frame API found %d samples for %s, want the pinned %d: streamingConstructionGap's "+
				"count is stale, update or remove the entry", frameAPISamples, name, wantSamples)
		}
		t.Skipf("known pcm.Decoder construction-robustness gap (%v): the frame API finds %d real, "+
			"oracle-verified samples here that NewDecoder currently discards wholesale; tracked as a Task 6 follow-up, not a missing ground truth",
			cerr, frameAPISamples)
	}
	if reason, ok := streamingNoAudioSkip[name]; ok {
		t.Skipf("streaming construction declined (%v): %s", cerr, reason)
	}
	if !errors.Is(cerr, mp3.ErrCorruptStream) || frameAPISamples != 0 {
		t.Fatalf("NewDecoder: %v (frame API found %d samples in the same bytes)", cerr, frameAPISamples)
	}
	t.Skipf("streaming construction declined (%v); the frame API finds no audio here either", cerr)
}

// requireAcceptableReadOutcome fails the test on any ReadAll error that is
// not the documented truncated-tail policy (streamingTruncatedTailOK) for
// this vector, and logs (rather than silently accepting) the ones that are.
func requireAcceptableReadOutcome(t *testing.T, name string, rerr error) {
	t.Helper()
	if rerr == nil {
		return
	}
	if !errors.Is(rerr, mp3.ErrCorruptStream) || !streamingTruncatedTailOK[name] {
		t.Fatalf("ReadAll: %v", rerr)
	}
	t.Logf("streaming decode ended with %v (a stricter-than-the-frame-API truncated-final-frame policy, Task 6); "+
		"still requiring every sample decoded before that point to be bit-exact", rerr)
}

// gaplessTrim narrows all (the untrimmed frame-API ground truth) to
// sd's own [gaplessStart, gaplessEnd) window, in interleaved sample
// positions, so the comparison mirrors exactly the trim sd applied.
func gaplessTrim(all []float32, sd *Decoder) []float32 {
	channels := sd.info.Channels
	lo := int(sd.gaplessStart) * channels
	hi := len(all)
	if sd.gaplessEnd != math.MaxUint64 {
		if ge := int(sd.gaplessEnd) * channels; ge < hi {
			hi = ge
		}
	}
	if lo > hi {
		lo = hi
	}
	return all[lo:hi]
}

// checkPCMReferenceLength requires a tag-bearing vector's emitted
// per-channel sample count to match its ISO .pcm reference exactly, when
// the reference was fetched. Only the length is checked (not sample
// values): the value-level check already ran, bit-exact, against the
// frame-API ground truth above; this additionally anchors that ground
// truth's gapless-trimmed length to the independent ISO reference, the
// same invariant TestGaplessTrim (gapless_test.go) checks for this vector
// through pcm.Decoder alone, now cross-checked at the streaming layer.
// Honors the MP3_REQUIRE_DUMPS convention: skip when the reference is
// absent, fail loudly when the corpus was supposed to be fetched.
func checkPCMReferenceLength(t *testing.T, name string, channels, gotPerChannel int) {
	t.Helper()
	refPath := filepath.Join("..", "testdata", "vectors", name+".pcm")
	fi, err := os.Stat(refPath)
	if err != nil {
		if os.IsNotExist(err) {
			if os.Getenv("MP3_REQUIRE_DUMPS") != "" {
				t.Fatalf("required .pcm reference missing for tag-bearing vector %s: %s", name, refPath)
			}
			t.Skipf(".pcm reference not found for tag-bearing vector %s (run scripts/fetch-vectors.sh first): %s", name, refPath)
		}
		t.Fatalf("stat %s: %v", refPath, err)
	}

	const bytesPerSample = 2 // ISO references are 16-bit PCM
	refBytes := fi.Size()
	if refBytes%(bytesPerSample*int64(channels)) != 0 {
		t.Fatalf("reference %s size %d is not a whole number of %d-channel samples", refPath, refBytes, channels)
	}
	refPerChannel := refBytes / (bytesPerSample * int64(channels))
	if int64(gotPerChannel) != refPerChannel {
		t.Errorf("streaming decode emitted %d samples/channel, want %d (ISO .pcm reference, gapless applied)",
			gotPerChannel, refPerChannel)
	}
}
