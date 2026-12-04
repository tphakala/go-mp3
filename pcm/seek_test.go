package pcm

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	mp3 "github.com/tphakala/go-mp3"
	"github.com/tphakala/go-mp3/internal/tag/tagtest"
)

const (
	// sine44sVBR is a real VBR stream (Xing tag with a TOC; frame sizes vary
	// from 104 to 626 bytes), 44.1 kHz stereo, with a LAME gapless window.
	sine44sVBR = fixturesDir + "/sine44s_vbr.mp3"
	// sine44s128 is an Info-tag (CBR) stream, 44.1 kHz stereo, with a LAME
	// gapless window.
	sine44s128 = fixturesDir + "/sine44s_128.mp3"
	// sine44s32 is a tag-less CBR stream, 16 kHz (MPEG2) stereo, 144-byte
	// frames and no gapless trim.
	sine44s32 = fixturesDir + "/sine44s_32.mp3"
	// sine44sFree is a free-format stream (Xing/LAME tag, but audio frames carry
	// no bitrate index) at 44.1 kHz stereo. Its frames cannot be sized from their
	// headers, so the seek frame-header walk cannot position it.
	sine44sFree = fixturesDir + "/sine44s_free168.mp3"
)

// seekFraction names a fractional position in a stream for the seek tests.
type seekFraction struct {
	name     string
	num, den int64
}

// seekFractions are the fractional seek targets the seek tests share.
var seekFractions = []seekFraction{
	{"quarter", 1, 4},
	{"midpoint", 1, 2},
	{"three-quarter", 3, 4},
}

// readAllFloat32 decodes the whole stream r with WithF32 and
// returns the playable (gapless-trimmed) samples plus the stream's channel
// count and per-channel total. It is the ground truth a post-seek decode is
// compared against.
func readAllFloat32(t *testing.T, r io.Reader) (samples []float32, channels int, total int64) {
	t.Helper()
	d, err := NewDecoder(r, WithF32())
	if err != nil {
		t.Fatalf("NewDecoder(WithF32): %v", err)
	}
	b, err := io.ReadAll(d)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	return float32BytesFromLE(t, b), d.Info().Channels, int64(d.Info().TotalSamples)
}

// TestSeekToSampleWithTOC seeks each of a TOC-carrying VBR stream, an Info-tag
// CBR stream, and a tag-less CBR stream to several fractional positions, and
// asserts the decoder lands on exactly the requested sample and that every
// sample it then emits is bit-exact float32 equal to decoding the whole stream
// from the start and slicing from that sample. Fractional targets land
// mid-frame, so this also exercises the intra-frame leading-sample drop. The
// VBR fixture is the demanding case (a byte-based TOC map is only approximate
// for it); the CBR fixtures exercise the proportional/tag-less paths, which
// must land bit-exact too.
func TestSeekToSampleWithTOC(t *testing.T) {
	for _, fixture := range []string{sine44sVBR, sine44s128, sine44s32} {
		t.Run(fixture, func(t *testing.T) {
			whole, ch, total := readAllFloat32(t, mustOpen(t, fixture))
			if total == 0 {
				t.Fatalf("%s has no known TotalSamples; the seek test needs one", fixture)
			}

			for _, tc := range seekFractions {
				t.Run(tc.name, func(t *testing.T) {
					target := total * tc.num / tc.den

					f := mustOpen(t, fixture)
					d, err := NewDecoder(f, WithF32())
					if err != nil {
						t.Fatalf("NewDecoder(WithF32): %v", err)
					}
					landed, err := d.SeekToSample(target)
					if err != nil {
						t.Fatalf("SeekToSample(%d): %v", target, err)
					}
					if landed != target {
						t.Fatalf("SeekToSample landed on %d, want %d", landed, target)
					}

					gotBytes, err := io.ReadAll(d)
					if err != nil {
						t.Fatalf("ReadAll after seek: %v", err)
					}
					assertF32Equal(t, float32BytesFromLE(t, gotBytes), whole[target*int64(ch):],
						fmt.Sprintf("post-seek decode at %d", target))
				})
			}
		})
	}
}

// frameStarts returns the offset of every complete frame in b, walking frame
// headers from offset 0 until one does not size or runs past the end.
func frameStarts(b []byte) []int {
	var offs []int
	for p := 0; ; {
		l, ok := frameLength(b[p:])
		if !ok || p+l > len(b) {
			return offs
		}
		offs = append(offs, p)
		p += l
	}
}

// noSampleRun returns two copies of the first frame of stream that, decoded
// back to back by a fresh frame decoder, both yield no samples: the frame's
// main data starts further back in the bit reservoir than one such frame can
// supply.
func noSampleRun(t *testing.T, stream []byte) []byte {
	t.Helper()
	offs := frameStarts(stream)
	pcm := make([]float32, 1152*2)
	for i := range len(offs) - 1 {
		frame := stream[offs[i]:offs[i+1]]
		run := slices.Concat(frame, frame)
		d := mp3.NewDecoder()
		n1, fi, err := d.DecodeFrame(run, pcm)
		if err != nil || fi.Layer != 3 || n1 != 0 {
			continue
		}
		n2, fi2, err := d.DecodeFrame(run[fi.FrameBytes:], pcm)
		if err == nil && fi2.Layer == 3 && n2 == 0 {
			return run
		}
	}
	t.Fatal("no frame in the stream decodes to no samples twice in a row")
	return nil
}

// seekReadF32 seeks a fresh WithF32 decoder over src to target and returns the
// sample it landed on and every sample Read emits after it, failing the test on
// any error.
func seekReadF32(t *testing.T, src io.Reader, target int64) (landed int64, out []float32) {
	t.Helper()
	d, err := NewDecoder(src, WithF32())
	if err != nil {
		t.Fatalf("NewDecoder(WithF32): %v", err)
	}
	landed, err = d.SeekToSample(target)
	if err != nil {
		t.Fatalf("SeekToSample(%d): %v", target, err)
	}
	b, err := io.ReadAll(d)
	if err != nil {
		t.Fatalf("ReadAll after SeekToSample(%d): %v", target, err)
	}
	return landed, float32BytesFromLE(t, b)
}

// TestSeekAfterLeadingGarbage prefixes a tag-less CBR stream and a Xing+LAME
// stream with leading garbage (no sync word), short enough that the first
// frame is found in the first search window and long enough that it is not
// (the decoder discards most of that window before it finds the frame). The
// frame-header walk must start at the first real frame, so the CBR estimate,
// the landing and the output equal the clean stream's.
func TestSeekAfterLeadingGarbage(t *testing.T) {
	for _, fixture := range []string{sine44s32, sine44s128} {
		raw := readFixture(t, fixture)
		whole, ch, total := readAllFloat32(t, bytes.NewReader(raw))
		if total == 0 {
			t.Fatalf("%s has no known TotalSamples; the seek test needs one", fixture)
		}
		// Zero bytes carry no frame sync; a leading ID3v2 tag is skipped before
		// the search starts.
		for _, lead := range []struct {
			name  string
			bytes []byte
		}{
			{"garbage 1000", make([]byte, 1000)},
			{"garbage 32768", make([]byte, 2*resyncWindowBytes)},
			{"id3v2 then garbage 32768", slices.Concat(tagtest.ID3v2(1000, false), make([]byte, 2*resyncWindowBytes))},
		} {
			stream := slices.Concat(lead.bytes, raw)
			for _, tc := range seekFractions {
				t.Run(fmt.Sprintf("%s/%s/%s", fixture, lead.name, tc.name), func(t *testing.T) {
					target := total * tc.num / tc.den
					d, err := NewDecoder(bytes.NewReader(stream))
					if err != nil {
						t.Fatalf("NewDecoder: %v", err)
					}
					if got := int64(d.Info().TotalSamples); got != total {
						t.Fatalf("TotalSamples with leading garbage = %d, want %d", got, total)
					}
					landed, got := seekReadF32(t, bytes.NewReader(stream), target)
					if landed != target {
						t.Fatalf("SeekToSample landed on %d, want %d", landed, target)
					}
					assertF32Equal(t, got, whole[target*int64(ch):],
						fmt.Sprintf("post-seek decode after leading garbage at %d", target))
				})
			}
		}
	}
}

// TestSeekLeadingNoSampleFrames covers streams whose first frames decode to no
// samples because their main data lies in a bit reservoir the stream does not
// carry (a stream cut from a longer one). Read emits nothing for them, and the
// seek timeline must agree: SeekToSample(s) lands on Read's sample s, bit for
// bit, and an exact TotalSamples equals what Read emits.
func TestSeekLeadingNoSampleFrames(t *testing.T) {
	plain128 := plainCBRFrames(t, sine44s128)
	cut5 := plain128[frameStarts(plain128)[5]:] // 2 leading no-sample frames

	// The tagged stream with its first audio frame removed: the next frame
	// relies on the reservoir, and the Info frame count is rewritten to the
	// frames that remain, so the total is exact and the LAME window applies.
	tagged := readFixture(t, sine44s128)
	audio := len(tagged) - len(plain128) // offset of the first audio frame
	tagOffs := frameStarts(tagged[audio:])
	cutTagged := slices.Concat(tagged[:audio], tagged[audio+tagOffs[1]:])
	cutTagged = setInfoFrameCount(t, cutTagged, uint32(len(tagOffs)-1)) //nolint:gosec // G115: a fixture's frame count.

	// The same stream with junk inserted after its leading no-sample frame.
	leadEnd := audio + frameStarts(cutTagged[audio:])[1]
	gapAfterLead := slices.Concat(cutTagged[:leadEnd], tagtest.Filler(1000), cutTagged[leadEnd:])

	rows := []struct {
		name   string
		stream []byte
	}{
		{"tagless 16 kHz, 1 lead frame", plainCBRFrames(t, sine44s32)},
		{"44.1 kHz cut at frame 5, 2 lead frames", cut5},
		{"xing and lame, first audio frame removed", cutTagged},
		// Two no-sample frames confirmed on their own before a tag, then junk
		// and the real stream: the anchor must move to the real stream.
		{"lead run, tag and junk before the stream", slices.Concat(
			cut5[:frameStarts(cut5)[2]], tagtest.ID3v1(), tagtest.Filler(20000), plain128)},
		// Two no-sample frames of another format with the stream right behind
		// them, no byte between: the anchor must move to the stream, whose
		// frame size and samples per frame differ.
		{"lead run of another format directly before the stream", slices.Concat(
			noSampleRun(t, plainCBRFrames(t, sine44s32)), plain128)},
		// A frame count and LAME window, one leading no-sample frame, then junk
		// before the rest: the frame left behind when the anchor moves leaves
		// the exact total and the gapless window too.
		{"xing and lame, lead frame, then junk before the stream", gapAfterLead},
	}
	for _, row := range rows {
		for _, garbageLen := range []int{0, 1000} {
			t.Run(fmt.Sprintf("%s/garbage %d", row.name, garbageLen), func(t *testing.T) {
				stream := slices.Concat(make([]byte, garbageLen), row.stream)
				d, err := NewDecoder(bytes.NewReader(stream), WithF32())
				if err != nil {
					t.Fatalf("NewDecoder: %v", err)
				}
				b, err := io.ReadAll(d)
				if err != nil {
					t.Fatalf("ReadAll: %v", err)
				}
				whole, ch := float32BytesFromLE(t, b), d.Info().Channels
				emitted := int64(len(whole) / ch)
				if got := int64(d.Info().TotalSamples); got != emitted {
					t.Fatalf("TotalSamples = %d, want %d (what Read emits)", got, emitted)
				}
				spf := int64(samplesPerFrame(d.Info().SampleRate))
				for _, s := range []int64{0, 1, spf - 1, spf, emitted / 2, emitted - 1} {
					landed, got := seekReadF32(t, bytes.NewReader(stream), s)
					if landed != s {
						t.Fatalf("SeekToSample(%d) landed on %d", s, landed)
					}
					assertF32Equal(t, got, whole[s*int64(ch):], fmt.Sprintf("post-seek decode at %d", s))
				}
			})
		}
	}
}

// TestRunOnAfterReanchoredCount puts one frame of the stream's format right
// behind the counted frames of a stream whose count was written for the frames
// after a no-sample lead frame and junk (so the anchor moved and the count end
// moved with it). Read plays the frame, and SeekToSample at and past the count
// lands where Read ends and reads what Read reads: a count end left in the old
// timeline would look one frame too far, find nothing there and stop at the
// first clip's gapless end.
func TestRunOnAfterReanchoredCount(t *testing.T) {
	plain128 := plainCBRFrames(t, sine44s128)
	tagged := readFixture(t, sine44s128)
	audio := len(tagged) - len(plain128)
	tagOffs := frameStarts(tagged[audio:])
	cutTagged := slices.Concat(tagged[:audio], tagged[audio+tagOffs[1]:])
	cutTagged = setInfoFrameCount(t, cutTagged, uint32(len(tagOffs)-1)) //nolint:gosec // G115: a fixture's frame count.
	leadEnd := audio + frameStarts(cutTagged[audio:])[1]
	gapAfterLead := slices.Concat(cutTagged[:leadEnd], tagtest.Filler(1000), cutTagged[leadEnd:])
	frames := frameStarts(plain128)
	stream := slices.Concat(gapAfterLead, plain128[frames[10]:frames[11]])

	d, err := NewDecoder(bytes.NewReader(stream), WithF32())
	if err != nil {
		t.Fatalf("NewDecoder: %v", err)
	}
	b, err := io.ReadAll(d)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	whole, ch := float32BytesFromLE(t, b), d.Info().Channels
	emitted, total := int64(len(whole)/ch), int64(d.Info().TotalSamples)
	if spf := int64(samplesPerFrame(d.Info().SampleRate)); emitted < total+spf {
		t.Fatalf("Read emits %d samples, want the %d counted plus the frame behind them (at least %d)", emitted, total, total+spf)
	}
	for _, s := range []int64{total - 10, total, total + 500, emitted - 1, emitted, emitted + 10} {
		landed, got := seekReadF32(t, bytes.NewReader(stream), s)
		if want := min(s, emitted); landed != want {
			t.Fatalf("SeekToSample(%d) landed on %d, want %d (emitted %d, counted %d)", s, landed, want, emitted, total)
		}
		assertF32Equal(t, got, whole[landed*int64(ch):], fmt.Sprintf("post-seek decode at %d", s))
	}
}

// TestSeekPastCountWithTrailerClamps follows the counted frames of a Xing/Info
// stream with something that is not a frame of the stream (a tag, junk,
// padding): a seek to or past the count lands at the count, and the next read
// is io.EOF, as it did before frames could follow a count. The Info frame is
// kept with and without its LAME extension, so the gapless window and the
// count alone both take the clamp. With the window, a Read to the end decides
// it before the seek; without, only the seek's header walk does.
func TestSeekPastCountWithTrailerClamps(t *testing.T) {
	tagged := readFixture(t, sine44s128) // Info and LAME tag
	xingOnly := bytes.Clone(tagged)
	info := bytes.Index(xingOnly, []byte("Info"))
	copy(xingOnly[info+bytes.Index(xingOnly[info:], []byte("LAME")):], "XXXX")
	for _, src := range []struct {
		name string
		data []byte
	}{{"info and lame", tagged}, {"info only", xingOnly}} {
		for _, trailer := range []struct {
			name string
			data []byte
		}{
			{"id3v1 tag", tagtest.ID3v1()},
			{"one junk byte", []byte{0x55}},
			{"zero padding", make([]byte, 20<<10)},
		} {
			stream := slices.Concat(src.data, trailer.data)
			for _, readFirst := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/read first %v", src.name, trailer.name, readFirst), func(t *testing.T) {
					d, err := NewDecoder(bytes.NewReader(stream))
					if err != nil {
						t.Fatal(err)
					}
					total := int64(d.Info().TotalSamples)
					if readFirst {
						if _, err := readAllFromDecoder(d); err != nil {
							t.Fatalf("Read: %v", err)
						}
					}
					for _, target := range []int64{total, total + 500, math.MaxInt64} {
						if landed, err := d.SeekToSample(target); err != nil || landed != total {
							t.Fatalf("SeekToSample(%d) = (%d, %v), want (%d, nil)", target, landed, err, total)
						}
						if rest, err := readAllFromDecoder(d); err != nil || len(rest) != 0 {
							t.Fatalf("Read after SeekToSample(%d) = %d bytes, err %v; want a clean end", target, len(rest), err)
						}
					}
				})
			}
		}
	}
}

// TestSeekEstimatedTotalIsNotTheEnd pins that a byte-length estimate of
// TotalSamples never ends a seek: without a frame count the walk finds where
// the frames end, so a seek lands on min(target, emitted) whether the
// estimate is low or high, and the output equals Read's tail.
func TestSeekEstimatedTotalIsNotTheEnd(t *testing.T) {
	plain128 := plainCBRFrames(t, sine44s128)

	// Frame 0 padded by one byte: dividing by its size undercounts, dividing
	// by the nominal frame size does not.
	paddedFirst := slices.Clone(plain128)
	first := frameStarts(paddedFirst)[1]
	paddedFirst[2] |= 0x02 // padding bit
	paddedFirst = slices.Concat(paddedFirst[:first], []byte{0}, paddedFirst[first:])

	// One 320 kbps frame, then the 128 kbps stream: the estimate divides by the
	// large first frame and comes out far below what Read emits.
	plain320 := plainCBRFrames(t, fixturesDir+"/sine44s_320.mp3")
	bigFirst := slices.Concat(plain320[:frameStarts(plain320)[1]], plain128)

	rows := []struct {
		name       string
		stream     []byte
		exactTotal bool
	}{
		{"padded first frame", paddedFirst, true},
		{"trailing junk", slices.Concat(plain128, tagtest.Filler(5000)), false},
		{"large first frame", bigFirst, false},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			whole, ch, est := readAllFloat32(t, bytes.NewReader(row.stream))
			emitted := int64(len(whole) / ch)
			if row.exactTotal && est != emitted {
				t.Fatalf("TotalSamples = %d, want %d (what Read emits)", est, emitted)
			}
			for _, s := range []int64{emitted - 1153, emitted - 1, emitted, est, est + 500} {
				landed, got := seekReadF32(t, bytes.NewReader(row.stream), s)
				if want := min(s, emitted); landed != want {
					t.Fatalf("SeekToSample(%d) landed on %d, want %d (estimate %d, emitted %d)", s, landed, want, est, emitted)
				}
				assertF32Equal(t, got, whole[landed*int64(ch):], fmt.Sprintf("post-seek decode at %d", s))
			}
		})
	}
}

// TestSeekUnknownPositionUnsupported pins that a source that implements
// io.Seeker but cannot report its position is treated as not seekable:
// SeekToSample returns ErrSeekUnsupported without touching it, no length is
// estimated, and the decoder stays usable.
func TestSeekUnknownPositionUnsupported(t *testing.T) {
	raw := readFixture(t, sine44s32)
	want := decodeAllBytes(t, readerOnly{bytes.NewReader(raw)})

	// A source whose every Seek fails, as on a pipe *os.File.
	d, err := NewDecoder(&gateSeeker{rs: bytes.NewReader(raw), fail: true})
	if err != nil {
		t.Fatalf("NewDecoder: %v", err)
	}
	if got := d.Info().TotalSamples; got != 0 {
		t.Fatalf("TotalSamples = %d, want 0 (length unknown)", got)
	}
	if _, err := d.SeekToSample(1000); !errors.Is(err, ErrSeekUnsupported) {
		t.Fatalf("SeekToSample = %v, want ErrSeekUnsupported", err)
	}
	got, err := readAllFromDecoder(d)
	if err != nil {
		t.Fatalf("Read after the refused seek: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("decode after the refused seek: %d bytes, want %d equal to a clean decode", len(got), len(want))
	}
}

// restoreFailSeeker fails every io.SeekStart after the first once armed, so the
// first seek of a header walk succeeds and putting the source back fails.
type restoreFailSeeker struct {
	rs     io.ReadSeeker
	armed  bool
	starts int
}

func (r *restoreFailSeeker) Read(p []byte) (int, error) { return r.rs.Read(p) }

func (r *restoreFailSeeker) Seek(offset int64, whence int) (int64, error) {
	if r.armed && whence == io.SeekStart {
		r.starts++
		if r.starts > 1 {
			return 0, errInjectedSeek
		}
	}
	return r.rs.Seek(offset, whence)
}

// TestSeekUnsupportedRestoreFailureLatches pins that when SeekToSample returns
// ErrSeekUnsupported (a free-format stream) but cannot put the source back
// where its walk found it, it reports and latches that failure instead of
// letting Read continue from the moved source.
func TestSeekUnsupportedRestoreFailureLatches(t *testing.T) {
	src := &restoreFailSeeker{rs: bytes.NewReader(readFixture(t, sine44sFree))}
	d, err := NewDecoder(src)
	if err != nil {
		t.Fatalf("NewDecoder: %v", err)
	}
	src.armed = true
	if _, err := d.SeekToSample(5000); err == nil || errors.Is(err, ErrSeekUnsupported) {
		t.Fatalf("SeekToSample = %v, want the restore failure", err)
	}
	var scratch [64]byte
	if _, err := d.Read(scratch[:]); !errors.Is(err, errInjectedSeek) {
		t.Fatalf("Read after the failed restore = %v, want the latched restore failure", err)
	}
}

// TestSeekToSampleClamp asserts that seeking to or past the known playable
// length lands at the stream end (returning the total) and that the next read
// reports a clean io.EOF.
func TestSeekToSampleClamp(t *testing.T) {
	_, _, total := readAllFloat32(t, mustOpen(t, sine44sVBR))

	for _, target := range []int64{total, total + 1, total + 100000} {
		f := mustOpen(t, sine44sVBR)
		d, err := NewDecoder(f)
		if err != nil {
			t.Fatalf("NewDecoder: %v", err)
		}
		landed, err := d.SeekToSample(target)
		if err != nil {
			t.Fatalf("SeekToSample(%d): %v", target, err)
		}
		if landed != total {
			t.Fatalf("SeekToSample(%d) landed on %d, want %d (the total)", target, landed, total)
		}
		var scratch [64]byte
		if n, err := d.Read(scratch[:]); n != 0 || !errors.Is(err, io.EOF) {
			t.Fatalf("post-clamp Read = (%d, %v), want (0, io.EOF)", n, err)
		}
	}
}

// TestSeekNonSeekableSource asserts a bare (non-Seeker) source reports
// ErrSeekUnsupported and, being an argument/capability error, leaves the
// decoder usable for further reads.
func TestSeekNonSeekableSource(t *testing.T) {
	raw := readFixture(t, sine48mono128)
	d, err := NewDecoder(readerOnly{bytes.NewReader(raw)})
	if err != nil {
		t.Fatalf("NewDecoder: %v", err)
	}
	if _, err := d.SeekToSample(1000); !errors.Is(err, ErrSeekUnsupported) {
		t.Fatalf("SeekToSample on a non-seeker = %v, want ErrSeekUnsupported", err)
	}
	// The decoder must remain readable: the capability error touched no state.
	var scratch [16]byte
	if _, err := d.Read(scratch[:]); err != nil {
		t.Fatalf("Read after ErrSeekUnsupported = %v, want the decoder still usable", err)
	}
}

// TestSeekNegative asserts a negative index reports ErrInvalidSeek without
// poisoning the decoder.
func TestSeekNegative(t *testing.T) {
	raw := readFixture(t, sine48mono128)
	d, err := NewDecoder(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("NewDecoder: %v", err)
	}
	if _, err := d.SeekToSample(-1); !errors.Is(err, ErrInvalidSeek) {
		t.Fatalf("SeekToSample(-1) = %v, want ErrInvalidSeek", err)
	}
	var scratch [16]byte
	if _, err := d.Read(scratch[:]); err != nil {
		t.Fatalf("Read after ErrInvalidSeek = %v, want the decoder still usable", err)
	}
}

// TestSeekOverflowSaturates models a state that reaches the rawTarget
// addition with the length clamp bypassed: a stream with a real LAME encoder
// delay (gaplessStart > 0) whose total length could not be determined
// (TotalSamples == 0, here because the source refuses SeekEnd so the CBR probe
// fails). A stream whose frames run on past an exact count reaches it too. Seeking math.MaxInt64 then computes sampleIndex + gaplessStart, which
// overflows int64 to a negative rawTarget; without the saturation guard that
// negative target drives a negative slice index panic during priming. The guard
// must saturate instead, so the frame walk runs to EOF and the seek lands at the
// true stream end.
//
// gaplessStart and the unknown length are forced here (white-box) because the
// only stream that reaches this state naturally is a LAME-delay stream whose
// Xing tag omits the frame count and whose length cannot be probed; no fixture
// carries that combination.
func TestSeekOverflowSaturates(t *testing.T) {
	raw := readFixture(t, sine44s32) // tagless CBR, header-walkable, 58 frames
	full, ch, _ := readAllFloat32(t, bytes.NewReader(raw))
	const forcedDelay = 576

	d, err := NewDecoder(noLenSeeker{bytes.NewReader(raw)})
	if err != nil {
		t.Fatalf("NewDecoder: %v", err)
	}
	if d.info.TotalSamples != 0 {
		t.Fatalf("precondition: TotalSamples = %d, want 0 (unknown length)", d.info.TotalSamples)
	}
	d.gaplessStart = forcedDelay // model a LAME head delay on an unknown-length stream

	landed, err := d.SeekToSample(math.MaxInt64)
	if err != nil {
		t.Fatalf("SeekToSample(MaxInt64): %v", err)
	}
	wantEnd := int64(len(full)/ch) - forcedDelay // true end, less the forced head delay
	if landed != wantEnd {
		t.Fatalf("landed = %d, want %d (the true stream end)", landed, wantEnd)
	}
	// The same saturated target again, now over a warmed walk that resumes at the
	// EOF frame the first one stopped on: it must land identically.
	if again, aerr := d.SeekToSample(math.MaxInt64); aerr != nil || again != wantEnd {
		t.Fatalf("repeat SeekToSample(MaxInt64) = (%d, %v), want (%d, nil)", again, aerr, wantEnd)
	}
	var scratch [16]byte
	if n, rerr := d.Read(scratch[:]); n != 0 || !errors.Is(rerr, io.EOF) {
		t.Fatalf("post-seek Read = (%d, %v), want (0, io.EOF)", n, rerr)
	}
}

// TestSeekOverflowSaturatesFromParsedTags reaches the same saturate guard as
// TestSeekOverflowSaturates above, but with every precondition established by
// the decoder's own parsing rather than by assigning gaplessStart directly: the
// head delay comes from the fixture's real LAME extension, and the length stays
// unknown because the Info tag's frame count is zeroed (as in
// TestGaplessHeadOnlyTrim) and the source refuses SeekEnd, so the CBR fallback
// cannot supply one either. That is what the white-box test cannot show, and why
// both are kept: the overflow state is reachable through the public API alone,
// from bytes a real encoder could emit.
func TestSeekOverflowSaturatesFromParsedTags(t *testing.T) {
	mod := zeroInfoFrameCount(t, readFixture(t, sine48mono128))

	// Ground truth for the landing point: the walk's !reached branch reports
	// avail*spf - gaplessStart, which is exactly the playable sample count of this
	// head-trimmed, tail-open stream.
	full, ch, total := readAllFloat32(t, noLenSeeker{bytes.NewReader(mod)})
	if total != 0 {
		t.Fatalf("precondition: TotalSamples = %d, want 0 (zeroed frame count, no length probe)", total)
	}

	d, err := NewDecoder(noLenSeeker{bytes.NewReader(mod)}, WithF32())
	if err != nil {
		t.Fatalf("NewDecoder(WithF32): %v", err)
	}
	// The three preconditions of the overflow branch, every one of them parsed
	// rather than set: seekable (else SeekToSample reports ErrSeekUnsupported
	// before the arithmetic), unknown length (else the clamp returns first), and a
	// non-zero head delay (else the addition cannot overflow at all).
	if d.seeker == nil {
		t.Fatal("precondition: source reported non-seekable; the seek would never reach the guard")
	}
	if d.info.TotalSamples != 0 {
		t.Fatalf("precondition: TotalSamples = %d, want 0 (unknown length)", d.info.TotalSamples)
	}
	if d.gaplessStart != sine48mDelay+lameDecoderDelay {
		t.Fatalf("precondition: gaplessStart = %d, want %d (the fixture's parsed LAME delay plus the decoder delay)",
			d.gaplessStart, sine48mDelay+lameDecoderDelay)
	}

	// math.MaxInt64 + gaplessStart wraps int64 negative. Without the guard that
	// negative rawTarget yields a negative intra-frame offset and panics on a
	// negative slice index while priming; saturating instead sends the frame walk
	// to EOF, so the seek lands at the true stream end.
	landed, err := d.SeekToSample(math.MaxInt64)
	if err != nil {
		t.Fatalf("SeekToSample(MaxInt64): %v", err)
	}
	if wantEnd := int64(len(full) / ch); landed != wantEnd {
		t.Fatalf("landed = %d, want %d (the true stream end)", landed, wantEnd)
	}
	var scratch [16]byte
	if n, rerr := d.Read(scratch[:]); n != 0 || !errors.Is(rerr, io.EOF) {
		t.Fatalf("post-seek Read = (%d, %v), want (0, io.EOF)", n, rerr)
	}
}

// TestSeekFreeFormatUnsupported seeks a free-format stream, whose frames carry
// no bitrate index and so cannot be sized by the frame-header walk. The walk
// fails on the very first audio frame, which SeekToSample must report as the
// non-poisoning ErrSeekUnsupported (a capability error, like a non-seekable
// source) rather than latching a sticky error. The decoder must stay fully
// usable: a full decode after the failed seek matches a clean decode.
func TestSeekFreeFormatUnsupported(t *testing.T) {
	raw := readFixture(t, sine44sFree)
	want := decodeAllBytes(t, bytes.NewReader(raw))

	d, err := NewDecoder(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("NewDecoder: %v", err)
	}
	total := int64(d.Info().TotalSamples)
	if total == 0 {
		t.Fatalf("%s has no TotalSamples; the target cannot be kept below the clamp", sine44sFree)
	}
	// A target below the known total so the length clamp does not short-circuit
	// the walk; the walk itself must then fail on the free-format first frame.
	if _, err := d.SeekToSample(total / 2); !errors.Is(err, ErrSeekUnsupported) {
		t.Fatalf("SeekToSample on a free-format stream = %v, want ErrSeekUnsupported", err)
	}
	// A second seek must fail the same way. The walk gave up on frame 0, so it
	// cached nothing beyond that frame's own offset and cannot resume onto a
	// frame it never sized; the clean decode below then proves both failed walks
	// left the source position restored.
	if _, err := d.SeekToSample(total / 2); !errors.Is(err, ErrSeekUnsupported) {
		t.Fatalf("repeat SeekToSample on a free-format stream = %v, want ErrSeekUnsupported", err)
	}
	got, err := readAllFromDecoder(d)
	if err != nil {
		t.Fatalf("Read after ErrSeekUnsupported: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("decode after failed seek differs from clean decode: got %d bytes, want %d", len(got), len(want))
	}
	// Seeking to sample 0 needs no header walk: frame 0 is where the
	// construction decode found it, so it lands even on a free-format stream and
	// replays the whole stream.
	if landed, serr := d.SeekToSample(0); serr != nil || landed != 0 {
		t.Fatalf("SeekToSample(0) on a free-format stream = (%d, %v), want (0, nil)", landed, serr)
	}
	again, err := readAllFromDecoder(d)
	if err != nil {
		t.Fatalf("Read after SeekToSample(0): %v", err)
	}
	if !bytes.Equal(again, want) {
		t.Fatalf("decode after SeekToSample(0) differs from clean decode: got %d bytes, want %d", len(again), len(want))
	}
}

// TestSeekFreeFormatLargeFramesCompat seeks to the start of a free-format
// stream whose frames are more than half of maxFrameBytes (lame's 450 kbps
// free-format output at 44.1 kHz). The decoder sizes a free-format frame only
// with the next frames' headers in view, so a decode window of one maxFrameBytes
// fill, which holds fewer than two such frames, cannot size frame 0 and the
// seek fails (latched, as any failure after the reseek). SeekToSample(0) and
// SeekToSample(1) must land and read what a full decode reads from there.
func TestSeekFreeFormatLargeFramesCompat(t *testing.T) {
	lame := requirePCMCompatBinary(t, "lame")
	const rate, channels = 44100, 2
	dir := t.TempDir()
	in := filepath.Join(dir, "in.pcm")
	out := filepath.Join(dir, "free.mp3")
	if err := os.WriteFile(in, genSineS16(rate, channels, 440, rate), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), compatCmdTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, lame, "--quiet", "-r", "-s", "44.1", "--bitwidth", "16",
		"--signed", "--little-endian", "-m", "j", "--freeformat", "-b", "450", in, out)
	if msg, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("lame failed: %v\n%s", err, msg)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	want := decodeAllBytes(t, bytes.NewReader(raw))

	d, err := NewDecoder(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("NewDecoder: %v", err)
	}
	if _, ok := frameLength(raw[d.audioStart:]); ok {
		t.Fatalf("frame 0 at %d is sized by its header; the stream is not free-format", d.audioStart)
	}
	if d.firstFrameBytes <= maxFrameBytes/2 {
		t.Fatalf("first frame is %d bytes, want more than %d so the steady fill cannot hold two", d.firstFrameBytes, maxFrameBytes/2)
	}
	frameBytes := d.Info().Channels * bytesPerS16Sample
	for _, sample := range []int64{0, 1} {
		landed, err := d.SeekToSample(sample)
		if err != nil || landed != sample {
			t.Fatalf("SeekToSample(%d) = (%d, %v), want (%d, nil)", sample, landed, err, sample)
		}
		got, err := readAllFromDecoder(d)
		if err != nil {
			t.Fatalf("Read after SeekToSample(%d): %v", sample, err)
		}
		if !bytes.Equal(got, want[int(sample)*frameBytes:]) {
			t.Fatalf("Read after SeekToSample(%d) = %d bytes, want the last %d bytes of the full decode", sample, len(got), len(want)-int(sample)*frameBytes)
		}
	}
}

// TestSeekTrailerLandsAtEnd exercises the header walk meeting a non-frame header
// (an ID3v1 "TAG" trailer past the last audio frame) after at least one real
// frame. That is treated like EOF, so the seek lands at the stream end rather
// than latching an undecodable-header error, whether the trailer sits at the
// target frame itself (a seek to exactly the end, cold and warm) or before it (a
// seek past the end). The stream length is made unknown (the source refuses
// SeekEnd, so no clamp), so the walk itself must find the end.
func TestSeekTrailerLandsAtEnd(t *testing.T) {
	raw := readFixture(t, sine44s32) // tagless CBR, 58 frames, no gapless trim
	full, ch, _ := readAllFloat32(t, bytes.NewReader(raw))
	trueEnd := int64(len(full) / ch)

	stream := slices.Concat(raw, tagtest.ID3v1())

	// S16 ground truth for the seeks below (this decoder emits the default S16),
	// taken from the clean stream. The header walk counts all 58 frames (a header
	// needs no confirmation) and the decode keeps the last frame although the
	// "TAG" trailer follows it, so the trailer stream decodes to the same bytes
	// and the walk's end is the decoded end.
	wantS16 := decodeAllBytes(t, bytes.NewReader(raw))
	if got := decodeAllBytes(t, bytes.NewReader(stream)); !bytes.Equal(got, wantS16) {
		t.Fatalf("trailer stream decodes to %d bytes, want the clean stream's %d", len(got), len(wantS16))
	}

	d, err := NewDecoder(noLenSeeker{bytes.NewReader(stream)})
	if err != nil {
		t.Fatalf("NewDecoder: %v", err)
	}
	if d.info.TotalSamples != 0 {
		t.Fatalf("precondition: TotalSamples = %d, want 0 (unknown length, no clamp)", d.info.TotalSamples)
	}
	var scratch [16]byte
	// A target of exactly the end on the cold cache: the target frame index is the
	// frame count, so the walk's target frame is the "TAG" trailer itself, which
	// must not be reported present.
	if landed, eerr := d.SeekToSample(trueEnd); eerr != nil || landed != trueEnd {
		t.Fatalf("cold SeekToSample(%d) to exactly the end = (%d, %v), want (%d, nil)", trueEnd, landed, eerr, trueEnd)
	}
	if n, rerr := d.Read(scratch[:]); n != 0 || !errors.Is(rerr, io.EOF) {
		t.Fatalf("Read after the seek to exactly the end = (%d, %v), want (0, io.EOF)", n, rerr)
	}
	// A target well past the audio so the walk steps off the last frame and meets
	// the "TAG" trailer, which is not a frame header.
	landed, err := d.SeekToSample(trueEnd * 4)
	if err != nil {
		t.Fatalf("SeekToSample past end with trailer: %v", err)
	}
	if landed != trueEnd {
		t.Fatalf("landed = %d, want %d (the stream end)", landed, trueEnd)
	}
	if n, rerr := d.Read(scratch[:]); n != 0 || !errors.Is(rerr, io.EOF) {
		t.Fatalf("post-seek Read = (%d, %v), want (0, io.EOF)", n, rerr)
	}
	// A target one past the end on the warm cache, whose frame index is still the
	// frame count: the walk resumes from the cached offsets and must again refuse
	// the trailer at the target frame.
	if again, aerr := d.SeekToSample(trueEnd + 1); aerr != nil || again != trueEnd {
		t.Fatalf("warm SeekToSample(%d) = (%d, %v), want (%d, nil)", trueEnd+1, again, aerr, trueEnd)
	}
	if n, rerr := d.Read(scratch[:]); n != 0 || !errors.Is(rerr, io.EOF) {
		t.Fatalf("Read after the warm seek one past the end = (%d, %v), want (0, io.EOF)", n, rerr)
	}

	// Warm walks over the same trailer. The first seek stopped on the "TAG"
	// header without caching an offset past it, so a repeat must land at the same
	// end, and a backward seek into the audio must still decode bit-exact.
	if again, aerr := d.SeekToSample(trueEnd * 4); aerr != nil || again != trueEnd {
		t.Fatalf("repeat SeekToSample past end = (%d, %v), want (%d, nil)", again, aerr, trueEnd)
	}
	back := trueEnd / 4
	if landedBack, berr := d.SeekToSample(back); berr != nil || landedBack != back {
		t.Fatalf("backward SeekToSample(%d) = (%d, %v), want (%d, nil)", back, landedBack, berr, back)
	}
	gotS16, err := io.ReadAll(d)
	if err != nil {
		t.Fatalf("ReadAll after the warm backward seek: %v", err)
	}
	if want := wantS16[back*int64(ch)*bytesPerS16Sample:]; !bytes.Equal(gotS16, want) {
		t.Fatalf("warm backward seek decoded %d bytes, want %d (bit-exact tail of the clean decode)", len(gotS16), len(want))
	}

	// A seek into the final frame, which the "TAG" trailer follows, must land
	// and read the clean stream's last samples.
	nearEnd := trueEnd - 10
	if landedEnd, eerr := d.SeekToSample(nearEnd); eerr != nil || landedEnd != nearEnd {
		t.Fatalf("SeekToSample(%d) into the last frame = (%d, %v), want (%d, nil)", nearEnd, landedEnd, eerr, nearEnd)
	}
	gotEnd, err := io.ReadAll(d)
	if err != nil {
		t.Fatalf("ReadAll after the seek into the last frame: %v", err)
	}
	if want := wantS16[nearEnd*int64(ch)*bytesPerS16Sample:]; !bytes.Equal(gotEnd, want) {
		t.Fatalf("seek into the last frame decoded %d bytes, want %d (the clean decode's last 10 samples)", len(gotEnd), len(want))
	}
}

// TestSeekMidFailureLatchesAndClears drives the sticky-error contract of
// SeekToSample: a mid-seek failure that is neither a capability nor an argument
// error (here a source that fails a Seek during the frame-header walk) latches
// d.err, so a later Read returns that same error; a subsequent successful seek
// then clears it and normal reads resume. A corrupt frame header no longer
// triggers this path (it now lands at end), so the failure is injected at the
// source instead.
func TestSeekMidFailureLatchesAndClears(t *testing.T) {
	raw := readFixture(t, sine44s32)
	_, _, total := readAllFloat32(t, bytes.NewReader(raw))
	if total == 0 {
		t.Fatalf("%s has no TotalSamples", sine44s32)
	}

	gate := &gateSeeker{rs: bytes.NewReader(raw)}
	d, err := NewDecoder(gate)
	if err != nil {
		t.Fatalf("NewDecoder: %v", err)
	}

	// Fail the frame-header walk's seeks with a non-EOF error so SeekToSample
	// latches it. The target stays below total so the length clamp does not
	// short-circuit the walk.
	gate.fail = true
	if _, err := d.SeekToSample(total / 2); !errors.Is(err, errInjectedSeek) {
		t.Fatalf("SeekToSample with injected seek failure = %v, want errInjectedSeek", err)
	}
	// The error is sticky: a later Read returns it, not a clean decode.
	var scratch [64]byte
	if _, err := d.Read(scratch[:]); !errors.Is(err, errInjectedSeek) {
		t.Fatalf("Read after latched seek failure = %v, want errInjectedSeek", err)
	}

	// A subsequent successful seek clears the latch and reads resume.
	gate.fail = false
	if _, err := d.SeekToSample(total / 4); err != nil {
		t.Fatalf("recovery SeekToSample: %v", err)
	}
	if n, err := d.Read(scratch[:]); n == 0 || err != nil {
		t.Fatalf("Read after recovery = (%d, %v), want data and no error", n, err)
	}
}

// maxWarmSeeks bounds the source Seek calls a warm (cache-resumed)
// SeekToSample may make: one to capture the source position, one header probe
// at the landing frame, one probe of that frame's last byte, and one inside
// reseek to rebind the decode path there. That leaves no slack, while a
// re-walk from audioStart costs one Seek per frame (dozens for these
// fixtures).
const maxWarmSeeks = 4

// minColdSeeks is the sanity floor for a cold walk's Seek count in the cache
// tests: enough to prove the walk really is one Seek per frame, so a warm count
// below maxWarmSeeks is meaningful rather than an artifact of a tiny stream.
const minColdSeeks = 20

// assertF32Equal fails the test unless got and want are bit-identical float32
// slices, reporting the first differing sample. Bit comparison (not ==) is the
// point: a post-seek decode must reproduce the from-the-start decode exactly.
func assertF32Equal(t *testing.T, got, want []float32, ctx string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: sample count = %d, want %d", ctx, len(got), len(want))
	}
	for i := range want {
		if math.Float32bits(got[i]) != math.Float32bits(want[i]) {
			t.Fatalf("%s: sample %d = %v (bits %#x), want %v (bits %#x)",
				ctx, i, got[i], math.Float32bits(got[i]), want[i], math.Float32bits(want[i]))
		}
	}
}

// TestSeekWarmWalkSkipsReWalk pins the point of the frame-offset cache: the
// header walk must resume from the highest frame it already established rather
// than re-walking from audioStart. A cold seek pays one source Seek per frame;
// a repeat, a backward, or a forward seek into already-walked ground must then
// cost only the constant handful (position capture, one header probe at the
// landing frame, one probe of its last byte, one reseek). The fresh-decoder case at the end covers the
// partial resume: a forward seek past the cached range pays only the delta.
func TestSeekWarmWalkSkipsReWalk(t *testing.T) {
	raw := readFixture(t, sine44s128)
	_, _, total := readAllFloat32(t, bytes.NewReader(raw))
	if total == 0 {
		t.Fatalf("%s has no known TotalSamples; the seek test needs one", sine44s128)
	}

	cs := &countingSeeker{rs: bytes.NewReader(raw)}
	d, err := NewDecoder(cs, WithF32())
	if err != nil {
		t.Fatalf("NewDecoder(WithF32): %v", err)
	}
	// seekCount measures only the seek itself: construction (and any earlier
	// seek) has already happened, so the counter is zeroed first.
	seekCount := func(d *Decoder, cs *countingSeeker, target int64) int {
		t.Helper()
		cs.seeks = 0
		landed, err := d.SeekToSample(target)
		if err != nil {
			t.Fatalf("SeekToSample(%d): %v", target, err)
		}
		if landed != target {
			t.Fatalf("SeekToSample(%d) landed on %d", target, landed)
		}
		return cs.seeks
	}

	cold := seekCount(d, cs, total*3/4)
	if cold < minColdSeeks {
		t.Fatalf("cold seek made only %d source Seeks; the fixture is too short for this test to mean anything", cold)
	}

	for _, tc := range []struct {
		name   string
		target int64
	}{
		{"repeat", total * 3 / 4},
		{"backward", total / 4},
		{"forward-into-cache", total / 2},
	} {
		if got := seekCount(d, cs, tc.target); got > maxWarmSeeks {
			t.Errorf("%s seek made %d source Seeks, want <= %d (the walk re-walked from audioStart instead of resuming from the cache)",
				tc.name, got, maxWarmSeeks)
		}
	}

	// A forward seek beyond the cached range must pay only the delta from the
	// highest cached frame, not the whole walk.
	fresh := &countingSeeker{rs: bytes.NewReader(raw)}
	d2, err := NewDecoder(fresh, WithF32())
	if err != nil {
		t.Fatalf("NewDecoder(fresh): %v", err)
	}
	seekCount(d2, fresh, total/4)
	if resume := seekCount(d2, fresh, total*3/4); resume >= cold {
		t.Errorf("forward seek past the cached range made %d source Seeks, want fewer than the %d of a full cold walk", resume, cold)
	}
}

// TestSeekWarmCacheBitExact is the headline equivalence guard: one decoder
// driven through repeat, backward, forward, frame-0, and last-sample targets
// must land on exactly the requested sample every time and emit bit-exact the
// same float32 tail as decoding the whole stream from the start and slicing.
// The first seek in the sequence is the cold walk, every later one resumes from
// the cache, so this compares cold against warm directly. It runs on a VBR
// stream (varying frame sizes, the demanding case for offset arithmetic), an
// Info-tag CBR stream (with a gapless window), and a tag-less CBR stream.
func TestSeekWarmCacheBitExact(t *testing.T) {
	for _, fixture := range []string{sine44sVBR, sine44s128, sine44s32} {
		t.Run(fixture, func(t *testing.T) {
			raw := readFixture(t, fixture)
			whole, ch, total := readAllFloat32(t, bytes.NewReader(raw))
			if total == 0 {
				t.Fatalf("%s has no known TotalSamples; the seek test needs one", fixture)
			}

			d, err := NewDecoder(bytes.NewReader(raw), WithF32())
			if err != nil {
				t.Fatalf("NewDecoder(WithF32): %v", err)
			}
			// Cold first, then repeat, backward, repeat-again, forward, frame 0,
			// and the last sample: every warm-walk shape the cache can take.
			for _, target := range []int64{total * 3 / 4, total / 4, total / 2, total / 2, total * 3 / 4, 0, total - 1} {
				landed, err := d.SeekToSample(target)
				if err != nil {
					t.Fatalf("SeekToSample(%d): %v", target, err)
				}
				if landed != target {
					t.Fatalf("SeekToSample(%d) landed on %d", target, landed)
				}
				gotBytes, err := io.ReadAll(d)
				if err != nil {
					t.Fatalf("ReadAll after seek to %d: %v", target, err)
				}
				assertF32Equal(t, float32BytesFromLE(t, gotBytes), whole[target*int64(ch):],
					fmt.Sprintf("post-seek decode at %d", target))
			}
		})
	}
}

// TestSeekCacheInvalidatedByReset asserts Reset drops the offset cache. The
// decoder first warms the cache on one stream, then rebinds to a different one
// with a different geometry and audioStart. Surviving offsets would send the
// walk to the wrong bytes, so the landing and the decoded tail are checked
// against the new stream's ground truth; the Seek count is checked too, so a
// stale cache that happened to land correctly still fails.
func TestSeekCacheInvalidatedByReset(t *testing.T) {
	rawA := readFixture(t, sine44s128)
	rawB := readFixture(t, sine44s32)
	_, _, totalA := readAllFloat32(t, bytes.NewReader(rawA))
	wholeB, chB, totalB := readAllFloat32(t, bytes.NewReader(rawB))
	if totalA == 0 || totalB == 0 {
		t.Fatalf("fixtures need known TotalSamples; got %d and %d", totalA, totalB)
	}

	d, err := NewDecoder(bytes.NewReader(rawA), WithF32())
	if err != nil {
		t.Fatalf("NewDecoder(WithF32): %v", err)
	}
	if _, err := d.SeekToSample(totalA / 2); err != nil {
		t.Fatalf("warming seek on the first stream: %v", err)
	}

	cs := &countingSeeker{rs: bytes.NewReader(rawB)}
	if err := d.Reset(cs, WithF32()); err != nil {
		t.Fatalf("Reset onto the second stream: %v", err)
	}
	// The first stream's total was exact and the second has none: Reset must
	// not carry that over, so the second stream gets its own estimate.
	if got := int64(d.Info().TotalSamples); got != totalB {
		t.Fatalf("TotalSamples after Reset = %d, want %d (the second stream's estimate)", got, totalB)
	}

	target := totalB / 2
	cs.seeks = 0
	landed, err := d.SeekToSample(target)
	if err != nil {
		t.Fatalf("SeekToSample(%d) after Reset: %v", target, err)
	}
	if landed != target {
		t.Fatalf("SeekToSample(%d) after Reset landed on %d (stale offsets from the previous stream)", target, landed)
	}
	if cs.seeks <= maxWarmSeeks {
		t.Errorf("seek after Reset made only %d source Seeks, want a full cold walk (the stale offset cache survived Reset)", cs.seeks)
	}
	gotBytes, err := io.ReadAll(d)
	if err != nil {
		t.Fatalf("ReadAll after post-Reset seek: %v", err)
	}
	assertF32Equal(t, float32BytesFromLE(t, gotBytes), wholeB[target*int64(chB):], "post-Reset seek decode")
}

// TestSeekWarmCacheMidFrameEOF covers the warm walk over a stream cut off
// inside its final frame, the path where the walk sizes a frame whose bytes are
// not all there and then meets EOF one frame later. A cold decoder doing a
// single seek is the reference; a warm decoder repeating the past-end seek and
// then seeking backward must land identically and decode byte-identical PCM,
// including the terminal truncation error. The source hides its length
// (noLenSeeker), so TotalSamples stays 0 and the length clamp cannot
// short-circuit the walk.
func TestSeekWarmCacheMidFrameEOF(t *testing.T) {
	raw := readFixture(t, sine44s32) // tagless CBR, no gapless trim
	flen, ok := frameLength(raw)
	if !ok {
		t.Fatalf("first frame header in %s not decodable; fixture layout changed", sine44s32)
	}
	if len(raw) <= flen {
		t.Fatalf("fixture %s has only one frame", sine44s32)
	}
	// Cut the stream inside its last frame, so that frame's header is present
	// and sizable but its body is not: by half a frame, and by its last byte
	// alone.
	for _, cut := range []int{flen / 2, 1} {
		t.Run(fmt.Sprintf("cut %d bytes", cut), func(t *testing.T) {
			checkMidFrameEOF(t, bytes.Clone(raw[:len(raw)-cut]))
		})
	}
}

// TestSeekPartialHeaderAtEnd cuts a stream inside the header of its last frame.
// The frame before it is complete, so a seek past the end lands after it, where
// Read ends, and the next read is io.EOF.
func TestSeekPartialHeaderAtEnd(t *testing.T) {
	raw := readFixture(t, sine44s32) // tagless CBR, no gapless trim
	starts := frameStarts(raw)
	last := starts[len(starts)-1]
	for _, partial := range []int{1, 2, 3} {
		stream := bytes.Clone(raw[:last+partial])
		d, err := NewDecoder(noLenSeeker{bytes.NewReader(stream)}, WithF32())
		if err != nil {
			t.Fatal(err)
		}
		out, err := readAllFromDecoder(d)
		if err != nil {
			t.Fatalf("%d header bytes: Read: %v", partial, err)
		}
		want := int64(len(out) / d.Info().Channels / bytesPerF32Sample)
		d2, err := NewDecoder(noLenSeeker{bytes.NewReader(stream)}, WithF32())
		if err != nil {
			t.Fatal(err)
		}
		if got, err := d2.SeekToSample(1 << 40); err != nil || got != want {
			t.Fatalf("%d header bytes: SeekToSample past the end = (%d, %v), want (%d, nil)", partial, got, err, want)
		}
		if n, err := d2.Read(make([]byte, 64)); n != 0 || !errors.Is(err, io.EOF) {
			t.Fatalf("%d header bytes: Read after the seek = (%d, %v), want (0, io.EOF)", partial, n, err)
		}
	}
}

// checkMidFrameEOF runs TestSeekWarmCacheMidFrameEOF's checks on stream, a
// source cut inside its last frame.
func checkMidFrameEOF(t *testing.T, stream []byte) {
	t.Helper()

	newDec := func() *Decoder {
		t.Helper()
		d, err := NewDecoder(noLenSeeker{bytes.NewReader(stream)}, WithF32())
		if err != nil {
			t.Fatalf("NewDecoder(WithF32): %v", err)
		}
		if d.info.TotalSamples != 0 {
			t.Fatalf("precondition: TotalSamples = %d, want 0 (unknown length, no clamp)", d.info.TotalSamples)
		}
		return d
	}

	const pastEnd = int64(1) << 40 // far past any sample this fixture holds

	// Cold reference: a fresh decoder per seek, so each walk starts empty.
	coldEnd, err := newDec().SeekToSample(pastEnd)
	if err != nil {
		t.Fatalf("cold SeekToSample(pastEnd): %v", err)
	}
	if coldEnd <= 0 {
		t.Fatalf("cold seek past the end landed on %d, want the stream end", coldEnd)
	}
	// The stream end is where Read stops: the truncated final frame is not a
	// sample the stream has, so a seek past the end must not count it.
	readDec := newDec()
	readOut, readErr := readAllFromDecoder(readDec)
	if !errors.Is(readErr, mp3.ErrCorruptStream) {
		t.Fatalf("precondition: a full Read ends with %v, want mp3.ErrCorruptStream (the cut frame)", readErr)
	}
	if readEnd := int64(len(readOut) / readDec.Info().Channels / bytesPerF32Sample); coldEnd != readEnd {
		t.Fatalf("cold seek past the end landed on %d, want %d, the samples Read emits", coldEnd, readEnd)
	}
	// A seek into the cut frame lands at the same end and leaves the decoder at
	// a clean end, rather than decoding the cut frame and latching its error.
	for _, target := range []int64{coldEnd, coldEnd + 100} {
		endDec := newDec()
		if got, err := endDec.SeekToSample(target); err != nil || got != coldEnd {
			t.Fatalf("SeekToSample(%d) into the cut frame = (%d, %v), want (%d, nil)", target, got, err, coldEnd)
		}
		if n, err := endDec.Read(make([]byte, 64)); n != 0 || !errors.Is(err, io.EOF) {
			t.Fatalf("Read after SeekToSample(%d) into the cut frame = (%d, %v), want (0, io.EOF)", target, n, err)
		}
	}
	mid := coldEnd / 4
	coldDec := newDec()
	coldMid, err := coldDec.SeekToSample(mid)
	if err != nil {
		t.Fatalf("cold SeekToSample(%d): %v", mid, err)
	}
	coldOut, coldErr := readAllFromDecoder(coldDec)

	// Warm: one decoder, so the second and third walks resume from the cache
	// the first one built while running off the end of the truncated stream.
	warm := newDec()
	if got, err := warm.SeekToSample(pastEnd); err != nil || got != coldEnd {
		t.Fatalf("first warm SeekToSample(pastEnd) = (%d, %v), want (%d, nil)", got, err, coldEnd)
	}
	if got, err := warm.SeekToSample(pastEnd); err != nil || got != coldEnd {
		t.Fatalf("repeat SeekToSample(pastEnd) = (%d, %v), want (%d, nil)", got, err, coldEnd)
	}
	got, err := warm.SeekToSample(mid)
	if err != nil {
		t.Fatalf("warm SeekToSample(%d): %v", mid, err)
	}
	if got != coldMid {
		t.Fatalf("warm seek landed on %d, want %d (the cold landing)", got, coldMid)
	}
	warmOut, warmErr := readAllFromDecoder(warm)
	if (coldErr == nil) != (warmErr == nil) {
		t.Fatalf("warm read error = %v, cold read error = %v; they must agree", warmErr, coldErr)
	}
	if errors.Is(coldErr, mp3.ErrCorruptStream) != errors.Is(warmErr, mp3.ErrCorruptStream) {
		t.Fatalf("warm read error = %v, cold read error = %v; truncation must be reported the same either way", warmErr, coldErr)
	}
	if !bytes.Equal(warmOut, coldOut) {
		t.Fatalf("warm post-seek decode differs from the cold one: got %d bytes, want %d", len(warmOut), len(coldOut))
	}
}

// TestDecoderExcludesVBRITagFrame prepends a synthetic Fraunhofer VBRI tag
// frame to a tag-less audio stream and asserts pcm.Decoder treats it as
// metadata, never emitting its samples: the decoded audio must equal decoding
// the original stream on its own, and Info().TotalSamples must come from the
// VBRI frame count.
func TestDecoderExcludesVBRITagFrame(t *testing.T) {
	orig := readFixture(t, sine44s32)
	flen, ok := frameLength(orig[:4])
	if !ok {
		t.Fatalf("frameLength(first frame header) failed; fixture layout changed")
	}

	// sine44s_32 holds 58 audio frames on disk; a different count shows the
	// total comes from the VBRI tag, not from the byte-length estimate.
	const vbriFrames = 40
	tag := buildVBRITagFrame(orig[:4], flen, vbriFrames)
	constructed := append(bytes.Clone(tag), orig...)

	want := decodeAllBytes(t, bytes.NewReader(orig))
	got := decodeAllBytes(t, bytes.NewReader(constructed))
	if !bytes.Equal(got, want) {
		t.Fatalf("VBRI tag frame leaked into audio: got %d bytes, want %d (the tag-less decode)",
			len(got), len(want))
	}

	d, err := NewDecoder(bytes.NewReader(constructed))
	if err != nil {
		t.Fatalf("NewDecoder: %v", err)
	}
	// sine44s_32 is 16 kHz (MPEG2), 576 samples/frame.
	if wantTotal := uint64(vbriFrames) * 576; d.Info().TotalSamples != wantTotal {
		t.Errorf("Info().TotalSamples = %d, want %d (from the VBRI frame count)",
			d.Info().TotalSamples, wantTotal)
	}
	// Read plays the frames on disk past the 40 the tag counts, so those frames
	// are not the stream end for SeekToSample: it lands where Read ends.
	wantEnd := int64(len(want) / bytesPerS16Sample / d.Info().Channels)
	if wantEnd <= vbriFrames*576 {
		t.Fatalf("precondition: Read emits %d samples, want more than the %d counted", wantEnd, vbriFrames*576)
	}
	if landed, err := d.SeekToSample(math.MaxInt64); err != nil || landed != wantEnd {
		t.Errorf("SeekToSample(MaxInt64) = (%d, %v), want (%d, nil): frames follow the count, so the seek lands where Read ends", landed, err, wantEnd)
	}
}

// buildVBRITagFrame builds a decodable frame of length flen whose 4-byte header
// is copied from a real frame (so mp3.DecodeFrame sizes it correctly), carrying
// a minimal Fraunhofer VBRI tag at the fixed offset 36. The protection bit is
// forced off so no CRC is expected of the otherwise-empty frame body.
func buildVBRITagFrame(header []byte, flen, frames int) []byte {
	buf := make([]byte, flen)
	copy(buf, header[:4])
	buf[1] |= 0x01 // protection bit = 1: no CRC, so no 2-byte CRC follows the header
	copy(buf[vbriOffset:], vbriMagic)
	p := vbriOffset + vbriMagicLen
	be16 := func(v uint16) {
		binary.BigEndian.PutUint16(buf[p:], v)
		p += 2
	}
	be32 := func(v uint32) {
		binary.BigEndian.PutUint32(buf[p:], v)
		p += 4
	}
	be16(1)              // version
	be16(0)              // delay
	be16(0)              // quality
	be32(uint32(flen))   // bytes (unused by exclusion)
	be32(uint32(frames)) // frames
	be16(0)              // tocEntries (empty TOC)
	be16(1)              // tocScale
	be16(2)              // entrySize (must be non-zero)
	be16(1)              // entryFrames
	return buf
}

// readerOnly hides an io.Seeker behind a bare io.Reader so a decoder built on
// it reports the source as non-seekable.
type readerOnly struct{ r io.Reader }

func (ro readerOnly) Read(p []byte) (int, error) { return ro.r.Read(p) }

// noLenSeeker is seekable for repositioning but refuses SeekEnd, so a decoder on
// it cannot probe the stream length and leaves TotalSamples at 0. That bypasses
// SeekToSample's length clamp and exercises the header-walk-to-end paths.
type noLenSeeker struct{ *bytes.Reader }

func (n noLenSeeker) Seek(offset int64, whence int) (int64, error) {
	if whence == io.SeekEnd {
		return 0, errors.New("pcm_test: seek end unsupported")
	}
	return n.Reader.Seek(offset, whence)
}

// errInjectedSeek is the sentinel a gateSeeker returns while armed, so the
// sticky-latch test can match it with errors.Is.
var errInjectedSeek = errors.New("pcm_test: injected seek failure")

// gateSeeker wraps a ReadSeeker and, while fail is set, returns errInjectedSeek
// from every Seek. It lets a test inject a mid-seek failure and then clear it,
// to verify SeekToSample's sticky-error latch and its recovery on a later
// successful seek.
type gateSeeker struct {
	rs   io.ReadSeeker
	fail bool
}

func (g *gateSeeker) Read(p []byte) (int, error) { return g.rs.Read(p) }

func (g *gateSeeker) Seek(offset int64, whence int) (int64, error) {
	if g.fail {
		return 0, errInjectedSeek
	}
	return g.rs.Seek(offset, whence)
}

// countingSeeker wraps an io.ReadSeeker and counts Seek calls, so the seek
// offset-cache tests can assert that a warm walk skips the per-frame header
// probes a cold walk from audioStart has to make. Tests zero seeks immediately
// before the operation they measure.
type countingSeeker struct {
	rs    io.ReadSeeker
	seeks int
}

func (c *countingSeeker) Read(p []byte) (int, error) { return c.rs.Read(p) }

func (c *countingSeeker) Seek(offset int64, whence int) (int64, error) {
	c.seeks++
	return c.rs.Seek(offset, whence)
}

// mustOpen opens a fixture file (an io.ReadSeeker) and closes it at test end.
func mustOpen(t *testing.T, path string) *os.File {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	t.Cleanup(func() {
		if err := f.Close(); err != nil {
			t.Errorf("close %s: %v", path, err)
		}
	})
	return f
}

// TestSeekPastCountOfShortStream cuts a stream that carries a frame count (with
// and without its LAME window) before the counted frames end, at a frame
// boundary and inside a frame. The count is more than the stream holds, so a
// seek to or past it lands where Read ends, not at the count, and the next
// read is io.EOF. With a LAME padding of 2500 the window's end lies two frames
// before the count end, so a cut in the last frame still holds every sample
// the window keeps: the stream ends at the window, as Read does, not where its
// frames end. A cut stream that ends in an ID3v1 tag lands where Read ends too.
func TestSeekPastCountOfShortStream(t *testing.T) {
	tagged := readFixture(t, sine44s128) // Info and LAME tag
	xingOnly := bytes.Clone(tagged)
	info := bytes.Index(xingOnly, []byte("Info"))
	copy(xingOnly[info+bytes.Index(xingOnly[info:], []byte("LAME")):], "XXXX")
	delay, err := NewDecoder(bytes.NewReader(tagged))
	if err != nil {
		t.Fatal(err)
	}
	widePadding := setLAMEWindow(t, tagged, delay.Info().EncoderDelay, 2500)
	starts := frameStarts(tagged)
	last := starts[len(starts)-1]
	type row struct {
		name string
		data []byte
		at   int
		// inWindow marks a cut that leaves every sample the LAME window keeps.
		inWindow bool
		// trailer follows the cut stream, when set.
		trailer []byte
	}
	rows := []row{
		{"info and lame/at a frame boundary", tagged, starts[40], false, nil},
		{"info and lame/inside a frame", tagged, starts[40] + 100, false, nil},
		{"info and lame/at a frame boundary, then an ID3v1 tag", tagged, starts[40], false, tagtest.ID3v1()},
		{"info only/at a frame boundary", xingOnly, starts[40], false, nil},
		{"info only/inside a frame", xingOnly, starts[40] + 100, false, nil},
		{"wide padding/last frame cut off", widePadding, last, true, nil},
		{"wide padding/inside the last frame", widePadding, last + 100, true, nil},
	}
	for _, cut := range rows {
		t.Run(cut.name, func(t *testing.T) {
			stream := slices.Concat(cut.data[:cut.at], cut.trailer)
			d, err := NewDecoder(bytes.NewReader(stream), WithF32())
			if err != nil {
				t.Fatal(err)
			}
			total := int64(d.Info().TotalSamples)
			out, readErr := readAllFromDecoder(d) // a cut frame ends it with the truncation error
			ch := d.Info().Channels
			emitted := int64(len(out) / ch / bytesPerF32Sample)
			if cut.inWindow != (emitted == total) || emitted > total {
				t.Fatalf("precondition: Read emits %d samples of the %d counted; a cut inside the window's end should emit them all, any other fewer", emitted, total)
			}
			whole := float32BytesFromLE(t, out)
			for _, target := range []int64{emitted - 100, total, total + 500, math.MaxInt64} {
				sd, err := NewDecoder(bytes.NewReader(stream), WithF32())
				if err != nil {
					t.Fatal(err)
				}
				landed, err := sd.SeekToSample(target)
				if want := min(target, emitted); err != nil || landed != want {
					t.Fatalf("SeekToSample(%d) = (%d, %v), want (%d, nil) (Read emits %d, the count is %d)", target, landed, err, want, emitted, total)
				}
				tail, tailErr := readAllFromDecoder(sd)
				if wantErr := readErr != nil && landed < emitted; wantErr != (tailErr != nil) {
					t.Fatalf("Read after SeekToSample(%d) ended with %v; the full Read ended with %v", target, tailErr, readErr)
				}
				assertF32Equal(t, float32BytesFromLE(t, tail), whole[landed*int64(ch):], fmt.Sprintf("post-seek decode at %d", target))
			}
		})
	}
}

// TestSeekPastCountWithJunkInside puts a run of junk between two frames inside
// the counted frames of a stream with a frame count, with and without a LAME
// window, alone and with a copy of the stream following. Read resyncs through
// the junk. The walk that settles the seek stops at the junk, which is not the
// end of the source, so it says nothing about how many frames the stream holds:
// a seek to or past the count lands at the count, as it does for a stream with
// nothing wrong, and the next read is io.EOF, also where Read would play the
// copy. That seek decides nothing for a later Read: after it, a seek to 0 reads
// what a decoder that never seeked reads. The frames the junk left in the
// stream keep their place in Read's timeline, so the tail trim ends the stream
// at the same samples as for the stream without junk.
func TestSeekPastCountWithJunkInside(t *testing.T) {
	tagged := readFixture(t, sine44s128) // Info and LAME tag
	xingOnly := lameRenamed(tagged)
	starts := frameStarts(tagged)
	clean := decodeBytes(t, tagged)
	const tailFrames = 40
	tailBytes := tailFrames * 1152 * 2 * bytesPerS16Sample // stereo S16
	for _, src := range []struct {
		name    string
		data    []byte
		trimmed bool // the LAME window trims the tail
	}{{"info and lame", tagged, true}, {"info only", xingOnly, false}} {
		for _, follower := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/follower %v", src.name, follower), func(t *testing.T) {
				stream := slices.Concat(src.data[:starts[20]], tagtest.Filler(1000), src.data[starts[20]:])
				if follower {
					stream = slices.Concat(stream, src.data)
				}
				d, err := NewDecoder(bytes.NewReader(stream))
				if err != nil {
					t.Fatal(err)
				}
				total := int64(d.Info().TotalSamples)
				whole, err := readAllFromDecoder(d)
				if err != nil {
					t.Fatalf("precondition: Read through the junk ended with %v, want a clean end", err)
				}
				if src.trimmed && !follower && !bytes.Equal(whole[len(whole)-tailBytes:], clean[len(clean)-tailBytes:]) {
					t.Fatalf("the last %d frames Read emits differ from the stream without junk: the tail trim did not end the stream at the same sample", tailFrames)
				}
				for _, target := range []int64{total, total + 500, math.MaxInt64} {
					assertSeekPastCountClamps(t, stream, target, total, whole)
				}
			})
		}
	}
}

// assertSeekPastCountClamps seeks a new decoder over stream to target, at or past
// the count, and requires it to land at total with a clean end after it. A seek
// back to 0 on that decoder must then read whole, the bytes a decoder that never
// seeked reads: the walk that stopped at junk decided nothing for it.
func assertSeekPastCountClamps(t *testing.T, stream []byte, target, total int64, whole []byte) {
	t.Helper()
	sd, err := NewDecoder(bytes.NewReader(stream))
	if err != nil {
		t.Fatal(err)
	}
	if landed, err := sd.SeekToSample(target); err != nil || landed != total {
		t.Fatalf("SeekToSample(%d) = (%d, %v), want (%d, nil), the count", target, landed, err, total)
	}
	if rest, err := readAllFromDecoder(sd); err != nil || len(rest) != 0 {
		t.Fatalf("Read after SeekToSample(%d) = %d bytes, err %v; want a clean end", target, len(rest), err)
	}
	if landed, err := sd.SeekToSample(0); err != nil || landed != 0 {
		t.Fatalf("SeekToSample(0) = (%d, %v)", landed, err)
	}
	if again, err := readAllFromDecoder(sd); err != nil || !bytes.Equal(again, whole) {
		t.Fatalf("Read after the seek to the end and back = %d bytes, err %v; want the %d bytes a decoder that never seeked reads", len(again), err, len(whole))
	}
}
