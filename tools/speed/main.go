// Command speed measures the encoder's realtime factor on WAV files and
// prints a SHA-256 of every encoded stream, so a speed change can be shown to
// leave the output bytes alone.
//
// The method is the frame API: each input is cut to -secs seconds, passed to
// Encoder.EncodeFrame in 1152-sample frames (the short final frame as it is),
// then drained with a nil call, and the hash covers every byte returned. The
// timed section is the encode only: WAV parsing, sample conversion,
// NewEncoder and hashing sit outside it, and the output buffer is sized
// beforehand so appends do not grow it inside the timing.
//
// With -ref the same audio is also timed through ffmpeg's libmp3lame, run as
// a black box child process. ffmpeg's start-up would dominate a short input,
// so the cut segment is written to a temporary WAV and ffmpeg loops it
// (-stream_loop) to at least -ref-secs of audio, and a 50 ms input measures
// the start-up, which is subtracted from the wall and CPU times.
//
// -coders selects the rate-control coders; every (bitrate, coder) pair is its
// own case, and the reference is timed once per bitrate.
//
// -record prints reference hash lines for the inputs; -check re-encodes every
// case of such a list against a local corpus directory, each with the coder
// its line names, and fails on any difference.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/tphakala/go-mp3"
	"github.com/tphakala/go-mp3/internal/enc"
	"github.com/tphakala/go-mp3/internal/quality"
)

// Exit codes. 0 to 3 mean what they mean in tools/quality (main.go:29-32);
// exitUnverified is specific to -check.
const (
	exitOK          = 0
	exitFailed      = 1
	exitSetup       = 2
	exitInterrupted = 3
	exitUnverified  = 4
)

// logf writes to a report or diagnostic sink; a failed write has nowhere
// else to be reported, so it is ignored (as in tools/quality/main.go:393).
func logf(w io.Writer, format string, args ...any) {
	_, _ = fmt.Fprintf(w, format, args...)
}

func main() { os.Exit(realMain()) }

// signalContext returns a context that an interrupt or a termination signal
// cancels. After the first signal the default handler is restored, so a
// second one ends a run that does not wind down (the pattern of
// tools/quality/main.go:44-59).
func signalContext() (context.Context, context.CancelFunc) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	go func() {
		<-ctx.Done()
		stop()
	}()
	return ctx, stop
}

// realMain is separate from main so the signal context's stop runs on return:
// a signal then cancels the run and the deferred temp-dir cleanup executes.
func realMain() int {
	ctx, stop := signalContext()
	defer stop()
	return run(ctx, os.Args[1:], os.Stdout, os.Stderr)
}

// options is the parsed command line.
type options struct {
	secs, runs, refSecs int
	bitrates            []int
	coders              []mp3.Coder
	ref, record, check  bool
	ffmpeg, jsonOut     string
	cpuProfile          string
	list, corpus        string
	inputs              []string
}

// defaultList is relative to the repository root, where `go run ./tools/speed`
// and `task speed` start (the same convention as tools/quality/main.go).
const defaultList = "tools/speed/testdata/output-hashes.txt"

// maxRefSecs bounds -ref-secs to a day of audio, far past any use, so the
// int64 product of seconds and sample rate in refLoops cannot wrap.
const maxRefSecs = 24 * 60 * 60

// coderNames maps every coder the tools can select to its command-line and
// hash-list name. It is local to the tool, as mp3.Coder has no String method
// or parser.
var coderNames = []coderEntry{
	{mp3.CoderExhaustive, "exhaustive"},
	{mp3.CoderFast, "fast"},
}

type coderEntry struct {
	coder mp3.Coder
	name  string
}

// coderName returns the list name of c, or its number when the tool does not
// know it.
func coderName(c mp3.Coder) string {
	for _, cn := range coderNames {
		if cn.coder == c {
			return cn.name
		}
	}
	return strconv.Itoa(int(c))
}

// coderByName is the inverse of coderName for the names in coderNames.
func coderByName(name string) (mp3.Coder, bool) {
	for _, cn := range coderNames {
		if cn.name == name {
			return cn.coder, true
		}
	}
	return 0, false
}

// legalCoders is the text of every coder-name error.
func legalCoders() string {
	names := make([]string, len(coderNames))
	for i, cn := range coderNames {
		names[i] = cn.name
	}
	return "one of " + strings.Join(names, ", ")
}

// parseCoders parses a comma-separated list of distinct coder names, like
// parseKbps.
func parseCoders(s string) ([]mp3.Coder, error) {
	var out []mp3.Coder
	for f := range strings.SplitSeq(s, ",") {
		name := strings.TrimSpace(f)
		c, ok := coderByName(name)
		if !ok {
			return nil, fmt.Errorf("%q is not %s", f, legalCoders())
		}
		if slices.Contains(out, c) {
			return nil, fmt.Errorf("%s is repeated", name)
		}
		out = append(out, c)
	}
	return out, nil
}

// legalKbps is the text of every bitrate error.
const legalKbps = "a legal MPEG-1 Layer III CBR bitrate in kbps (32, 40, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256 or 320)"

func parseOptions(args []string, stderr io.Writer) (*options, error) {
	o := &options{}
	flagSet := flag.NewFlagSet("speed", flag.ContinueOnError)
	flagSet.SetOutput(stderr)
	flagSet.Usage = func() {
		logf(stderr, "usage: speed [flags] file.wav...\n       speed -check -corpus DIR [-list FILE]\n")
		flagSet.PrintDefaults()
	}
	bitrates := flagSet.String("bitrates", "96,128", "comma-separated CBR bitrates in kbps")
	coders := flagSet.String("coders", coderName(mp3.DefaultCoder), "comma-separated rate-control coders ("+legalCoders()+"); -check takes each case's coder from the list")
	flagSet.IntVar(&o.secs, "secs", 30, "seconds of audio taken from the start of each input (0 means the whole file; a shorter file is used whole)")
	flagSet.IntVar(&o.runs, "runs", 3, "timed runs per case; the median is reported")
	flagSet.BoolVar(&o.ref, "ref", false, "also time ffmpeg's libmp3lame on the same audio")
	flagSet.StringVar(&o.ffmpeg, "ffmpeg", "", "ffmpeg binary for -ref (default: ffmpeg on PATH)")
	flagSet.IntVar(&o.refSecs, "ref-secs", 300, "the -ref input is looped to at least this many seconds of audio")
	flagSet.StringVar(&o.jsonOut, "json", "", "also write the timing results as JSON to this file")
	flagSet.StringVar(&o.cpuProfile, "cpuprofile", "", "write a CPU profile of the timing run to this file")
	flagSet.BoolVar(&o.record, "record", false, "print hash list lines for the inputs instead of timing")
	flagSet.BoolVar(&o.check, "check", false, "verify -list against the WAV files in -corpus")
	flagSet.StringVar(&o.list, "list", defaultList, "hash list for -check")
	flagSet.StringVar(&o.corpus, "corpus", "", "corpus directory for -check")
	if err := flagSet.Parse(args); err != nil {
		return nil, err // the flag package has already printed it
	}
	o.inputs = flagSet.Args()
	set := map[string]bool{}
	flagSet.Visit(func(f *flag.Flag) { set[f.Name] = true })

	var err error
	if o.bitrates, err = parseKbps(*bitrates); err != nil {
		return nil, setupError(stderr, fmt.Errorf("-bitrates: %w", err))
	}
	if o.coders, err = parseCoders(*coders); err != nil {
		return nil, setupError(stderr, fmt.Errorf("-coders: %w", err))
	}
	if err := o.validate(set); err != nil {
		return nil, setupError(stderr, err)
	}
	return o, nil
}

// setupError reports err on stderr and returns it, so every parseOptions
// failure is printed there once (the flag package prints its own).
func setupError(stderr io.Writer, err error) error {
	logf(stderr, "speed: %v\n", err)
	return err
}

// validate rejects flag values outside their range and flag combinations
// that have no meaning; set names the flags given explicitly on the command
// line.
func (o *options) validate(set map[string]bool) error {
	switch {
	case o.record && o.check:
		return errors.New("-record and -check are exclusive")
	case o.runs < 1:
		return errors.New("-runs must be at least 1")
	case o.secs < 0:
		return errors.New("-secs must not be negative")
	case o.refSecs < 1 || o.refSecs > maxRefSecs:
		return fmt.Errorf("-ref-secs must be between 1 and %d", maxRefSecs)
	}
	if o.record || o.check {
		for _, name := range []string{"ref", "json", "cpuprofile", "ffmpeg"} {
			if set[name] {
				return fmt.Errorf("-%s only applies to timing runs", name)
			}
		}
	}
	if o.check {
		if set["coders"] {
			return errors.New("-check takes each case's coder from the list, not from -coders")
		}
		if len(o.inputs) > 0 {
			return errors.New("-check takes its files from the list and -corpus, not from arguments")
		}
		if o.corpus == "" {
			return errors.New("-check needs -corpus")
		}
	} else if len(o.inputs) == 0 {
		return errors.New("no input files")
	}
	return nil
}

// parseKbps parses a comma-separated list of distinct legal bitrates in kbps.
// Checking them here makes a bad rate a setup error instead of a failure of
// every case, and keeps a value that would wrap in kbps*1000 from reaching
// the encoder as a different rate under its own label.
func parseKbps(s string) ([]int, error) {
	var out []int
	for f := range strings.SplitSeq(s, ",") {
		v, err := strconv.Atoi(strings.TrimSpace(f))
		if err != nil || !enc.ValidBitrateKbps(v) {
			return nil, fmt.Errorf("%q is not %s", f, legalKbps)
		}
		if slices.Contains(out, v) {
			return nil, fmt.Errorf("%d is repeated", v)
		}
		out = append(out, v)
	}
	return out, nil
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	o, err := parseOptions(args, stderr)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitSetup
	}
	switch {
	case o.check:
		return runCheck(ctx, o, stdout, stderr)
	case o.record:
		return runRecord(ctx, o, stdout, stderr)
	default:
		return runTiming(ctx, o, stdout, stderr)
	}
}

// wavFile is a decoded input and the digest of its bytes.
type wavFile struct {
	name  string // base name only: no directory reaches tracked files or output
	inSHA string // SHA-256 of the file bytes
	rate  int
	ch    [][]float64
}

// readInput reads a file and returns its bytes with their SHA-256.
func readInput(path string) (data []byte, sha string, err error) {
	data, err = os.ReadFile(path)
	if err != nil {
		return nil, "", err
	}
	return data, hashHex(data), nil
}

// decodeWAV parses WAV bytes. It rejects an empty file, which EncodeFrame
// would reject anyway (encoder.go:314-318), and a missing sample rate.
func decodeWAV(name, sha string, data []byte) (*wavFile, error) {
	rate, ch, err := quality.ReadWAV(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	if rate <= 0 || len(ch[0]) == 0 {
		return nil, fmt.Errorf("%s: no audio (rate %d, %d frames)", name, rate, len(ch[0]))
	}
	return &wavFile{name: name, inSHA: sha, rate: rate, ch: ch}, nil
}

// pathErr drops the directory from an *fs.PathError so error text carries the
// base name only. The result still satisfies errors.Is(err, fs.ErrNotExist).
func pathErr(err error) error {
	if pe, ok := errors.AsType[*fs.PathError](err); ok {
		return pe.Err
	}
	return err
}

func loadWAV(path string) (*wavFile, error) {
	name := filepath.Base(path)
	data, sha, err := readInput(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", name, pathErr(err))
	}
	return decodeWAV(name, sha, data)
}

// cut returns the first secs seconds of the file (all of it when secs is 0 or
// the file is not longer than that, however large secs is) as the encoder's
// float32 input, and as the float64 segment the reference input is written
// from. The encoder input goes through
// Quantize16 so it carries exactly the samples a reader of the 16-bit
// reference WAV sees: for a 16-bit source that is the identity, and other
// bit depths reach both encoders quantized to 16 bits.
func (w *wavFile) cut(secs int) (pcm [][]float32, seg [][]float64) {
	n := len(w.ch[0])
	// Compared in whole seconds, so no secs value can overflow a sample count.
	if secs > 0 && w.rate > 0 && secs <= n/w.rate {
		n = secs * w.rate
	}
	pcm = make([][]float32, len(w.ch))
	seg = make([][]float64, len(w.ch))
	for c := range w.ch {
		seg[c] = w.ch[c][:n]
		q := quality.Quantize16(seg[c])
		pcm[c] = make([]float32, n)
		for i, v := range q {
			pcm[c][i] = float32(v)
		}
	}
	return pcm, seg
}

// streamCap bounds the encoded size of frames sample frames at kbps: one
// 144*bitrate/rate byte frame (plus a padding byte) per 1152 samples, with
// slack for the partial frame and the drain.
func streamCap(frames, rate, kbps int) int {
	return (frames/mp3.FrameSize + 3) * (144000*kbps/rate + 1)
}

// encodeStream encodes pcm and appends the stream to out; a nil out is sized
// with streamCap only after the encoder has accepted rate and kbps. Only the
// encode loop and the drain are timed.
func encodeStream(pcm [][]float32, rate, kbps int, coder mp3.Coder, out []byte) (stream []byte, elapsed time.Duration, err error) {
	e, err := mp3.NewEncoder(mp3.EncoderConfig{SampleRate: rate, Channels: len(pcm), Bitrate: kbps * 1000, Coder: coder})
	if err != nil {
		return out, 0, err
	}
	n := len(pcm[0])
	if out == nil {
		out = make([]byte, 0, streamCap(n, rate, kbps))
	}
	views := make([][]float32, len(pcm))
	start := time.Now()
	for pos := 0; pos < n; pos += mp3.FrameSize {
		end := min(pos+mp3.FrameSize, n)
		for c := range views {
			views[c] = pcm[c][pos:end]
		}
		if out, err = e.EncodeFrame(out, views); err != nil {
			return out, time.Since(start), err
		}
	}
	out, err = e.EncodeFrame(out, nil)
	return out, time.Since(start), err
}

func hashHex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
