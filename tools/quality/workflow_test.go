package main

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// ciStep is one list entry of a workflow file, reduced to what the guards in
// this file compare: its run command and its env entries.
type ciStep struct {
	line int // 1-based line of the entry's "- "
	run  string
	env  map[string]string
}

var (
	listEntryRe = regexp.MustCompile(`^( *)- +(.*)$`)
	mappingRe   = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_-]*):\s*(.*)$`)
)

// parseSteps reads every list entry of a workflow file as a step. It is a
// line reader for the shapes ci.yml uses (space-indented block mappings with
// single-line scalars, env as a nested mapping), not a YAML parser. A
// block-scalar run (`run: |`) comes back as "|", which the guards reject with
// a message naming the line.
func parseSteps(b []byte) []ciStep {
	var steps []ciStep
	cur := -1        // index of the open step in steps, -1 when none
	dashIndent := -1 // indent of the open step's "- "
	envIndent := -1  // indent of the open step's "env:" key, -1 outside env
	key := func(indent int, k, v string) {
		s := &steps[cur]
		if envIndent >= 0 && indent > envIndent {
			s.env[k] = strings.Trim(v, `'"`)
			return
		}
		envIndent = -1
		switch {
		case k == "env" && v == "":
			envIndent = indent
		case k == "run":
			s.run = v
		}
	}
	i := 0
	for line := range strings.Lines(string(b)) {
		i++
		line = strings.TrimRight(line, "\r\n")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " "))
		if m := listEntryRe.FindStringSubmatch(line); m != nil {
			steps = append(steps, ciStep{line: i, env: map[string]string{}})
			cur, dashIndent, envIndent = len(steps)-1, len(m[1]), -1
			if kv := mappingRe.FindStringSubmatch(m[2]); kv != nil {
				key(dashIndent+2, kv[1], kv[2])
			}
			continue
		}
		if cur < 0 {
			continue
		}
		if indent <= dashIndent {
			cur = -1
			continue
		}
		if kv := mappingRe.FindStringSubmatch(trimmed); kv != nil {
			key(indent, kv[1], kv[2])
		}
	}
	return steps
}

// readRepoFile reads a file by its path from the repository root.
func readRepoFile(t *testing.T, rel string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", rel))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// stepsWithEnv returns the steps that set the env variable key.
func stepsWithEnv(steps []ciStep, key string) []ciStep {
	var out []ciStep
	for _, s := range steps {
		if _, ok := s.env[key]; ok {
			out = append(out, s)
		}
	}
	return out
}

// The go test flags that select tests, as wholeSuite and selectsTest read them.
const (
	flagRun  = "run"
	flagSkip = "skip"
)

// goTestValueFlags are the go test flags that take their value as the next
// argument, so wholeSuite and selectsTest do not read that value as a package
// pattern. A value flag missing here shows up in wholeSuite's message as an
// unexpected package.
// -run and -skip are absent because wholeSuite rejects them outright.
var goTestValueFlags = map[string]bool{
	"bench": true, "benchtime": true, "count": true, "covermode": true,
	"coverpkg": true, "coverprofile": true, "cpu": true, "exec": true,
	"gcflags": true, "ldflags": true, "o": true, "p": true, "parallel": true,
	"shuffle": true, "tags": true, "timeout": true,
}

// wholeSuite reports an error unless cmd is a single go test command over
// exactly ./... with no -run or -skip filter. The quality gate step must have
// that shape: a narrower package list can leave ./tools/quality out, and the
// gate's run-time guards in this package with it.
func wholeSuite(cmd string) error {
	f := strings.Fields(cmd)
	if len(f) < 2 || f[0] != "go" || f[1] != "test" {
		return fmt.Errorf("runs %q, want a single-line go test ./... command", cmd)
	}
	var pkgs []string
	for i := 2; i < len(f); i++ {
		a := f[i]
		if !strings.HasPrefix(a, "-") {
			pkgs = append(pkgs, a)
			continue
		}
		name, _, hasValue := strings.Cut(strings.TrimLeft(a, "-"), "=")
		name = strings.TrimPrefix(name, "test.")
		if name == flagRun || name == flagSkip {
			return fmt.Errorf("filters tests with %s: the gate's checks must not be selectable away", a)
		}
		if !hasValue && goTestValueFlags[name] {
			i++
		}
	}
	if !slices.Equal(pkgs, []string{"./..."}) {
		return fmt.Errorf("tests packages %q, want exactly ./...: a narrower list can drop ./tools/quality and the gate with it", pkgs)
	}
	return nil
}

func TestWholeSuite(t *testing.T) {
	cases := []struct {
		cmd string
		ok  bool
	}{
		{"go test ./... -timeout 20m", true},
		{"go test -count=1 -timeout 20m ./...", true},
		{"go test -p 2 ./...", true},
		{"go test ./ ./pcm -timeout 20m", false},
		{"go test ./internal/... ./tools/... -timeout 20m", false},
		{"go test . -timeout 20m", false},
		{"go test ./... ./tools/quality", false},
		{"go test ./... -run TestFoo", false},
		{"go test -skip=TestQualityBaseline ./...", false},
		{"go test ./... -test.run=X", false},
		{"|", false},
		{"go vet ./...", false},
	}
	for _, c := range cases {
		if err := wholeSuite(c.cmd); (err == nil) != c.ok {
			t.Errorf("wholeSuite(%q) = %v, want ok=%v", c.cmd, err, c.ok)
		}
	}
}

// selectsTest reports whether cmd is a go test command over pkg that runs the
// top-level test name. It reads the selection flags conservatively, so the
// guard that uses it fails loudly instead of trusting a step that may not run
// the test: no -run selects every test, the last -run wins and must match name
// as a regexp, and a -run containing a slash or any -skip makes it report
// false (go test splits such patterns per level and per alternative, which
// this reader does not model).
func selectsTest(cmd, pkg, name string) bool {
	f := unquoted(cmd)
	if len(f) < 2 || f[0] != "go" || f[1] != "test" {
		return false
	}
	var run, skip string
	var pkgs []string
	for i := 2; i < len(f); i++ {
		if !strings.HasPrefix(f[i], "-") {
			pkgs = append(pkgs, f[i])
			continue
		}
		key, val, hasValue := strings.Cut(strings.TrimLeft(f[i], "-"), "=")
		key = strings.TrimPrefix(key, "test.")
		if !hasValue && (key == flagRun || key == flagSkip || goTestValueFlags[key]) {
			if i+1 == len(f) {
				return false
			}
			i++
			val = f[i]
		}
		switch key {
		case flagRun:
			run = val
		case flagSkip:
			skip = val
		}
	}
	if !slices.Contains(pkgs, pkg) {
		return false
	}
	if skip != "" || strings.Contains(run, "/") {
		return false
	}
	if run == "" {
		return true
	}
	ok, err := regexp.MatchString(run, name)
	return err == nil && ok
}

func TestSelectsTest(t *testing.T) {
	const pkg, name = "./tools/quality", "TestGuard"
	cases := []struct {
		cmd string
		ok  bool
	}{
		{"go test ./tools/quality -run 'TestHarness|TestGuard' -v -timeout 10m", true},
		{"go test ./tools/quality -run=TestGuard", true},
		{"go test ./tools/quality -run=TestOther", false},
		{"go test ./tools/quality --run TestGuard", true},
		{"go test ./tools/quality --run TestOther", false},
		{"go test -test.run=TestGuard ./tools/quality", true},
		{"go test -test.run=TestOther ./tools/quality", false},
		{"go test ./tools/quality -timeout 10m", true},
		{"go test ./tools/quality -run TestOther -run TestGuard", true},
		{"go test ./tools/quality -run TestGuard -run TestOther", false},
		{"go test ./tools/quality -run TestHarness", false},
		{"go test ./tools/quality -run TestGuard/sub", false},
		{"go test ./tools/quality -run 'TestOther/x|TestGuard'", false},
		{"go test ./tools/quality -skip TestGuard", false},
		{"go test ./tools/quality -skip TestOther", false},
		{"go test ./tools/quality -run TestGuard -skip 'TestGuard|TestOther/sub'", false},
		{"go test ./pcm -run TestGuard", false},
		{"go test -run ./tools/quality", false},
		{"go vet ./tools/quality", false},
		{"go test ./tools/quality -run", false},
		{"|", false},
	}
	for _, c := range cases {
		if got := selectsTest(c.cmd, pkg, name); got != c.ok {
			t.Errorf("selectsTest(%q) = %v, want %v", c.cmd, got, c.ok)
		}
	}
}

func TestParseSteps(t *testing.T) {
	const wf = `jobs:
  test:
    strategy:
      matrix:
        runner: [a, b]
    steps:
      - uses: actions/checkout@v7
        with:
          persist-credentials: false
      # a comment
      - name: gate
        run: go test ./... -timeout 20m
        env:
          GATE: '1'
          OTHER: "x"
      - run: go test . -run 'X'
        env:
          SOLO: 1
  lint:
    steps:
      - run: |
          echo hi
`
	got := parseSteps([]byte(wf))
	want := []ciStep{
		{line: 7, env: map[string]string{}},
		{line: 11, run: "go test ./... -timeout 20m", env: map[string]string{"GATE": "1", "OTHER": "x"}},
		{line: 16, run: "go test . -run 'X'", env: map[string]string{"SOLO": "1"}},
		{line: 21, run: "|", env: map[string]string{}},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d steps %+v, want %d", len(got), got, len(want))
	}
	for i := range want {
		if got[i].line != want[i].line || got[i].run != want[i].run || !maps.Equal(got[i].env, want[i].env) {
			t.Errorf("step %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

// TestQualityGateStepRunsWholeSuite reads ci.yml and fails unless a step turns
// the quality regression gate on (MP3_QUALITY_BASELINE non-empty, the
// activation predicate gateEnabled uses) and every such step tests ./...
// unfiltered. Dropping the env line would let TestQualityBaseline skip with CI
// green, and narrowing the step can stop it from building this package, where
// the run-time guards (TestQualityGateActivatedInCI and TestMain) live. It
// reads the file rather than the environment so it fails in the commit that
// breaks the step, and depends on no env itself. It also fails unless a step
// that is not a gate step selects it (the compat step does), because a gate
// step that stops building this package cannot run it; an edit that narrows
// the gate step and drops this test from that other step at once is not caught.
func TestQualityGateStepRunsWholeSuite(t *testing.T) {
	const path = ".github/workflows/ci.yml"
	steps := parseSteps(readRepoFile(t, path))
	var gated []ciStep
	for _, s := range steps {
		if isGateStep(s) {
			gated = append(gated, s)
		}
	}
	if len(gated) == 0 {
		t.Fatalf("%s: no step sets MP3_QUALITY_BASELINE: the quality regression gate (TestQualityBaseline) "+
			"would silently skip in CI. Restore the env on the test job's full-suite step.", path)
	}
	for _, s := range gated {
		if err := wholeSuite(s.run); err != nil {
			t.Errorf("%s:%d: the quality gate step %v", path, s.line, err)
		}
	}
	if !runsOutsideGate(steps, "./tools/quality", t.Name()) {
		t.Errorf("%s: no step other than the quality gate step runs %s on ./tools/quality, so an edit that "+
			"narrows the gate step would stop this check from running anywhere; keep it in the compat step's -run filter",
			path, t.Name())
	}
}

// isGateStep reports whether a step turns the quality regression gate on: its
// MP3_QUALITY_BASELINE is non-empty, the activation predicate gateEnabled uses.
func isGateStep(s ciStep) bool { return s.env["MP3_QUALITY_BASELINE"] != "" }

// runsOutsideGate reports whether a step that is not a gate step runs the test
// name on pkg.
func runsOutsideGate(steps []ciStep, pkg, name string) bool {
	for _, s := range steps {
		if !isGateStep(s) && selectsTest(s.run, pkg, name) {
			return true
		}
	}
	return false
}

func TestRunsOutsideGate(t *testing.T) {
	const gate = `      - run: go test ./... -timeout 20m
        env:
          MP3_QUALITY_BASELINE: '1'
`
	const compat = `      - run: go test ./tools/quality -run 'TestHarness|TestGuard' -v
        env:
          MP3_REQUIRE_LAME: '1'
`
	cases := []struct {
		name, wf string
		ok       bool
	}{
		{"gate and compat", gate + compat, true},
		{"gate only", gate, false},
		{"selecting step is itself a gate step", gate + strings.Replace(compat, "MP3_REQUIRE_LAME", "MP3_QUALITY_BASELINE", 1), false},
		{"compat drops the test", gate + strings.Replace(compat, "|TestGuard", "", 1), false},
	}
	for _, c := range cases {
		if got := runsOutsideGate(parseSteps([]byte(c.wf)), "./tools/quality", "TestGuard"); got != c.ok {
			t.Errorf("%s: runsOutsideGate = %v, want %v", c.name, got, c.ok)
		}
	}
}

// taskCommand returns the env assignments and the command of a Taskfile task
// whose cmds is a one-element flow sequence (`cmds: ["VAR=1 go test ..."]`).
func taskCommand(taskfile []byte, name string) (env map[string]string, cmd string, err error) {
	lines := strings.Split(string(taskfile), "\n")
	start := slices.Index(lines, "  "+name+":")
	if start < 0 {
		return nil, "", fmt.Errorf("no task %s", name)
	}
	for _, l := range lines[start+1:] {
		if !strings.HasPrefix(l, "    ") {
			break
		}
		v, ok := strings.CutPrefix(strings.TrimSpace(l), "cmds:")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		if !strings.HasPrefix(v, "[") || !strings.HasSuffix(v, "]") || strings.Contains(v, `", "`) {
			return nil, "", fmt.Errorf("task %s: cmds is %s, want a one-element flow sequence", name, v)
		}
		f := strings.Fields(strings.Trim(v, `[]"`))
		env = map[string]string{}
		for len(f) > 0 {
			k, val, ok := strings.Cut(f[0], "=")
			if !ok || strings.HasPrefix(k, "-") {
				break
			}
			env[k] = val
			f = f[1:]
		}
		return env, strings.Join(f, " "), nil
	}
	return nil, "", fmt.Errorf("task %s has no cmds line", name)
}

// unquoted splits a command into fields with surrounding quotes dropped, so a
// pattern spelled 'X' in one file and X in the other compares equal.
func unquoted(cmd string) []string {
	f := strings.Fields(cmd)
	for i := range f {
		f[i] = strings.Trim(f[i], `'"`)
	}
	return f
}

// TestTasksMatchCI keeps the Taskfile tasks that stand for a CI step identical
// to it: same command, same env. Each pair is found through an env variable
// only that step sets. README.md and AGENTS.md tell contributors these tasks
// run what CI runs; without this check a CI edit leaves them behind silently.
func TestTasksMatchCI(t *testing.T) {
	const ciPath = ".github/workflows/ci.yml"
	steps := parseSteps(readRepoFile(t, ciPath))
	taskfile := readRepoFile(t, "Taskfile.yml")
	for _, pair := range []struct{ task, key string }{
		{"compat", "MP3_REQUIRE_COMPAT"},
		{"quality:smoke", "MP3_REQUIRE_LAME"},
		{"throughput:gate", "MP3_THROUGHPUT_GATE"},
	} {
		t.Run(pair.task, func(t *testing.T) {
			matched := stepsWithEnv(steps, pair.key)
			if len(matched) != 1 {
				t.Fatalf("%s: %d steps set %s, want exactly one", ciPath, len(matched), pair.key)
			}
			step := matched[0]
			env, cmd, err := taskCommand(taskfile, pair.task)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(unquoted(cmd), unquoted(step.run)) || !maps.Equal(env, step.env) {
				t.Fatalf("task %s runs %v %q but %s:%d runs %v %q; keep them identical",
					pair.task, env, cmd, ciPath, step.line, step.env, step.run)
			}
		})
	}
}
