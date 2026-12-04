package pcm

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"

	mp3 "github.com/tphakala/go-mp3"
	"github.com/tphakala/go-mp3/internal/tag"
	"github.com/tphakala/go-mp3/internal/tag/tagtest"
)

// plainCBRFrames returns a fixture's audio frames with its leading Xing/Info
// tag frame stripped, i.e. a tag-less CBR stream. Without a Xing/LAME tag the
// decoder arms no gapless tail-trim, so every frame is emitted and an appended
// or truncated tail is actually reached (a tag-armed tail-trim would end the
// decode before it).
func plainCBRFrames(t *testing.T, path string) []byte {
	t.Helper()
	raw := readFixture(t, path)
	br := bufio.NewReader(bytes.NewReader(raw))
	idLen, err := skipID3v2(br)
	if err != nil {
		t.Fatalf("skipID3v2: %v", err)
	}
	body := raw[idLen:]
	flen, ok := frameLength(body)
	if !ok {
		t.Fatalf("first frame header in %s not decodable", path)
	}
	if flen >= len(body) {
		t.Fatalf("fixture %s has only one frame", path)
	}
	return body[flen:]
}

// countingReader counts the bytes actually read through it. It is deliberately
// not an io.Seeker, so a Decoder wrapping it takes the non-seekable path (no CBR
// length probe), which keeps the byte count a faithful measure of how far the
// decoder scanned.
type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// readAllFromDecoder drains d, returning the decoded bytes and the terminal
// error (nil on a clean io.EOF). Unlike decodeAllBytes it does not fatal on a
// non-EOF error, so a test can assert on it.
func readAllFromDecoder(d *Decoder) ([]byte, error) {
	var out []byte
	buf := make([]byte, 4096)
	for {
		n, err := d.Read(buf)
		out = append(out, buf[:n]...)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return out, nil
			}
			return out, err
		}
	}
}

// TestTrailerAllowance pins the budget a tag right after the audio adds: its
// declared size, the largest Lyrics3 size while the tag's end marker is not yet
// buffered, and never more than maxTrailerAllowance, which keeps
// resyncBudgetBytes plus the allowance inside a 32-bit int.
func TestTrailerAllowance(t *testing.T) {
	hugeAPE := tagtest.APEv2(0, true)[:32] // header block only
	binary.LittleEndian.PutUint32(hugeAPE[12:], 0xFFFFFFFF)
	tests := []struct {
		name     string
		b        []byte
		want     int
		wantSize int64
	}{
		{"frame header", []byte{0xFF, 0xFB, 0x90, 0x00}, 0, 0},
		{"id3v1", tagtest.ID3v1(), tag.ID3v1Size, tag.ID3v1Size},
		{"lyrics3v2 without its end marker", tagtest.Lyrics3v2(100)[:64], tag.MaxLyrics3Size, 0},
		{"apev2 header declaring 4 GiB", hugeAPE, maxTrailerAllowance, 0xFFFFFFFF + 32},
	}
	for _, tt := range tests {
		if got, size := trailerAllowance(tt.b); got != tt.want || size != tt.wantSize {
			t.Errorf("%s: trailerAllowance = (%d, %d), want (%d, %d)", tt.name, got, size, tt.want, tt.wantSize)
		}
	}
}

// TestStreamingLeadingGarbage feeds leading garbage before a real Xing/Info+LAME
// stream. The decoder must resync to the first real frame and parse its tag at
// fi.FrameOffset (not offset 0), so both Info and the full PCM output match a
// clean decode of the same stream. The 1000-byte row is a short lead-in; the
// large rows are far more than the budget a gap after the first frame gets
// (resyncBudgetBytes), so a leading run falling back to that smaller budget
// fails them.
func TestStreamingLeadingGarbage(t *testing.T) {
	const path = fixturesDir + "/sine48m_128.mp3"
	raw := readFixture(t, path)

	clean, err := NewDecoder(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("NewDecoder(clean): %v", err)
	}
	wantInfo := clean.Info()
	cleanOut, err := readAllFromDecoder(clean)
	if err != nil {
		t.Fatalf("read clean: %v", err)
	}

	// The sizes are literal (900000 is under the 1 MiB the NewDecoder doc
	// promises) so that changing the budget constant moves the limit and not
	// the input; the large size is the budget less one window.
	for _, n := range []int{1000, 900_000, leadingJunkBudgetBytes - resyncWindowBytes} {
		t.Run(fmt.Sprintf("%d bytes", n), func(t *testing.T) {
			garbage := make([]byte, n) // zero bytes: no frame sync anywhere
			stream := make([]byte, 0, len(garbage)+len(raw))
			stream = append(stream, garbage...)
			stream = append(stream, raw...)

			d, err := NewDecoder(bytes.NewReader(stream))
			if err != nil {
				t.Fatalf("NewDecoder(garbage-prefixed): %v", err)
			}
			if got := d.Info(); got != wantInfo {
				t.Errorf("Info after leading garbage = %+v, want %+v", got, wantInfo)
			}
			out, err := readAllFromDecoder(d)
			if err != nil {
				t.Fatalf("read garbage-prefixed: %v", err)
			}
			if !bytes.Equal(out, cleanOut) {
				t.Errorf("output after leading garbage differs: got %d bytes, want %d", len(out), len(cleanOut))
			}
		})
	}
}

// TestStreamingLeadingGarbageOverBudget puts twice the documented 1 MiB of
// leading zeros in front of a real stream. The decoder must give up with
// ErrCorruptStream instead of scanning on to the stream, so the leading budget
// is bounded by the figure NewDecoder documents and not only by the sizes of
// TestStreamingLeadingGarbage.
func TestStreamingLeadingGarbageOverBudget(t *testing.T) {
	raw := readFixture(t, fixturesDir+"/sine48m_128.mp3")
	stream := slices.Concat(make([]byte, 2<<20), raw)
	if _, err := NewDecoder(bytes.NewReader(stream)); !errors.Is(err, mp3.ErrCorruptStream) {
		t.Fatalf("NewDecoder after 2 MiB of leading zeros = %v, want mp3.ErrCorruptStream", err)
	}
}

// TestStreamingResyncBudget appends a garbage run far larger than the resync
// budget after valid audio. The decoder must give up with ErrCorruptStream
// after a bounded scan, never reading the whole garbage run or hanging. A tag
// right after the audio raises the budget by its declared size, so an ID3v1
// lead adds its 128 bytes to the bound; the bound's read-ahead slack means the
// row catches an allowance that is unbounded or far above the declared size.
// A tag before the first audio frame raises nothing: a leading APEv2 header
// that declares 1 GiB still fails within the leading budget, which is the
// larger of the two budgets and applies only before the first audio frame; the
// rows after audio pin that it does not leak into a mid-stream gap.
func TestStreamingResyncBudget(t *testing.T) {
	plain := plainCBRFrames(t, fixturesDir+"/sine44s_128.mp3")
	garbage := make([]byte, 2*leadingJunkBudgetBytes) // zero bytes: no frame sync anywhere
	hugeAPE := tagtest.APEv2(0, true)[:32]            // header block only
	binary.LittleEndian.PutUint32(hugeAPE[12:], 1<<30)
	tests := []struct {
		name  string
		audio []byte // frames before the lead
		lead  []byte // bytes between the audio and the garbage
		extra int64  // the budget the lead may add
		base  int64  // the budget that applies without a lead
	}{
		{"zeros", plain, nil, 0, resyncBudgetBytes},
		{"zeros after an ID3v1 tag", plain, tagtest.ID3v1(), tag.ID3v1Size, resyncBudgetBytes},
		{"zeros after a leading APEv2 header declaring 1 GiB", nil, hugeAPE, 0, leadingJunkBudgetBytes},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stream := slices.Concat(tt.audio, tt.lead, garbage)
			cr := &countingReader{r: bytes.NewReader(stream)}
			d, err := NewDecoder(cr)
			if err == nil {
				_, err = readAllFromDecoder(d)
			}
			if !errors.Is(err, mp3.ErrCorruptStream) {
				t.Fatalf("decode error = %v, want mp3.ErrCorruptStream", err)
			}

			limit := int64(len(tt.audio)) + tt.base + tt.extra + resyncWindowBytes + 2*readerBufSize
			if cr.n > limit {
				t.Errorf("read %d bytes before giving up, want <= %d (unbounded scan)", cr.n, limit)
			}
			if cr.n >= int64(len(stream)) {
				t.Errorf("read the entire %d-byte garbage run; the scan is not bounded", len(stream))
			}
		})
	}
}

// TestStreamingResyncDiscardAndRetain drives the discard-and-retain branch that
// TestStreamingLeadingGarbage (1000 bytes) never reaches: more than
// resyncWindowBytes of leading garbage, so a full resync window is all garbage
// and its head is discarded while a frame-sized tail is retained. The garbage
// length is derived so the first real frame's header lands in the unconfirmable
// tail of a resync window (its body plus the following header overruns the
// window, so DecodeFrame cannot confirm it in place). The retained tail must
// carry that header across the discard boundary to the next window, where it is
// confirmed and decoded. The recovered audio must be bit-exact to a clean
// decode.
//
// What this pins: the discard-and-retain path preserves a boundary-straddling
// frame. Dropping the retained tail (retaining nothing) makes the resync skip
// past that frame and corrupts the output, and this test goes RED for that
// regression (verified by mutation: discard := len(d.frameBuf)).
//
// What this does NOT pin: the exact size of the retained tail. With a fixed-size
// CBR fixture, retaining maxFrameBytes vs maxFrameBytes+frameHeaderSize, and
// over-retaining (discard := resyncRetainBytes), are all byte-identical here:
// the frame header never lands in the last frameHeaderSize bytes of a window,
// and over-retaining only keeps a superset. Pinning the exact hdrSize margin
// needs a near-maxFrameBytes free-format frame straddling a 4-byte gap, which no
// current fixture provides; that discrimination is a T7/fuzz carry-forward.
func TestStreamingResyncDiscardAndRetain(t *testing.T) {
	raw := plainCBRFrames(t, fixturesDir+"/sine44s_32.mp3")
	clean := decodeAllBytes(t, bytes.NewReader(raw))

	frameLen, ok := frameLength(raw)
	if !ok {
		t.Fatalf("first frame header not decodable")
	}
	// Land the first real frame's header inside the unconfirmable tail of the
	// second resync window. Windows the resync advances over end at multiples of
	// resyncWindowBytes, and a header within a frame length of a window's end
	// cannot be confirmed in place; half a frame in keeps a margin on both sides
	// of that tail. This straddles the discard boundary, so only a retained tail
	// carries it across.
	garbageLen := 2*resyncWindowBytes - frameLen/2
	if garbageLen <= resyncWindowBytes || garbageLen >= resyncBudgetBytes {
		t.Fatalf("derived garbage length %d outside the resync window/budget range", garbageLen)
	}
	garbage := make([]byte, garbageLen)
	stream := make([]byte, 0, len(garbage)+len(raw))
	stream = append(stream, garbage...)
	stream = append(stream, raw...)

	got := decodeAllBytes(t, bytes.NewReader(stream))
	if !bytes.Equal(got, clean) {
		t.Fatalf("audio after %d bytes of garbage differs from clean decode: got %d bytes, want %d",
			garbageLen, len(got), len(clean))
	}
}

// TestStreamingTruncatedFrameAtEOF cuts a valid stream mid-final-frame, leaving
// a valid frame header whose declared length overruns the remaining bytes. That
// is a truncated frame, which must surface as ErrCorruptStream, not a clean end.
func TestStreamingTruncatedFrameAtEOF(t *testing.T) {
	plain := plainCBRFrames(t, fixturesDir+"/sine44s_128.mp3")
	flen, ok := frameLength(plain)
	if !ok {
		t.Fatalf("frame header not decodable")
	}
	truncated := plain[:len(plain)-flen/2] // drop half the final frame's body

	d, err := NewDecoder(bytes.NewReader(truncated))
	if err != nil {
		t.Fatalf("NewDecoder: %v", err)
	}
	if _, err := readAllFromDecoder(d); !errors.Is(err, mp3.ErrCorruptStream) {
		t.Fatalf("read error = %v, want mp3.ErrCorruptStream", err)
	}
}

// readerKinds wraps a stream as a seekable source and as a non-seekable one, so
// a test covers both of the decoder's source paths.
var readerKinds = []struct {
	name     string
	wrap     func([]byte) io.Reader
	seekable bool
}{
	{"seekable", func(b []byte) io.Reader { return bytes.NewReader(b) }, true},
	{"non-seekable", func(b []byte) io.Reader { return readerOnly{bytes.NewReader(b)} }, false},
}

// TestStreamingTrailerMatchesTagless appends a trailer that is not a frame to a
// valid stream. The trailer is trailing non-frame bytes, not a truncated frame:
// the decode must end cleanly, emit exactly the tagless stream's audio (the
// last frame included, and the gapless tail trimmed from it as usual) and
// report the same TotalSamples, seekable or not. That holds for a tag larger
// than the resync budget (its declared size raises the budget, and the
// duration estimate leaves it out) and for any trailer after a stream whose
// LAME gapless tag says where the audio ends.
func TestStreamingTrailerMatchesTagless(t *testing.T) {
	tagged := readFixture(t, fixturesDir+"/sine44s_128.mp3") // Xing + LAME gapless tag
	plain := plainCBRFrames(t, fixturesDir+"/sine44s_128.mp3")
	// The Xing tag without its LAME extension: an exact total, but no gapless
	// window to end the stream before the trailer.
	xingOnly := bytes.Clone(tagged)
	info := bytes.Index(xingOnly, []byte("Info"))
	copy(xingOnly[info+bytes.Index(xingOnly[info:], []byte("LAME")):], "XXXX")
	tests := []struct {
		name    string
		src     []byte
		trailer []byte
		// seekableOnly marks a trailer only the end probe of a seekable source
		// can recognize where it begins.
		seekableOnly bool
	}{
		{"gapless id3v1", tagged, tagtest.ID3v1(), false},
		{"gapless 1 junk byte", tagged, []byte{0x55}, false},
		{"plain cbr id3v1", plain, tagtest.ID3v1(), false},
		{"plain cbr apev2 over the resync budget", plain, tagtest.APEv2(200<<10, true), false},
		{"plain cbr lyrics3v2 over the resync budget", plain, slices.Concat(tagtest.Lyrics3v2(150<<10), tagtest.ID3v1()), false},
		{"gapless zero padding over the resync budget", tagged, make([]byte, 200<<10), false},
		{"plain cbr apev2 without header over the resync budget", plain, tagtest.APEv2(200<<10, false), true},
		{"plain cbr two apev2 tags over the resync budget", plain, slices.Concat(tagtest.APEv2(150<<10, true), tagtest.APEv2(150<<10, true)), false},
		{"plain cbr id3v2 footer, lyrics3v2 and id3v1 over the resync budget", plain,
			slices.Concat(tagtest.ID3v2(150<<10, true), tagtest.Lyrics3v2(150<<10), tagtest.ID3v1()), false},
		{"xing without lame, apev2 without header over the resync budget", xingOnly, tagtest.APEv2(200<<10, false), true},
	}
	for _, tt := range tests {
		for _, rd := range readerKinds {
			if tt.seekableOnly && !rd.seekable {
				continue
			}
			t.Run(tt.name+"/"+rd.name, func(t *testing.T) {
				decode := func(b []byte) ([]byte, Info) {
					d, err := NewDecoder(rd.wrap(b))
					if err != nil {
						t.Fatalf("NewDecoder: %v", err)
					}
					out, err := readAllFromDecoder(d)
					if err != nil {
						t.Fatalf("decode must end cleanly, got %v", err)
					}
					return out, d.Info()
				}
				stream := slices.Concat(tt.src, tt.trailer)
				want, wantInfo := decode(tt.src)
				got, gotInfo := decode(stream)
				if !bytes.Equal(got, want) {
					t.Errorf("output with trailer = %d bytes, want the tagless %d bytes", len(got), len(want))
				}
				if gotInfo.TotalSamples != wantInfo.TotalSamples {
					t.Errorf("TotalSamples with trailer = %d, want the tagless %d", gotInfo.TotalSamples, wantInfo.TotalSamples)
				}
				if !rd.seekable {
					return
				}
				// A seek near the end reads to the same clean end.
				d, err := NewDecoder(rd.wrap(stream))
				if err != nil {
					t.Fatalf("NewDecoder: %v", err)
				}
				const tail = 100
				frameBytes := wantInfo.Channels * bytesPerS16Sample
				if _, err := d.SeekToSample(int64(len(want)/frameBytes - tail)); err != nil {
					t.Fatalf("SeekToSample: %v", err)
				}
				out, err := readAllFromDecoder(d)
				if err != nil {
					t.Fatalf("decode after the seek must end cleanly, got %v", err)
				}
				if !bytes.Equal(out, want[len(want)-tail*frameBytes:]) {
					t.Errorf("output after the seek = %d bytes, want the tagless last %d bytes", len(out), tail*frameBytes)
				}
			})
		}
	}
}

// errAtEOFReader reads its source and reports err where the source would report
// io.EOF, standing in for a source that fails right after its last byte.
type errAtEOFReader struct {
	r   io.Reader
	err error
}

func (e errAtEOFReader) Read(p []byte) (int, error) {
	n, err := e.r.Read(p)
	if errors.Is(err, io.EOF) {
		err = e.err
	}
	return n, err
}

// failingEndSeeker is a seekable source that reports err where it would report
// io.EOF. withLast makes it return err together with its last bytes instead of
// after them, and noLen makes it refuse SeekEnd, so its length is unknown.
type failingEndSeeker struct {
	r               *bytes.Reader
	err             error
	withLast, noLen bool
}

func (f *failingEndSeeker) Read(p []byte) (int, error) {
	n, err := f.r.Read(p)
	if errors.Is(err, io.EOF) || (err == nil && f.withLast && f.r.Len() == 0) {
		err = f.err
	}
	return n, err
}

func (f *failingEndSeeker) Seek(offset int64, whence int) (int64, error) {
	if f.noLen && whence == io.SeekEnd {
		return 0, errors.New("pcm_test: seek end unsupported")
	}
	return f.r.Seek(offset, whence)
}

// TestSeekNearEndReportsReadError seeks close to the end of a source that fails
// after its last byte: the seek must land, every sample decodable from the
// bytes read must come out, and only then the source's error. Without a length
// a seek past the end cannot tell the failure from the end, so it reports the
// source's error, never mp3.ErrCorruptStream.
func TestSeekNearEndReportsReadError(t *testing.T) {
	plain := plainCBRFrames(t, fixturesDir+"/sine44s_128.mp3")
	whole := decodeAllBytes(t, bytes.NewReader(plain))
	const spf, frameBytes = 1152, 2 * bytesPerS16Sample // stereo S16
	emitted := int64(len(whole) / frameBytes)
	errSource := errors.New("source failed")

	for _, withLast := range []bool{false, true} {
		for _, s := range []int64{emitted - 1, emitted - spf, emitted - 3*spf, emitted - 5*spf} {
			t.Run(fmt.Sprintf("with last bytes %v/sample %d", withLast, s), func(t *testing.T) {
				d, err := NewDecoder(&failingEndSeeker{r: bytes.NewReader(plain), err: errSource, withLast: withLast})
				if err != nil {
					t.Fatalf("NewDecoder: %v", err)
				}
				landed, err := d.SeekToSample(s)
				if err != nil || landed != s {
					t.Fatalf("SeekToSample(%d) = (%d, %v), want (%d, nil)", s, landed, err, s)
				}
				got, err := readAllFromDecoder(d)
				if !errors.Is(err, errSource) {
					t.Errorf("decode after the seek ended with %v, want the source's error", err)
				}
				if !bytes.Equal(got, whole[s*frameBytes:]) {
					t.Errorf("decoded %d bytes before the error, want the %d bytes Read has from %d", len(got), len(whole)-int(s)*frameBytes, s)
				}
			})
		}
	}

	t.Run("trailing tag", func(t *testing.T) {
		// The stream ends where the end probe found the tag, and the source
		// failure the read-ahead met is still reported.
		d, err := NewDecoder(&failingEndSeeker{r: bytes.NewReader(slices.Concat(plain, tagtest.ID3v1())), err: errSource})
		if err != nil {
			t.Fatalf("NewDecoder: %v", err)
		}
		got, err := readAllFromDecoder(d)
		if !errors.Is(err, errSource) {
			t.Errorf("decode ended with %v, want the source's error", err)
		}
		if !bytes.Equal(got, whole) {
			t.Errorf("decoded %d bytes before the error, want all %d", len(got), len(whole))
		}
	})

	t.Run("no length, past the end", func(t *testing.T) {
		d, err := NewDecoder(&failingEndSeeker{r: bytes.NewReader(plain), err: errSource, noLen: true})
		if err != nil {
			t.Fatalf("NewDecoder: %v", err)
		}
		if _, err := d.SeekToSample(emitted + 1000); !errors.Is(err, errSource) || errors.Is(err, mp3.ErrCorruptStream) {
			t.Fatalf("SeekToSample past the end = %v, want the source's error", err)
		}
	})
}

// TestStreamingGaplessEndReportsReadError pins what the gapless early end does
// with a source failure. The stream's LAME tag and frame count say where the
// audio ends, and junk follows it; the source then fails instead of reporting
// io.EOF, and the decoder's read-ahead meets that failure while the last frames
// decode. Every playable sample must still come out, and the failure must then
// be reported: the early end stops the decoder from searching and reading the
// trailer, but it does not hide an error the source has already returned.
func TestStreamingGaplessEndReportsReadError(t *testing.T) {
	tagged := readFixture(t, fixturesDir+"/sine44s_128.mp3") // Xing + LAME gapless tag
	clean, err := NewDecoder(bytes.NewReader(tagged))
	if err != nil {
		t.Fatalf("NewDecoder: %v", err)
	}
	want, err := readAllFromDecoder(clean)
	if err != nil {
		t.Fatalf("clean decode: %v", err)
	}

	errSource := errors.New("source failed")
	src := slices.Concat(tagged, tagtest.Filler(1000))
	d, err := NewDecoder(errAtEOFReader{bytes.NewReader(src), errSource})
	if err != nil {
		t.Fatalf("NewDecoder: %v", err)
	}
	got, err := readAllFromDecoder(d)
	if !errors.Is(err, errSource) {
		t.Errorf("decode ended with %v, want the source's error", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("decoded %d bytes before the error, want all %d playable bytes", len(got), len(want))
	}

	// More than the steady window's worth of filler behind the last frame: the
	// check for a frame after the counted ones reads only that frame's header,
	// so the source's failure past the filler is never met and the stream ends
	// cleanly. The 1000-byte case above ends inside the steady window.
	d, err = NewDecoder(errAtEOFReader{bytes.NewReader(slices.Concat(tagged, tagtest.Filler(4000))), errSource})
	if err != nil {
		t.Fatalf("NewDecoder: %v", err)
	}
	got, err = readAllFromDecoder(d)
	if err != nil {
		t.Errorf("decode with 4000 filler bytes ended with %v, want a clean end", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("decoded %d bytes with 4000 filler bytes, want all %d playable bytes", len(got), len(want))
	}

	// A degenerate LAME window ends the stream before any sample, inside the
	// construction decode: a failing source reports its own error there, a
	// clean one mp3.ErrCorruptStream saying the window leaves nothing to play.
	// The first window ends at the frame count, before the head trim; the second
	// ends inside the first audio frame. The stream ends at its counted frames,
	// since frames after them would play on.
	plain := plainCBRFrames(t, fixturesDir+"/sine44s_128.mp3")
	for _, c := range []struct {
		name           string
		frames         uint32
		delay, padding int
	}{
		{"window ends at the frame count", 2, 4000, 0},
		{"window ends inside the first frame", 1, 300, 1029},
	} {
		short := tagged[:len(tagged)-len(plain)+frameStarts(plain)[c.frames]] // tag frame and the counted frames
		degenerate := setLAMEWindow(t, setInfoFrameCount(t, short, c.frames), c.delay, c.padding)
		if _, err := NewDecoder(errAtEOFReader{bytes.NewReader(degenerate), errSource}); !errors.Is(err, errSource) || errors.Is(err, mp3.ErrCorruptStream) {
			t.Errorf("%s: NewDecoder on a failing source = %v, want the source's error", c.name, err)
		}
		_, err := NewDecoder(bytes.NewReader(degenerate))
		if !errors.Is(err, mp3.ErrCorruptStream) || !strings.Contains(err.Error(), "gapless window") {
			t.Errorf("%s: NewDecoder on a clean source = %v, want mp3.ErrCorruptStream naming the gapless window", c.name, err)
		}
	}
	// Bytes with no frame in them are not blamed on a gapless window.
	_, err = NewDecoder(bytes.NewReader(tagtest.Filler(3000)))
	if !errors.Is(err, mp3.ErrCorruptStream) || !strings.Contains(err.Error(), "no MP3 frame found") {
		t.Errorf("NewDecoder on bytes with no frame = %v, want mp3.ErrCorruptStream saying no frame was found", err)
	}
}

// TestStreamingBytesAfterFrameMatchesFrameAPI inserts non-frame bytes at a frame
// boundary in the middle of a stream: more junk than pcm's steady read window,
// and a tag larger than the resync budget. pcm reads the stream in windows
// while a whole-buffer frame API caller sees it at once; for a stream whose
// headers carry the frame size, a frame's fate must not depend on that split,
// so both must decode the same samples, seekable or not.
func TestStreamingBytesAfterFrameMatchesFrameAPI(t *testing.T) {
	plain := plainCBRFrames(t, fixturesDir+"/sine44s_128.mp3")
	at := 0
	for at < len(plain)/2 { // the frame boundary at or after the middle
		flen, ok := frameLength(plain[at:])
		if !ok {
			t.Fatalf("frame header at %d not decodable", at)
		}
		at += flen
	}
	other := plainCBRFrames(t, fixturesDir+"/sine44s_32.mp3") // 16 kHz
	otherOffs := frameStarts(other)
	tests := []struct {
		name   string
		insert []byte
	}{
		{"3000 junk bytes", tagtest.Filler(3000)},
		{"ID3v2 tag over the resync budget", tagtest.ID3v2(200<<10, false)},
		// A single frame of another format that the decoder does not accept
		// (its main data lies in a bit reservoir it does not have), then the
		// tag: the tag still raises the budget.
		{"an unaccepted frame, then an ID3v2 tag over the resync budget",
			slices.Concat(other[otherOffs[1]:otherOffs[2]], tagtest.ID3v2(200<<10, false))},
	}
	for _, tt := range tests {
		stream := slices.Concat(plain[:at], tt.insert, plain[at:])
		want := decodeAllFloat32ViaFrameAPI(t, stream, 0, 0)

		for _, rd := range readerKinds {
			t.Run(tt.name+"/"+rd.name, func(t *testing.T) {
				d, err := NewDecoder(rd.wrap(stream), WithF32())
				if err != nil {
					t.Fatalf("NewDecoder: %v", err)
				}
				got, err := readAllFromDecoder(d)
				if err != nil {
					t.Fatalf("decode must end cleanly, got %v", err)
				}
				assertF32Equal(t, float32BytesFromLE(t, got), want, "pcm vs whole-buffer frame API")
			})
		}
	}
}

// TestStreamingTagTrailerDuration checks that the tags trailing the audio are
// excluded from the CBR byte span, so they do not inflate the estimated frame
// count. The audio is trimmed to just short of a whole number of nominal
// frames, so a trailer counted as audio rolls the frame count up by one.
func TestStreamingTagTrailerDuration(t *testing.T) {
	plain := plainCBRFrames(t, fixturesDir+"/sine44s_128.mp3")
	flen, ok := frameLength(plain)
	if !ok {
		t.Fatalf("frame header not decodable")
	}
	// 32525 bytes: 77.8 nominal frames of 417.96 bytes (128 kbps at 44.1 kHz),
	// so the 128-byte ID3v1 tag counted as audio crosses into frame 78.
	base := plain[:len(plain)-len(plain)%flen-1]

	tests := []struct {
		name    string
		trailer []byte
	}{
		{"id3v1", tagtest.ID3v1()},
		{"lyrics3v2, apev2 and id3v1", slices.Concat(tagtest.Lyrics3v2(5), tagtest.APEv2(64, true), tagtest.ID3v1())},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d, err := NewDecoder(bytes.NewReader(slices.Concat(base, tt.trailer)))
			if err != nil {
				t.Fatalf("NewDecoder: %v", err)
			}
			spf := uint64(samplesPerFrame(d.Info().SampleRate))
			wantFrames := uint64(len(base) / flen)
			if got := d.Info().TotalSamples; got != wantFrames*spf {
				t.Errorf("TotalSamples with the trailer = %d, want %d (%d frames * %d); trailer not excluded",
					got, wantFrames*spf, wantFrames, spf)
			}
		})
	}
}

// buriedHeaderBlob returns a size-byte non-frame trailer whose first bytes carry
// no sync word but which hides a byte-valid MPEG-1 Layer III header (128 kbps,
// 44.1 kHz, declared length 417) close enough to the end that the declared frame
// overruns the bytes present. It models the adversarial case truncatedFrame must
// not misread: a binary trailer that coincidentally satisfies frameLength at a
// deep offset. The header lands at size-frameHeaderSize-2, so a scan that trusts
// any offset sees "417 bytes promised, 6 present" and wrongly cries truncation.
func buriedHeaderBlob(size int) []byte {
	blob := tagtest.Filler(size)
	copy(blob[size-frameHeaderSize-2:], []byte{0xFF, 0xFB, 0x90, 0x00})
	return blob
}

// TestTruncatedFrameOffsetZeroOnly pins the discriminator truncatedFrame uses: a
// genuine final frame cut short begins exactly where the decoder expected the
// next sync, at offset 0 of the leftover buffer, because every complete frame
// before it was already consumed and compacted away. A valid-looking header at a
// deeper offset is trailing junk (an ID3v1 tag, a binary blob) and must report a
// clean end, never mp3.ErrCorruptStream.
func TestTruncatedFrameOffsetZeroOnly(t *testing.T) {
	tests := []struct {
		name string
		buf  []byte
		want bool
	}{
		{
			// MPEG-1 Layer III, 128 kbps, 44.1 kHz: 417 bytes declared, 6 present.
			name: "header at offset 0, declared length overruns",
			buf:  []byte{0xFF, 0xFB, 0x90, 0x00, 0xAA, 0xBB},
			want: true,
		},
		{
			// The same header buried at offset 5 behind an ID3v1 "TAG" magic.
			name: "valid-looking header at a deeper offset",
			buf:  []byte{0x54, 0x41, 0x47, 0x00, 0x00, 0xFF, 0xFB, 0x90, 0x00},
			want: false,
		},
		{
			name: "full ID3v1 trailer hiding a header near its end",
			buf:  append(tagtest.ID3v1()[:tag.ID3v1Size-6], 0xFF, 0xFB, 0x90, 0x00, 0x11, 0x22),
			want: false,
		},
		{
			name: "binary blob hiding a header near its end",
			buf:  buriedHeaderBlob(64),
			want: false,
		},
		{
			name: "plain ID3v1 trailer, no sync anywhere",
			buf:  tagtest.ID3v1(),
			want: false,
		},
		{
			// A complete-but-unconfirmable final frame: all 417 bytes present.
			name: "header at offset 0, whole frame present",
			buf:  append([]byte{0xFF, 0xFB, 0x90, 0x00}, make([]byte, 413)...),
			want: false,
		},
		{
			name: "empty buffer",
			buf:  nil,
			want: false,
		},
		{
			name: "too short for a header",
			buf:  []byte{0xFF, 0xFB, 0x90},
			want: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := truncatedFrame(tt.buf); got != tt.want {
				t.Errorf("truncatedFrame(%d bytes) = %v, want %v", len(tt.buf), got, tt.want)
			}
		})
	}
}

// TestStreamingTrailingBinaryBlobClean appends a large non-frame binary trailer
// that hides a byte-valid frame header near its end. The trailer is longer than
// a resync window, so the discard-and-retain path drops the confirmed garbage
// and the leftover the EOF check finally sees is pure junk: no sync at offset 0,
// a valid-looking header deep inside. That is a clean end, and every frame of
// the stream, the last one included, must already have been emitted. Scanning
// every offset for a header instead reads the buried match as a
// promised-but-cut frame and fails this healthy stream with
// mp3.ErrCorruptStream.
func TestStreamingTrailingBinaryBlobClean(t *testing.T) {
	plain := plainCBRFrames(t, fixturesDir+"/sine44s_128.mp3")
	clean := decodeAllBytes(t, bytes.NewReader(plain))

	// A full resync window plus its retained tail: the length exceeds the
	// resyncWindowBytes discard threshold, so at least one discard-and-retain
	// runs and the trailer's own bytes become the leftover at EOF.
	blob := buriedHeaderBlob(resyncWindowBytes + resyncRetainBytes)
	if _, ok := frameLength(blob); ok {
		t.Fatal("trailer must not start with a valid frame header, or the deep-offset case is untested")
	}
	if length, ok := frameLength(blob[len(blob)-frameHeaderSize-2:]); !ok || length <= frameHeaderSize+2 {
		t.Fatalf("buried header must be valid and overrun the trailer, got (%d, %v)", length, ok)
	}

	stream := make([]byte, 0, len(plain)+len(blob))
	stream = append(stream, plain...)
	stream = append(stream, blob...)

	d, err := NewDecoder(bytes.NewReader(stream))
	if err != nil {
		t.Fatalf("NewDecoder: %v", err)
	}
	got, err := readAllFromDecoder(d)
	if err != nil {
		t.Fatalf("trailing binary blob must decode cleanly, got %v", err)
	}
	// The last frame is decoded while the blob still fills the read window (the
	// source is not at EOF yet), so the trailer costs no audio at all.
	if !bytes.Equal(got, clean) {
		t.Fatalf("audio with trailing blob = %d bytes, want the clean decode's %d bytes", len(got), len(clean))
	}
}

// flipMiddleByte returns a copy of raw with its middle byte inverted.
func flipMiddleByte(raw []byte) []byte {
	out := bytes.Clone(raw)
	if len(out) > 0 {
		out[len(out)/2] ^= 0xFF
	}
	return out
}

// TestStreamingNoPanicFuzzSeeds decodes fixtures, the corrupt fixtures, and
// truncated / bit-flipped / garbage-appended variants of each. None may panic;
// a construction or decode error is acceptable.
func TestStreamingNoPanicFuzzSeeds(t *testing.T) {
	seeds := []string{
		"sine44s_128.mp3", "sine44s_32.mp3", "noise32s_192.mp3", "sine48m_128.mp3",
		"sine44s_free168.mp3", "corrupt_bitflip.mp3", "corrupt_truncated.mp3",
	}
	for _, name := range seeds {
		raw := readFixture(t, fixturesDir+"/"+name)
		garbaged := make([]byte, 0, len(raw)+4096)
		garbaged = append(garbaged, raw...)
		garbaged = append(garbaged, make([]byte, 4096)...)
		variants := map[string][]byte{
			"raw":       raw,
			"truncated": raw[:len(raw)/2],
			"bitflip":   flipMiddleByte(raw),
			"garbaged":  garbaged,
		}
		for label, data := range variants {
			t.Run(name+"/"+label, func(t *testing.T) {
				defer func() {
					if r := recover(); r != nil {
						t.Fatalf("panic decoding %s/%s: %v", name, label, r)
					}
				}()
				d, err := NewDecoder(bytes.NewReader(data))
				if err != nil {
					return // failing to construct is fine; a panic is not
				}
				_, _ = readAllFromDecoder(d) // any error is fine; a panic is not
			})
		}
	}
}
