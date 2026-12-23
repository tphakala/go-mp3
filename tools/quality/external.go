package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// tools holds the resolved paths of the black-box binaries ("" means absent)
// and the reference producer run() resolved from them. The zero ref (refNone)
// makes every reference encode fail rather than guess.
type tools struct {
	ffmpeg string
	ref    refEncoder
	*scorers
}

type scorers struct {
	visqol, peaq string
	bandHz       int // the scored files hold the content up to here; 0 for all of it
	cacheDir     string
	identity     map[string]string
	hits         atomic.Int64
}

// detectTools resolves each binary: an explicit non-empty flag is looked up
// as given (a path or a name on PATH), otherwise the default name is looked
// up on PATH. Absence is not an error here; callers decide. The lame path is
// returned on its own: it only feeds resolveReference, which turns it into
// tools.ref.
func detectTools(lameFlag, visqolFlag, peaqFlag string) (tl tools, lame string) {
	look := func(flag, def string) string {
		name := def
		if flag != "" {
			name = flag
		}
		if p, err := exec.LookPath(name); err == nil {
			// Version probes and case commands run in different directories.
			abs, _ := filepath.Abs(p)
			return abs
		}
		return ""
	}
	return tools{
		ffmpeg:  look("", "ffmpeg"),
		scorers: &scorers{visqol: look(visqolFlag, "visqol"), peaq: look(peaqFlag, "peaq-odg")},
	}, look(lameFlag, "lame")
}

// firstVersionLine returns the first line of `bin flag`, or unknownVersion when
// bin is empty, cannot be run, or prints nothing. Shared by lameVersion,
// ffmpegVersion and the score cache's scorer fingerprint.
func firstVersionLine(ctx context.Context, bin, flag string) string {
	if bin == "" {
		return unknownVersion
	}
	out, err := probeOutput(ctx, bin, flag)
	if err != nil {
		return unknownVersion
	}
	line, _, _ := strings.Cut(string(out), "\n")
	if line = strings.TrimSpace(line); line == "" {
		return unknownVersion // a build that prints its banner elsewhere
	}
	return line
}

// lameVersion returns the first line of `lame --version`, or unknownVersion.
func lameVersion(ctx context.Context, lame string) string {
	return firstVersionLine(ctx, lame, "--version")
}

// refKind names how the LAME-family reference MP3 is produced. libmp3lame is
// the LAME library either way; the difference is only which binary drives it.
type refKind int

const (
	refNone       refKind = iota // unresolved: encoding with it is an error
	refLameBinary                // the standalone `lame` binary
	refFFmpegLAME                // ffmpeg's libmp3lame encoder
)

// refEncoder is the resolved reference producer: which kind, and the path of
// the binary that runs it.
type refEncoder struct {
	kind refKind
	bin  string
}

// ffmpegVersion returns the first line of `ffmpeg -version`, or unknownVersion.
func ffmpegVersion(ctx context.Context, ffmpeg string) string {
	return firstVersionLine(ctx, ffmpeg, "-version")
}

// ffmpegHasLibmp3lame reports whether the ffmpeg binary was built with the
// libmp3lame encoder. ffmpeg can be present without it (a build without
// --enable-libmp3lame), so choosing it as the reference producer without this
// check would let setup succeed and then fail every case with a cryptic
// per-encode "Unknown encoder" error instead of one clear setup error. An empty
// path, or an ffmpeg that cannot be run, reports absent.
func ffmpegHasLibmp3lame(ctx context.Context, ffmpeg string) bool {
	if ffmpeg == "" {
		return false
	}
	out, err := probeOutput(ctx, ffmpeg, "-hide_banner", "-encoders")
	if err != nil {
		return false
	}
	return bytes.Contains(out, []byte("libmp3lame"))
}

// probeOutput runs a short setup probe and returns its stdout. The probe is
// killed after 10 s, and WaitDelay closes its pipes toolWaitDelay after it
// exits or is killed, so a child it leaked cannot hold the probe open. A
// binary that exited 0 keeps its output even when its pipes had to be closed.
func probeOutput(ctx context.Context, bin string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.WaitDelay = toolWaitDelay
	out, err := cmd.Output()
	if errors.Is(err, exec.ErrWaitDelay) {
		err = nil // exited 0; only a leaked child still held the pipe
	}
	return out, err
}

// referenceVersion describes the resolved reference producer for the report's
// provenance line: the lame binary's version, or ffmpeg's when its libmp3lame
// stands in, so a reader can tell which encoder produced the reference column.
func referenceVersion(ctx context.Context, r refEncoder) string {
	switch r.kind {
	case refLameBinary:
		return lameVersion(ctx, r.bin)
	case refFFmpegLAME:
		return "ffmpeg libmp3lame: " + ffmpegVersion(ctx, r.bin)
	default:
		return unknownVersion
	}
}

// Result-line patterns of the external tools. Both can print nan (PEAQ
// prints "-nan" when a basic-model MOV has no active frames, for instance a
// reference with no content above 8.1 kHz), so the capture admits it.
var (
	mosRe = regexp.MustCompile(`(?i)MOS-LQO:\s*([-+]?(?:nan|inf|[0-9.]+))`)
	odgRe = regexp.MustCompile(`(?i)Objective Difference Grade:\s*([-+]?(?:nan|inf|[0-9.]+))`)
)

// runTool runs an external binary inside dir and returns its combined
// output, bounded by cmdTimeout.
func runTool(ctx context.Context, dir, bin string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, cmdTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	// WaitDelay so a tool that is killed on cancellation but leaks a child
	// still holding the output pipe cannot wedge cmd.Run forever: after the
	// delay Go closes the pipe and returns. Without it a Ctrl-C during a
	// wedged external tool could not free the worker. A tool that exited 0
	// before the pipe was closed has finished its work, so that is no error.
	cmd.WaitDelay = toolWaitDelay
	err := cmd.Run()
	if errors.Is(err, exec.ErrWaitDelay) {
		err = nil // exited 0; only a leaked child still held the pipe
	}
	return out.String(), err
}

// scoredRate is the sample rate both scorers work at.
const scoredRate = 48000

// to48k returns ch at 48 kHz, resampled with ffmpeg when needed. The samples
// pass through raw float32 files inside dir, named after name, so nothing is
// rounded or clipped on the way. It fails when the rate is not 48 kHz and
// ffmpeg is absent.
func to48k(ctx context.Context, tl tools, dir, name string, ch [][]float64, sampleRate int) ([][]float64, error) {
	if sampleRate == scoredRate {
		return ch, nil
	}
	if tl.ffmpeg == "" {
		return nil, fmt.Errorf("%s: %d Hz needs ffmpeg to resample to 48 kHz", name, sampleRate)
	}
	in, out := name+".f32", name+"-48k.f32"
	if err := os.WriteFile(filepath.Join(dir, in), interleaveF32LE(ch), 0o644); err != nil {
		return nil, err
	}
	const format = "f32le"
	if txt, err := runTool(ctx, dir, tl.ffmpeg, "-v", "error", "-y",
		"-f", format, "-ar", fmt.Sprint(sampleRate), "-ac", fmt.Sprint(len(ch)), "-i", in,
		"-ar", fmt.Sprint(scoredRate), "-f", format, out); err != nil {
		return nil, fmt.Errorf("ffmpeg resample: %w: %s", err, strings.TrimSpace(txt))
	}
	b, err := os.ReadFile(filepath.Join(dir, out))
	if err != nil {
		return nil, err
	}
	return deinterleaveF32LE(b, len(ch))
}

// perceptualTool describes one external 48 kHz reference-versus-degraded
// scorer: how to build its argument list and how to read its result line.
type perceptualTool struct {
	name string
	bin  string
	args func(ref, deg string) []string
	re   *regexp.Regexp
}

// enableCache fails when the directory cannot be created or written, or a
// scorer cannot be fingerprinted, so a requested cache is never silently off.
func (s *scorers) enableCache(ctx context.Context, dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("score cache: %w", err)
	}
	// MkdirAll accepts an existing directory this process cannot write, and
	// storeScore drops its errors, so check once here.
	if err := checkDirWritable(dir); err != nil {
		return fmt.Errorf("score cache: %w", err)
	}
	s.cacheDir = dir
	s.identity = make(map[string]string)
	for _, bin := range []string{s.visqol, s.peaq} {
		if bin == "" {
			continue
		}
		// The executable's digest identifies the build. ViSQOL prints only
		// its program name for --version, so the version line alone cannot.
		version := firstVersionLine(ctx, bin, "--version")
		sum, err := fileDigest(bin)
		if err != nil {
			return fmt.Errorf("score cache: %w", err)
		}
		s.identity[bin] = fmt.Sprintf("%q %x", version, sum)
	}
	return nil
}

func fileDigest(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := f.WriteTo(h); err != nil {
		return nil, err
	}
	return h.Sum(nil), nil
}

func (s *scorers) cacheEntry(pt perceptualTool, dir, ref, deg string, args []string) string {
	if s.identity[pt.bin] == "" {
		return ""
	}
	key := fmt.Appendf(nil, "%q %q %q", pt.name, pt.bin, s.identity[pt.bin])
	// Identify file arguments by their contents so the work directory and
	// encoder-specific file names do not prevent reuse.
	for _, arg := range args {
		if arg != ref && arg != deg {
			key = fmt.Appendf(key, " %q", arg)
			continue
		}
		sum, err := fileDigest(filepath.Join(dir, arg))
		if err != nil {
			return ""
		}
		key = fmt.Appendf(key, " %x", sum)
	}
	return filepath.Join(s.cacheDir, fmt.Sprintf("%x", sha256.Sum256(key)))
}

// loadScore reads a cached score. An unreadable or malformed entry is a miss.
func loadScore(path string) (float64, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	score, err := strconv.ParseFloat(string(data), 64)
	return score, err == nil && finite(score)
}

// storeScore writes an entry through a temporary file and a rename, so a
// reader never sees part of one. The temporary file is not made with
// os.CreateTemp: its fixed mode 0600 would survive the rename, and another
// user sharing the directory would read every entry as a miss.
func storeScore(path string, score float64) {
	tmp := filepath.Join(filepath.Dir(path), ".score-"+rand.Text())
	err := os.WriteFile(tmp, fmt.Append(nil, score), 0o644)
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		_ = os.Remove(tmp)
	}
}

// runPerceptual scores two 48 kHz WAVs (see to48k): it runs the tool inside
// dir with relative file names (the visqol wrapper mounts the working
// directory into its container) and parses the last result line.
func runPerceptual(ctx context.Context, tl tools, dir, ref48, deg48 string, pt perceptualTool) (float64, error) {
	args := pt.args(ref48, deg48)
	entry := tl.cacheEntry(pt, dir, ref48, deg48, args)
	if entry != "" {
		if score, ok := loadScore(entry); ok {
			tl.hits.Add(1)
			return score, nil
		}
	}
	out, err := runTool(ctx, dir, pt.bin, args...)
	if err != nil {
		return 0, fmt.Errorf("%s: %w: %s", pt.name, err, strings.TrimSpace(out))
	}
	score, err := parseLast(pt.re, out, pt.name)
	if entry != "" && err == nil && finite(score) {
		storeScore(entry, score)
	}
	return score, err
}

// runVisqol scores deg48 against ref48 with ViSQOL in audio mode and
// returns MOS-LQO.
func runVisqol(ctx context.Context, tl tools, dir, ref48, deg48 string) (float64, error) {
	return runPerceptual(ctx, tl, dir, ref48, deg48, perceptualTool{
		name: "visqol",
		bin:  tl.visqol,
		args: func(ref, deg string) []string { return []string{"--reference_file", ref, "--degraded_file", deg} },
		re:   mosRe,
	})
}

// runPEAQ scores deg48 against ref48 with the PEAQ basic model and
// returns the Objective Difference Grade.
func runPEAQ(ctx context.Context, tl tools, dir, ref48, deg48 string) (float64, error) {
	return runPerceptual(ctx, tl, dir, ref48, deg48, perceptualTool{
		name: "peaq",
		bin:  tl.peaq,
		args: func(ref, deg string) []string { return []string{"--basic", ref, deg} },
		re:   odgRe,
	})
}

// parseLast returns the last numeric capture of re in out. A nan or inf
// capture parses to NaN (the tool ran but had nothing to say), not an error.
func parseLast(re *regexp.Regexp, out, what string) (float64, error) {
	m := re.FindAllStringSubmatch(out, -1)
	if len(m) == 0 {
		return 0, fmt.Errorf("no %s result line in output: %s", what, strings.TrimSpace(out))
	}
	v := m[len(m)-1][1]
	bare := strings.ToLower(strings.TrimLeft(v, "+-"))
	if bare == "nan" || bare == "inf" {
		return math.NaN(), nil
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil {
		return 0, fmt.Errorf("%s: unparsable result %q: %w", what, v, err)
	}
	return f, nil
}

// refMode is the -reference flag value.
type refMode string

const (
	refModeAuto   refMode = "auto"
	refModeLame   refMode = "lame"
	refModeFFmpeg refMode = "ffmpeg"
)

// parseRefMode accepts exactly the three lowercase mode names.
func parseRefMode(s string) (refMode, error) {
	switch m := refMode(s); m {
	case refModeAuto, refModeLame, refModeFFmpeg:
		return m, nil
	default:
		return "", fmt.Errorf("-reference: unknown value %q (want auto, lame, or ffmpeg)", s)
	}
}

// resolveReference turns a mode and the resolved binaries into the reference
// producer. auto prefers the standalone `lame` binary (the canonical CLI, and
// what the committed comparisons were taken against) and falls back to
// ffmpeg's libmp3lame, so a run is not tied to `lame` being installed; lame and
// ffmpeg force one producer and never fall back to the other. hasLibmp3lame probes an ffmpeg binary for
// the libmp3lame encoder and is only called when an ffmpeg producer is chosen.
func resolveReference(mode refMode, lame, ffmpeg string, hasLibmp3lame func(string) bool) (refEncoder, error) {
	switch mode {
	case refModeAuto:
		switch {
		case lame != "":
			return refEncoder{kind: refLameBinary, bin: lame}, nil
		case ffmpeg == "":
			return refEncoder{}, errors.New("no reference encoder found: install lame (preferred), or ffmpeg for its libmp3lame, or pass -lame")
		case !hasLibmp3lame(ffmpeg):
			// Probing here turns an ffmpeg built without libmp3lame into one clear
			// setup error rather than every reference encode failing later with a
			// cryptic "Unknown encoder" and the run reporting exitCases.
			return refEncoder{}, errors.New("ffmpeg is present but its build lacks the libmp3lame encoder: install lame, or an ffmpeg built with --enable-libmp3lame")
		}
		return refEncoder{kind: refFFmpegLAME, bin: ffmpeg}, nil
	case refModeLame:
		if lame == "" {
			return refEncoder{}, errors.New("-reference lame: lame not found on PATH (install it or pass -lame)")
		}
		return refEncoder{kind: refLameBinary, bin: lame}, nil
	case refModeFFmpeg:
		if ffmpeg == "" {
			return refEncoder{}, errors.New("-reference ffmpeg: ffmpeg not found on PATH")
		}
		if !hasLibmp3lame(ffmpeg) {
			return refEncoder{}, errors.New("-reference ffmpeg: ffmpeg is present but its build lacks the libmp3lame encoder (use an ffmpeg built with --enable-libmp3lame, or -reference lame)")
		}
		return refEncoder{kind: refFFmpegLAME, bin: ffmpeg}, nil
	default:
		return refEncoder{}, fmt.Errorf("unknown reference mode %q", string(mode))
	}
}
