package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/tphakala/go-mp3/internal/enc"
	"github.com/tphakala/go-mp3/internal/quality"
)

// Exit codes: success is 0, a run where some case failed is 1, setup errors
// (bad flags, or the requested reference encoder is unavailable) are 2, and
// an interrupted run (Ctrl-C) is 3.
const (
	exitOK          = 0
	exitCases       = 1
	exitSetup       = 2
	exitInterrupted = 3
)

// unknownVersion is reported when a provenance value cannot be determined.
const unknownVersion = "unknown"

func main() { os.Exit(realMain()) }

// realMain wires up signal handling and runs. It is separate from main so the
// os.Exit lives alone: NotifyContext's stop must be deferred (and so must run
// on the normal return here), which cannot sit in a function that also calls
// os.Exit.
func realMain() int {
	// NotifyContext so a Ctrl-C cancels the run rather than hard-killing the
	// process: run's deferred work-directory cleanup then executes on the
	// normal return, instead of being skipped by an uncaught signal.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// After the first signal has cancelled ctx, restore the default handler so
	// a second Ctrl-C hard-kills: otherwise NotifyContext keeps swallowing
	// signals until stop() runs, and a run stuck draining a wedged external
	// tool could not be force-quit.
	go func() {
		<-ctx.Done()
		stop()
	}()
	return run(ctx, os.Args[1:], os.Stderr)
}

// options is the parsed command line.
type options struct {
	rates, bitrates          []int
	programs                 []quality.Program
	corpus                   string
	seconds                  int
	jobs                     int
	bandHz                   int
	lame, visqol, peaq, work string
	keep                     bool
	crosscheck               bool
	out, jsonOut, scoreCache string
	reference                refMode
}

// parseFlags parses args into options, resolving the program list.
func parseFlags(args []string) (*options, error) {
	o := &options{}
	fs := flag.NewFlagSet("quality", flag.ContinueOnError)
	rates := fs.String("rates", "44100", "comma-separated sample rates (32000, 44100, 48000)")
	bitrates := fs.String("bitrates", "128,192,256,320", "comma-separated CBR bitrates in kbps")
	programs := fs.String("programs", "", "comma-separated program names to run (default: all synthetic programs)")
	fs.StringVar(&o.corpus, "corpus", "", "directory of WAV files to add as programs (named by file name)")
	fs.IntVar(&o.seconds, "seconds", 6, "program length in seconds for synthetic programs")
	fs.IntVar(&o.jobs, "jobs", runtime.GOMAXPROCS(0), "number of cases to run concurrently (each forks CPU-heavy external tools)")
	fs.StringVar(&o.lame, "lame", "", "lame binary (default: lame on PATH; used by -reference auto and lame)")
	reference := fs.String("reference", string(refModeAuto), "reference encoder: auto (the lame binary when found, else ffmpeg's libmp3lame), lame, or ffmpeg")
	fs.StringVar(&o.visqol, "visqol", "", "visqol binary (default: visqol on PATH; skipped when absent)")
	fs.StringVar(&o.scoreCache, "score-cache", "", "directory for reusing external perceptual scores (default: off)")
	fs.StringVar(&o.peaq, "peaq", "", "PEAQ binary printing 'Objective Difference Grade:' (default: peaq-odg on PATH; skipped when absent)")
	fs.IntVar(&o.bandHz, "band", 20000, "upper limit in Hz of the content the perceptual tools score, at least 1000, or 0 for the full band")
	fs.StringVar(&o.work, "work", "", "work directory for intermediate files (default: a temp dir next to -out)")
	fs.BoolVar(&o.keep, "keep", false, "keep the work directory")
	fs.BoolVar(&o.crosscheck, "crosscheck", false, "decode each stream through ffmpeg too and warn when it diverges from the pcm decode (needs ffmpeg; diagnostic only, never fails a case)")
	fs.StringVar(&o.out, "out", "tools/quality/out/report.md", "markdown report path")
	fs.StringVar(&o.jsonOut, "json", "tools/quality/out/report.json", "JSON report path")
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	var err error
	if o.reference, err = parseRefMode(*reference); err != nil {
		return nil, err
	}
	if o.reference == refModeFFmpeg && o.lame != "" {
		return nil, errors.New("-lame has no effect with -reference ffmpeg")
	}
	if o.rates, err = parseInts(*rates); err != nil {
		return nil, fmt.Errorf("-rates: %w", err)
	}
	if o.bitrates, err = parseInts(*bitrates); err != nil {
		return nil, fmt.Errorf("-bitrates: %w", err)
	}
	if o.seconds <= 0 {
		return nil, errors.New("-seconds must be positive")
	}
	if o.jobs < 1 {
		return nil, errors.New("-jobs must be positive")
	}
	if o.bandHz != 0 && o.bandHz < 1000 {
		return nil, fmt.Errorf("-band: %d Hz is too low (want 0 for the full band, or at least 1000)", o.bandHz)
	}
	// Duplicates would run every case for a repeated value again and, worse,
	// double it in the summary (which counts programs per row), so
	// -bitrates 128,128 reported 22 programs where there were 11.
	o.rates = dedupInts(o.rates)
	o.bitrates = dedupInts(o.bitrates)
	// Validate at setup, not per case. An unvalidated rate reaches
	// Program.Gen, where a negative one panics in make and 0 makes the
	// chirp generator's zero-length period loop forever.
	for _, r := range o.rates {
		if r != 32000 && r != 44100 && r != 48000 {
			return nil, fmt.Errorf("-rates: unsupported sample rate %d (want 32000, 44100, or 48000)", r)
		}
	}
	// Validate against the encoder's own legality source rather than just
	// rejecting non-positive values: an out-of-set bitrate (say 100 or 500)
	// would otherwise pass setup and fail every case at encode time.
	for _, kbps := range o.bitrates {
		if !enc.ValidBitrateKbps(kbps) {
			return nil, fmt.Errorf("-bitrates: %d is not a legal MPEG-1 Layer III CBR bitrate (want one of 32, 40, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320)", kbps)
		}
	}
	if o.programs, err = selectPrograms(*programs, o.corpus, o.rates); err != nil {
		return nil, err
	}
	return o, nil
}

// run is the whole program: parse, execute the grid, write the reports,
// return the exit code. Diagnostics and progress go to errw.
func run(ctx context.Context, args []string, errw io.Writer) int {
	o, err := parseFlags(args)
	if err != nil {
		return fail(errw, err)
	}
	tl, lame := detectTools(o.lame, o.visqol, o.peaq)
	tl.bandHz = o.bandHz
	// An explicitly named tool that does not resolve is a setup error, not a
	// reason to quietly omit its column: the user asked for that measurement.
	for _, t := range []struct{ flag, name, got string }{
		{o.lame, "-lame", lame}, {o.visqol, "-visqol", tl.visqol}, {o.peaq, "-peaq", tl.peaq},
	} {
		if t.flag != "" && t.got == "" {
			return fail(errw, fmt.Errorf("%s %q not found", t.name, t.flag))
		}
	}
	if tl.ref, err = resolveReference(o.reference, lame, tl.ffmpeg, func(bin string) bool { return ffmpegHasLibmp3lame(ctx, bin) }); err != nil {
		// A Ctrl-C during the encoder probe reads as a missing encoder. The
		// probe's own timeout leaves ctx alive and stays a setup error.
		if interruptPending(ctx) {
			return interrupted(errw)
		}
		return fail(errw, err)
	}
	// -crosscheck is an explicit request for the ffmpeg second decode, so a
	// missing ffmpeg is a setup error here too rather than a silently skipped
	// check.
	if o.crosscheck && tl.ffmpeg == "" {
		return fail(errw, errors.New("-crosscheck needs ffmpeg on PATH"))
	}
	// The run's own directories come before checkReports, because one of them
	// can turn a report path into a directory.
	for _, d := range []struct{ name, path string }{
		{"report", filepath.Dir(o.out)}, {"report", filepath.Dir(o.jsonOut)},
		{"work directory", o.work}, {"score cache", o.scoreCache},
	} {
		if d.path == "" {
			continue
		}
		if err := os.MkdirAll(d.path, 0o755); err != nil {
			return fail(errw, fmt.Errorf("%s: %w", d.name, err))
		}
	}
	if err := checkReports(o); err != nil {
		return fail(errw, err)
	}
	workDir := o.work
	if workDir == "" {
		workDir, err = os.MkdirTemp(filepath.Dir(o.out), "work-")
		if err != nil {
			return fail(errw, err)
		}
		if !o.keep {
			defer func() { _ = os.RemoveAll(workDir) }()
		}
	}

	rep := &report{
		SchemaVersion: reportSchemaVersion,
		GeneratedUTC:  time.Now().UTC().Format(time.RFC3339),
		GoMP3Rev:      vcsRevision(),
		LAMEVersion:   referenceVersion(ctx, tl.ref),
		Seconds:       o.seconds,
		BandHz:        o.bandHz,
	}
	if tl.visqol != "" {
		rep.Tools = append(rep.Tools, "visqol")
	}
	if tl.peaq != "" {
		rep.Tools = append(rep.Tools, "peaq-odg")
	}
	if o.scoreCache != "" {
		if err := tl.enableCache(ctx, o.scoreCache); err != nil {
			return fail(errw, err)
		}
	}

	failed, err := runGrid(ctx, tl, o, workDir, rep, errw)
	if err != nil {
		return fail(errw, err)
	}
	if o.scoreCache != "" {
		hits := tl.hits.Load()
		rep.scoreCacheHits = &hits
	}
	// A cancelled run (Ctrl-C) is not a result. Leaving the previous report in
	// place and returning non-zero is safer than overwriting it with a
	// truncated one that looks structurally normal: a wrapping script must not
	// mistake an interrupted run for a completed one.
	if interruptPending(ctx) {
		return interrupted(errw)
	}
	rep.Failed = failed
	rep.Attempted = len(rep.Cases) + failed
	if err := writeFile(o.out, func(f *os.File) error { return writeMarkdown(f, rep) }); err != nil {
		return fail(errw, err)
	}
	if err := writeFile(o.jsonOut, func(f *os.File) error { return writeJSON(f, rep) }); err != nil {
		return fail(errw, err)
	}
	logf(errw, "wrote %s and %s (%d cases, %d failed)\n", o.out, o.jsonOut, len(rep.Cases), failed)
	if failed > 0 {
		return exitCases
	}
	return exitOK
}

// caseJob is one dispatched comparison. ref is the quantized reference,
// generated once per (sample rate, program) and shared read-only across that
// program's bitrate cases (and across the workers running them).
type caseJob struct {
	idx  int // 1-based, dense over dispatched jobs; also names the case dir
	spec caseSpec
	ref  [][]float64
	dir  string // set by runGrid
}

// buildJobs expands the (rate, program, bitrate) grid into the dispatch list,
// generating and quantizing each program's reference once per sample rate and
// reusing it across bitrates. Rates a program cannot serve, and empty
// programs, are logged and dropped here so the job list holds only real cases.
// It checks ctx before each reference generation so a Ctrl-C during this phase
// (which a large -seconds can make lengthy) stops promptly instead of building
// out the whole grid first.
func buildJobs(ctx context.Context, o *options, errw io.Writer) []caseJob {
	var jobs []caseJob
	for _, sr := range o.rates {
		for i := range o.programs {
			if ctx.Err() != nil {
				return jobs // cancelled: stop generating references
			}
			p := o.programs[i]
			if !p.RunsAt(sr) {
				logf(errw, "skip: %s has no data at %d Hz\n", p.Name, sr)
				continue
			}
			// Generate and quantize once per (rate, program) and share the
			// result read-only across this program's bitrate cases.
			ref := genRef(p, sr, o.seconds)
			if len(ref) == 0 {
				logf(errw, "skip: %s is empty at %d Hz\n", p.Name, sr)
				continue
			}
			for _, kbps := range o.bitrates {
				jobs = append(jobs, caseJob{
					idx:  len(jobs) + 1,
					spec: caseSpec{Program: p, SampleRate: sr, Kbps: kbps, Seconds: o.seconds},
					ref:  ref,
				})
			}
		}
	}
	return jobs
}

// genRef generates program p at sampleRate for seconds and quantizes it to the
// 16-bit signal both encoders compare against, returning nil for an empty
// program (a generator yielding no channels or no samples). Building the
// reference once here is what lets a program's bitrate cases share it.
func genRef(p quality.Program, sampleRate, seconds int) [][]float64 {
	raw := p.Gen(sampleRate, sampleRate*seconds)
	if len(raw) == 0 || len(raw[0]) == 0 {
		return nil
	}
	ref := make([][]float64, len(raw))
	for c := range raw {
		ref[c] = quality.Quantize16(raw[c])
	}
	return ref
}

// runGrid runs every case concurrently (up to o.jobs at a time), appending
// results to rep in deterministic grid order and returning how many cases
// failed. Only setup-class errors (a case directory that cannot be created or
// takes a report path) are returned, before any case runs; a per-case failure
// is counted, not fatal. A cancelled context (Ctrl-C) stops dispatch and
// returns what completed so far; run() then discards that partial result and
// exits with exitInterrupted rather than writing a truncated report.
func runGrid(ctx context.Context, tl tools, o *options, workDir string, rep *report, errw io.Writer) (int, error) {
	jobs := buildJobs(ctx, o, errw)
	if ctx.Err() != nil { // make no case directories
		return 0, nil //nolint:nilerr // cancelled: run() turns that into the interrupted exit code
	}
	total := len(jobs)
	// Every program was skipped (for instance a corpus whose files match none
	// of -rates): with nothing to run the harness would otherwise write empty
	// reports and exit 0, which reads as a clean pass.
	if total == 0 {
		return 0, errors.New("no cases to run: every program was skipped (check -rates against the corpus and -programs)")
	}

	// Every case directory, before any case runs: one of them can take a report
	// path. Index-prefixed: a corpus file may share a synthetic program's name,
	// and two cases writing one directory would collide.
	for ji := range jobs {
		j := &jobs[ji]
		j.dir = filepath.Join(workDir, fmt.Sprintf("%03d-%s-%d-%d", j.idx, j.spec.Program.Name, j.spec.SampleRate, j.spec.Kbps))
		if err := os.MkdirAll(j.dir, 0o755); err != nil {
			return 0, err
		}
	}
	for _, path := range []string{o.out, o.jsonOut} {
		if info, err := os.Stat(path); err == nil && info.IsDir() {
			return 0, fmt.Errorf("report %q is a case directory of this run", path)
		}
	}

	results := make([]*caseResult, total) // nil = not completed
	failedFlags := make([]bool, total)    // true = ran and failed
	var wg sync.WaitGroup
	// Serialize every log write for the run: workers emit progress lines here
	// AND, through runCase, per-tool warnings from measure, all to one sink
	// concurrently. os.Stderr locks internally, but a non-*os.File writer (a
	// test buffer) does not, so guard the sink itself rather than one call site.
	logw := &syncWriter{w: errw}
	// Reclaim each finished case's dir only when the whole work tree is a
	// throwaway temp dir the run deletes at the end anyway. An explicit -work
	// dir (or -keep) means the user wants to inspect artifacts, so leave those.
	reclaim := o.work == "" && !o.keep
	sem := make(chan struct{}, o.jobs)

dispatch:
	for ji := range jobs {
		// Acquire a worker slot, but stay cancelable: a plain sem send would
		// block past a Ctrl-C while every slot is busy, delaying the stop.
		select {
		case <-ctx.Done():
			break dispatch // cancelled: dispatch no more jobs
		case sem <- struct{}{}:
		}
		wg.Add(1)
		go func(ji int) {
			defer wg.Done()
			defer func() { <-sem }()
			if ctx.Err() != nil {
				return
			}
			j := &jobs[ji]
			start := time.Now()
			res, err := runCase(ctx, tl, j.dir, j.spec, j.ref, o.crosscheck, logw)
			if err != nil {
				failedFlags[ji] = true
				logf(logw, "[%d/%d] %s %d Hz %d kbps: FAILED: %v\n", j.idx, total, j.spec.Program.Name, j.spec.SampleRate, j.spec.Kbps, err)
				return // leave the dir in place for inspection
			}
			results[ji] = &res
			if reclaim {
				_ = os.RemoveAll(j.dir) // reclaim as we go; nothing reads it now
			}
			logf(logw, "[%d/%d] %s %d Hz %d kbps: go-mp3 SNR %s LSD %s MOS %s | LAME SNR %s LSD %s MOS %s (%.1fs)\n",
				j.idx, total, j.spec.Program.Name, j.spec.SampleRate, j.spec.Kbps,
				fmtMetric(res.GoMP3.Metrics.SNR), fmtMetric(res.GoMP3.Metrics.LSD), fmtMetric(res.GoMP3.MOS),
				fmtMetric(res.LAME.Metrics.SNR), fmtMetric(res.LAME.Metrics.LSD), fmtMetric(res.LAME.MOS),
				time.Since(start).Seconds())
		}(ji)
	}
	wg.Wait()
	// Append in index order: the report stays byte-stable regardless of the
	// order workers happened to finish in.
	failed := 0
	for ji := range jobs {
		switch {
		case results[ji] != nil:
			rep.Cases = append(rep.Cases, *results[ji])
		case failedFlags[ji]:
			failed++
		}
	}
	return failed, nil
}

// logf writes a progress or diagnostic line; a failed write to the log sink
// is deliberately ignored (there is nowhere else to report it).
func logf(w io.Writer, format string, args ...any) {
	_, _ = fmt.Fprintf(w, format, args...)
}

// fail prints a setup error and returns the setup exit code.
func fail(errw io.Writer, err error) int {
	logf(errw, "quality: %v\n", err)
	return exitSetup
}

// interruptGrace is how long interruptPending waits for a cancellation. It is a
// variable so that tests can change it.
var interruptGrace = 100 * time.Millisecond

// interruptPending reports whether the run was interrupted, and first gives a
// Ctrl-C under way time to cancel ctx. A terminal sends the signal to the
// external tools too, so one can die, and read as a failure, before this
// process has cancelled ctx.
func interruptPending(ctx context.Context) bool {
	select {
	case <-ctx.Done():
		return true
	case <-time.After(interruptGrace):
		return ctx.Err() != nil // select picks either case when both are ready
	}
}

// interrupted reports a cancelled run and returns its exit code.
func interrupted(errw io.Writer) int {
	logf(errw, "quality: interrupted, leaving any previous report in place\n")
	return exitInterrupted
}

// syncWriter serializes concurrent writes to an underlying writer, so the
// parallel grid's log lines (worker progress plus per-tool warnings from
// measure) neither corrupt nor tear. os.Stderr locks internally, but a test
// buffer does not, so the guard lives on the shared sink, not one call site.
type syncWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}

// checkReports refuses, before the grid, a report that could not be written
// after it or would overwrite something of this run: the other report or a
// corpus file.
func checkReports(o *options) error {
	wavs, err := corpusFiles(o.corpus)
	if err != nil {
		return err
	}
	var files [2]reportFile
	for i, path := range []string{o.out, o.jsonOut} {
		if files[i], err = checkReportPath(path); err != nil {
			return fmt.Errorf("report %q: %w", path, err)
		}
		for _, wav := range wavs {
			if info, err := os.Stat(wav); err == nil && os.SameFile(info, files[i].info) {
				return fmt.Errorf("report %q is the corpus file %q", path, wav)
			}
		}
	}
	if files[0].name == files[1].name && os.SameFile(files[0].info, files[1].info) {
		return fmt.Errorf("-out %q and -json %q name the same file", o.out, o.jsonOut)
	}
	return nil
}

// reportFile identifies the file a report path leads to: info is the file's own
// and name is empty, or, when it does not exist yet, info is its directory's and
// name its name there. info is nil for a device or a FIFO.
type reportFile struct {
	info os.FileInfo
	name string
}

// checkReportPath looks for reasons writeFile could not write path after the
// grid; path's directory must exist. It never truncates an existing report,
// because an interrupted run leaves that report in place, and it leaves no file
// behind. A device or a FIFO is accepted unchecked: opening and closing a FIFO
// ends the input of a reader waiting on it.
func checkReportPath(path string) (reportFile, error) {
	if path == "" {
		return reportFile{}, errors.New("empty path")
	}
	info, err := os.Stat(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return checkNewReport(path)
	case err != nil:
		return reportFile{}, err
	case info.IsDir():
		return reportFile{}, errors.New("is a directory")
	case !info.Mode().IsRegular():
		return reportFile{}, nil
	}
	// os.Create's flags without the truncation. Linux can refuse O_CREATE, even
	// for a file that exists, when another user owns it in a sticky directory.
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o666)
	if err != nil {
		return reportFile{}, err
	}
	return reportFile{info: info}, f.Close()
}

// checkNewReport is checkReportPath for a path that leads to no file yet. It
// takes paths apart and joins them without cleaning, because os.Create resolves
// a ".." after a link, or after a missing directory, on disk.
func checkNewReport(path string) (reportFile, error) {
	dir, name := filepath.Split(path)
	// os.Create makes the file a dangling link leads to. Bounded, in case the
	// links change into a cycle meanwhile.
	for range 40 {
		target, err := os.Readlink(dir + name)
		if err != nil {
			break
		}
		if !filepath.IsAbs(target) {
			target = dir + target
		}
		dir, name = filepath.Split(target)
	}
	dir += "." // an empty dir is the current one
	if err := checkDirWritable(dir); err != nil {
		return reportFile{}, err
	}
	info, err := os.Stat(dir)
	return reportFile{info, name}, err
}

// checkDirWritable fails when dir takes no new file. MkdirAll cannot tell: it
// accepts an existing directory this process cannot write.
func checkDirWritable(dir string) error {
	f, err := os.CreateTemp(dir, ".probe-*")
	if err != nil {
		return err
	}
	_ = f.Close()
	_ = os.Remove(f.Name())
	return nil
}

// writeFile creates path and hands it to fn, closing it afterwards.
func writeFile(path string, fn func(*os.File) error) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	if err := fn(f); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// parseInts parses a non-empty comma-separated integer list.
func parseInts(s string) ([]int, error) {
	var out []int
	for part := range strings.SplitSeq(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		v, err := strconv.Atoi(part)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	if len(out) == 0 {
		return nil, errors.New("empty list")
	}
	return out, nil
}

// dedupInts returns xs with later duplicates removed, preserving first-seen
// order. It allocates a fresh slice, leaving the input untouched.
func dedupInts(xs []int) []int {
	seen := make(map[int]bool, len(xs))
	out := make([]int, 0, len(xs))
	for _, x := range xs {
		if !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	return out
}

// selectPrograms returns the synthetic programs named in filter (all when
// empty) plus one program per WAV file in corpus. rates is the effective
// -rates set, which every corpus file must declare one of.
func selectPrograms(filter, corpus string, rates []int) ([]quality.Program, error) {
	var progs []quality.Program
	switch filter {
	case "":
		progs = quality.Programs()
	case "none":
		// Explicitly no synthetic programs, for a corpus-only run. Left as an
		// empty list; the guard below rejects a run with nothing to compare.
		progs = nil
	default:
		// Deduplicate names the way -rates/-bitrates are deduped: a repeat
		// (-programs a,a) would otherwise run that program twice per (rate,
		// bitrate) and double-weight it in the summary's per-program mean.
		seen := make(map[string]bool)
		for name := range strings.SplitSeq(filter, ",") {
			name = strings.TrimSpace(name)
			if seen[name] {
				continue
			}
			seen[name] = true
			p, ok := quality.ProgramByName(name)
			if !ok {
				return nil, fmt.Errorf("unknown program %q", name)
			}
			progs = append(progs, p)
		}
	}
	if corpus == "" {
		if len(progs) == 0 {
			return nil, errors.New("no programs selected (-programs none needs a -corpus)")
		}
		return progs, nil
	}
	wavs, err := corpusFiles(corpus)
	if err != nil {
		return nil, err
	}
	for _, path := range wavs {
		p, err := wavProgram(path, rates)
		if err != nil {
			return nil, err
		}
		progs = append(progs, p)
	}
	if len(progs) == 0 {
		return nil, fmt.Errorf("no programs selected (corpus %q has no usable WAV files)", corpus)
	}
	return progs, nil
}

// corpusFiles lists the WAV files in dir; an empty dir names no corpus.
func corpusFiles(dir string) ([]string, error) {
	if dir == "" {
		return nil, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var files []string
	for _, e := range entries {
		// Regular files only: opening a fifo named *.wav blocks forever.
		if e.Type().IsRegular() && strings.EqualFold(filepath.Ext(e.Name()), ".wav") {
			files = append(files, filepath.Join(dir, e.Name()))
		}
	}
	return files, nil
}

// wavProgram wraps a WAV file as a Program. Its Gen ignores nSamples in
// favor of the file's own length and returns empty channels (which runCase
// reports as a failed case) when asked for a different sample rate than the
// file's, since resampling would change what is being measured.
func wavProgram(path string, rates []int) (quality.Program, error) {
	f, err := os.Open(path)
	if err != nil {
		return quality.Program{}, err
	}
	sr, ch, err := quality.ReadWAV(f)
	_ = f.Close() // read-only handle; the parse result is what matters
	if err != nil {
		return quality.Program{}, fmt.Errorf("%s: %w", path, err)
	}
	// A corpus program runs only at its own rate, so one outside the -rates
	// set contributes no case at all: without this it would load, be skipped
	// at every rate, and go missing from the report with only a log line.
	// This also rejects the 0 a malformed fmt chunk can declare, which
	// Program.SampleRate reads as the "any rate" sentinel and which would
	// otherwise be measured under all three wrong labels.
	if !slices.Contains(rates, sr) {
		return quality.Program{}, fmt.Errorf("%s: sample rate %d is not one of -rates %v", path, sr, rates)
	}
	name := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	return quality.Program{
		Name:       name,
		Channels:   len(ch),
		SampleRate: sr, // a corpus file is measured only at its own rate
		Gen:        func(_, _ int) [][]float64 { return ch },
	}, nil
}

// vcsRevision returns the short VCS revision embedded by the Go toolchain,
// or unknownVersion (a build without VCS stamping, or a non-git checkout).
func vcsRevision() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return unknownVersion
	}
	for _, s := range info.Settings {
		if s.Key == "vcs.revision" && len(s.Value) >= 7 {
			return s.Value[:7]
		}
	}
	return unknownVersion
}
