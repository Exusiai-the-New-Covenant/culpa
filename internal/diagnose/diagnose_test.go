package diagnose

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fixture is a throwaway git repository whose "test suite" is a shell script we
// control, so each scenario can be provoked exactly and run in milliseconds.
type fixture struct {
	t    *testing.T
	root string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, root: t.TempDir()}
	f.git("init", "-b", "main")
	return f
}

func (f *fixture) git(args ...string) string {
	f.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = f.root
	cmd.Env = append(os.Environ(),
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_AUTHOR_NAME=culpa", "GIT_AUTHOR_EMAIL=culpa@example.com",
		"GIT_COMMITTER_NAME=culpa", "GIT_COMMITTER_EMAIL=culpa@example.com",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		f.t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

func (f *fixture) write(path, content string) {
	f.t.Helper()
	full := filepath.Join(f.root, path)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) script(content string) {
	f.t.Helper()
	f.scriptAt("check.sh", content)
}

func (f *fixture) scriptAt(path, content string) {
	f.t.Helper()
	full := filepath.Join(f.root, path)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte("#!/bin/sh\n"+content), 0o755); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) commit(msg string) {
	f.t.Helper()
	f.git("add", "-A")
	f.git("commit", "-m", msg)
}

func (f *fixture) diagnose(opts ...func(*Options)) Report {
	f.t.Helper()
	o := Options{
		Command: []string{"./check.sh"},
		Dir:     f.root,
		Timeout: 30 * time.Second,
		Runs:    3,
	}
	for _, fn := range opts {
		fn(&o)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	return Diagnose(ctx, o)
}

// assertPristine is run after every scenario: culpa must leave no trace.
func (f *fixture) assertPristine(before string) {
	f.t.Helper()
	if after := f.git("status", "--porcelain=v1", "--untracked-files=all"); after != before {
		f.t.Errorf("working tree changed.\nbefore:\n%s\nafter:\n%s", before, after)
	}
	list := f.git("worktree", "list", "--porcelain")
	if n := strings.Count(list, "worktree "); n != 1 {
		f.t.Errorf("expected only the main worktree, got %d:\n%s", n, list)
	}
}

func (f *fixture) status() string {
	f.t.Helper()
	return f.git("status", "--porcelain=v1", "--untracked-files=all")
}

func countRuns(rep Report, tree string) int {
	n := 0
	for _, r := range rep.Runs {
		if r.Tree == tree {
			n++
		}
	}
	return n
}

// --- scenarios ---------------------------------------------------------

func TestCausedByChange(t *testing.T) {
	f := newFixture(t)
	f.script(`
if [ "$(cat value.txt)" != "ok" ]; then
  echo "--- FAIL: TestValue (0.00s)"
  exit 1
fi
`)
	f.write("value.txt", "ok")
	f.commit("green at head")
	before := f.status()

	f.write("value.txt", "broken") // the agent's edit
	before = f.status()

	rep := f.diagnose()
	if rep.Verdict != CausedByChange {
		t.Fatalf("verdict = %q, want caused_by_change (reason: %s)", rep.Verdict, rep.Reason)
	}
	if len(rep.NewFailures) != 1 || rep.NewFailures[0] != "TestValue" {
		t.Errorf("new failures = %v, want [TestValue]", rep.NewFailures)
	}
	if got := countRuns(rep, TreeBaseline); got != 1 {
		t.Errorf("a passing baseline should be run once, got %d", got)
	}
	f.assertPristine(before)
}

func TestPreExisting(t *testing.T) {
	f := newFixture(t)
	f.script(`
echo "--- FAIL: TestValue (0.00s)"
exit 1
`)
	f.write("value.txt", "ok")
	f.commit("already broken at head")

	f.write("unrelated.txt", "an edit that is not the cause")
	before := f.status()

	rep := f.diagnose()
	if rep.Verdict != PreExisting {
		t.Fatalf("verdict = %q, want pre_existing (reason: %s)", rep.Verdict, rep.Reason)
	}
	if len(rep.AlsoFailingAtHead) != 1 || rep.AlsoFailingAtHead[0] != "TestValue" {
		t.Errorf("also failing at head = %v, want [TestValue]", rep.AlsoFailingAtHead)
	}
	// A failing baseline exonerates the change, so it must be re-run to prove
	// it is not itself flaky.
	if got := countRuns(rep, TreeBaseline); got != 3 {
		t.Errorf("a failing baseline should be repeated, got %d runs", got)
	}
	f.assertPristine(before)
}

// The case that makes culpa worth writing. HEAD also exits non-zero, but for a
// different reason: a file the agent created is not committed, so HEAD does not
// build. `git stash && test` would report this as pre-existing and send the
// agent looking for a bug it did not write.
func TestBaselineFailingDifferentlyIsNotPreExisting(t *testing.T) {
	f := newFixture(t)
	f.script(`
if [ ! -f helper.txt ]; then
  echo "# example/pkg"
  echo "main.go:3:2: undefined: helper"
  exit 1
fi
if [ "$(cat value.txt)" != "ok" ]; then
  echo "--- FAIL: TestValue (0.00s)"
  exit 1
fi
`)
	f.write("value.txt", "ok")
	f.commit("head has no helper")

	f.write("helper.txt", "new file, not yet committed")
	f.write("value.txt", "broken")
	before := f.status()

	rep := f.diagnose()
	if rep.Verdict != CausedByChange {
		t.Fatalf("verdict = %q, want caused_by_change; a build failure at HEAD "+
			"must not be mistaken for the same failure (reason: %s)", rep.Verdict, rep.Reason)
	}
	if len(rep.NewFailures) != 1 || rep.NewFailures[0] != "TestValue" {
		t.Errorf("new failures = %v, want [TestValue]", rep.NewFailures)
	}
	if len(rep.Notes) == 0 || !strings.Contains(strings.Join(rep.Notes, " "), "differently") {
		t.Errorf("expected a note that the baseline fails differently, got %v", rep.Notes)
	}
	f.assertPristine(before)
}

func TestFlakyStopsBeforeTheBaseline(t *testing.T) {
	f := newFixture(t)
	counter := filepath.Join(t.TempDir(), "n")
	t.Setenv("CULPA_TEST_COUNTER", counter)

	f.script(`
n=$(cat "$CULPA_TEST_COUNTER" 2>/dev/null || echo 0)
echo $((n + 1)) > "$CULPA_TEST_COUNTER"
if [ $((n % 2)) -eq 0 ]; then
  echo "--- FAIL: TestFlaky (0.00s)"
  exit 1
fi
exit 0
`)
	f.write("value.txt", "ok")
	f.commit("flaky suite")
	before := f.status()

	rep := f.diagnose()
	if rep.Verdict != Flaky {
		t.Fatalf("verdict = %q, want flaky", rep.Verdict)
	}
	if got := countRuns(rep, TreeBaseline); got != 0 {
		t.Errorf("flaky trees must not be compared against a baseline, got %d baseline runs", got)
	}
	f.assertPristine(before)
}

func TestSharedNetworkRestrictionIsInconclusive(t *testing.T) {
	f := newFixture(t)
	f.script(`
echo "listen tcp 127.0.0.1:6379: bind: operation not permitted" >&2
exit 1
`)
	f.write("value.txt", "ok")
	f.commit("environment blocked")
	f.write("value.txt", "edited")
	before := f.status()

	rep := f.diagnose()
	if rep.Verdict != Inconclusive {
		t.Fatalf("verdict = %q, want inconclusive", rep.Verdict)
	}
	if rep.Stage != StageBaseline {
		t.Errorf("stage = %q, want %q", rep.Stage, StageBaseline)
	}
	if rep.Environment == nil || rep.Environment.Kind != "network_bind" {
		t.Fatalf("environment = %#v, want network_bind", rep.Environment)
	}
	f.assertPristine(before)
}

func TestGenericPermissionMessageCanStillBePreExisting(t *testing.T) {
	f := newFixture(t)
	f.script(`
echo "permission denied"
exit 1
`)
	f.write("value.txt", "ok")
	f.commit("pre-existing application failure")
	f.write("value.txt", "edited")
	before := f.status()

	rep := f.diagnose()
	if rep.Verdict != PreExisting {
		t.Fatalf("verdict = %q, want pre_existing (environment: %#v)", rep.Verdict, rep.Environment)
	}
	f.assertPristine(before)
}

func TestEnvironmentalInstabilityIsInconclusiveNotFlaky(t *testing.T) {
	f := newFixture(t)
	f.write(".gitignore", ".run-state\n")
	f.script(`
if [ ! -f .run-state ]; then
  touch .run-state
  echo "listen tcp 127.0.0.1:6379: bind: operation not permitted" >&2
  exit 1
fi
exit 0
`)
	f.write("value.txt", "ok")
	f.commit("environment changes between runs")
	f.write("value.txt", "edited")
	before := f.status()

	rep := f.diagnose()
	if rep.Verdict != Inconclusive {
		t.Fatalf("verdict = %q, want inconclusive", rep.Verdict)
	}
	if rep.Stage != StageCurrentRepeat {
		t.Errorf("stage = %q, want %q", rep.Stage, StageCurrentRepeat)
	}
	if rep.Environment == nil || rep.Environment.Kind != "network_bind" {
		t.Fatalf("environment = %#v, want network_bind", rep.Environment)
	}
	f.assertPristine(before)
}

func TestCurrentOnlyEnvironmentFailureCanStillBeCausedByChange(t *testing.T) {
	f := newFixture(t)
	f.script(`
if [ "$(cat value.txt)" != "ok" ]; then
  echo "listen tcp 127.0.0.1:6379: bind: operation not permitted" >&2
  exit 1
fi
`)
	f.write("value.txt", "ok")
	f.commit("green at head")
	f.write("value.txt", "broken")
	before := f.status()

	rep := f.diagnose()
	if rep.Verdict != CausedByChange {
		t.Fatalf("verdict = %q, want caused_by_change (reason: %s)", rep.Verdict, rep.Reason)
	}
	f.assertPristine(before)
}

// A suite that needs a gitignored dependency fails in the isolated checkout for
// reasons that say nothing about the code. Report that honestly rather than
// blaming the change.
func TestMissingGitignoredDependencyIsInconclusive(t *testing.T) {
	f := newFixture(t)
	f.script(`
if [ ! -d node_modules ]; then
  echo "Error: Cannot find module 'left-pad'"
  exit 1
fi
echo "--- FAIL: TestValue (0.00s)"
exit 1
`)
	f.write(".gitignore", "node_modules/\n")
	f.write("value.txt", "ok")
	f.commit("needs node_modules")

	f.write("node_modules/left-pad/index.js", "module.exports = 1\n")
	f.write("value.txt", "edited")
	before := f.status()

	rep := f.diagnose(func(o *Options) { o.Links = nil })
	if rep.Verdict != Inconclusive {
		t.Fatalf("verdict = %q, want inconclusive", rep.Verdict)
	}
	if !strings.Contains(rep.Hint, "--link") {
		t.Errorf("hint should point at --link, got %q", rep.Hint)
	}
	f.assertPristine(before)

	// With the dependency linked in, the same repository resolves cleanly.
	rep = f.diagnose(func(o *Options) { o.Links = []string{"node_modules"} })
	if rep.Verdict != PreExisting {
		t.Fatalf("with --link node_modules: verdict = %q, want pre_existing (reason: %s)",
			rep.Verdict, rep.Reason)
	}
	if len(rep.Linked) != 1 || rep.Linked[0] != "node_modules" {
		t.Errorf("linked = %v, want [node_modules]", rep.Linked)
	}
	f.assertPristine(before)

	// The linked dependency must survive.
	if _, err := os.Stat(filepath.Join(f.root, "node_modules", "left-pad", "index.js")); err != nil {
		t.Fatalf("the real node_modules was damaged: %v", err)
	}
}

func TestNotReproduced(t *testing.T) {
	f := newFixture(t)
	f.script("exit 0\n")
	f.write("value.txt", "ok")
	f.commit("green")
	f.write("value.txt", "edited but harmless")
	before := f.status()

	rep := f.diagnose()
	if rep.Verdict != NotReproduced {
		t.Fatalf("verdict = %q, want not_reproduced", rep.Verdict)
	}
	if len(rep.Runs) != 1 {
		t.Errorf("a passing tree needs exactly one run, got %d", len(rep.Runs))
	}
	f.assertPristine(before)
}

// With nothing uncommitted the working tree *is* HEAD, so checking out a
// baseline would run identical code. Skip it.
func TestCleanTreeSkipsTheBaselineEntirely(t *testing.T) {
	f := newFixture(t)
	f.script(`
echo "--- FAIL: TestValue (0.00s)"
exit 1
`)
	f.commit("broken and committed")
	before := f.status()

	rep := f.diagnose()
	if rep.Verdict != PreExisting {
		t.Fatalf("verdict = %q, want pre_existing", rep.Verdict)
	}
	if got := countRuns(rep, TreeBaseline); got != 0 {
		t.Errorf("a clean tree needs no baseline checkout, got %d runs", got)
	}
	f.assertPristine(before)
}

func TestBaselinePreservesRepositoryRelativeWorkingDirectory(t *testing.T) {
	f := newFixture(t)
	f.scriptAt("ui/check.sh", `
if [ "$(basename "$PWD")" != "ui" ]; then
  echo "wrong cwd: $PWD"
  exit 1
fi
echo "--- FAIL: TestValue (0.00s)"
exit 1
`)
	f.write("ui/value.txt", "ok")
	f.commit("failing ui test")
	f.write("unrelated.txt", "current edit")
	before := f.status()

	rep := f.diagnose(func(o *Options) {
		o.Dir = filepath.Join(f.root, "ui")
		o.Command = []string{"./check.sh"}
	})
	if rep.Verdict != PreExisting {
		t.Fatalf("verdict = %q, want pre_existing (reason: %s)", rep.Verdict, rep.Reason)
	}
	f.assertPristine(before)
}

func TestDefaultLinksIncludeCurrentProjectDependencies(t *testing.T) {
	f := newFixture(t)
	f.write(".gitignore", "ui/node_modules/\n")
	f.scriptAt("ui/check.sh", `
if [ ! -f node_modules/token ]; then
  echo "Cannot find module token"
  exit 1
fi
echo "--- FAIL: TestValue (0.00s)"
exit 1
`)
	f.commit("ui test without installed dependencies")
	f.write("ui/node_modules/token", "installed")
	f.write("unrelated.txt", "current edit")
	before := f.status()

	rep := f.diagnose(func(o *Options) {
		o.Dir = filepath.Join(f.root, "ui")
		o.Command = []string{"./check.sh"}
		o.DefaultLinks = true
	})
	if rep.Verdict != PreExisting {
		t.Fatalf("verdict = %q, want pre_existing (reason: %s)", rep.Verdict, rep.Reason)
	}
	if len(rep.Linked) != 1 || rep.Linked[0] != filepath.Join("ui", "node_modules") {
		t.Fatalf("linked = %v, want [ui/node_modules]", rep.Linked)
	}
	f.assertPristine(before)
}

func TestCustomBaseAttributesACommittedChange(t *testing.T) {
	f := newFixture(t)
	f.script(`
if [ "$(cat value.txt)" != "ok" ]; then
  echo "--- FAIL: TestValue (0.00s)"
  exit 1
fi
`)
	f.write("value.txt", "ok")
	f.commit("green baseline")
	base := strings.TrimSpace(f.git("rev-parse", "HEAD"))

	f.write("value.txt", "broken")
	f.commit("commit the regression")
	before := f.status()

	rep := f.diagnose(func(o *Options) { o.Base = base })
	if rep.Verdict != CausedByChange {
		t.Fatalf("verdict = %q, want caused_by_change (reason: %s)", rep.Verdict, rep.Reason)
	}
	if rep.BaselineSHA != base || rep.BaselineRef != base {
		t.Errorf("baseline = %q (%q), want %q", rep.BaselineRef, rep.BaselineSHA, base)
	}
	if len(rep.ChangedFiles) != 1 || rep.ChangedFiles[0] != "value.txt" {
		t.Errorf("changed files = %v, want [value.txt]", rep.ChangedFiles)
	}
	f.assertPristine(before)
}

func TestInvalidCustomBaseIsInconclusive(t *testing.T) {
	f := newFixture(t)
	f.script("exit 1\n")
	f.commit("initial")

	rep := f.diagnose(func(o *Options) { o.Base = "does-not-exist" })
	if rep.Verdict != Inconclusive || rep.Stage != StageSetup {
		t.Fatalf("verdict/stage = %q/%q, want inconclusive/setup", rep.Verdict, rep.Stage)
	}
	if !strings.Contains(rep.Hint, "--base") {
		t.Errorf("hint = %q, want --base guidance", rep.Hint)
	}
}

func TestChangedDependencyMetadataWarnsAboutSharedDependencies(t *testing.T) {
	f := newFixture(t)
	f.write(".gitignore", "ui/node_modules/\n")
	f.write("ui/package.json", `{"name":"ui","version":"1.0.0"}`)
	f.scriptAt("ui/check.sh", `
echo "--- FAIL: TestValue (0.00s)"
exit 1
`)
	f.commit("failing ui test")
	f.write("ui/package.json", `{"name":"ui","version":"2.0.0"}`)
	f.write("ui/node_modules/token", "installed")
	before := f.status()

	rep := f.diagnose(func(o *Options) {
		o.Dir = filepath.Join(f.root, "ui")
		o.Command = []string{"./check.sh"}
		o.DefaultLinks = true
	})
	if rep.Verdict != PreExisting {
		t.Fatalf("verdict = %q, want pre_existing (reason: %s)", rep.Verdict, rep.Reason)
	}
	if len(rep.Notes) == 0 || !strings.Contains(strings.Join(rep.Notes, "\n"), "dependency state may not represent") {
		t.Fatalf("notes = %v, want shared dependency warning", rep.Notes)
	}
	f.assertPristine(before)
}

func TestNonGitDirectoryIsInconclusive(t *testing.T) {
	dir := t.TempDir()
	rep := Diagnose(context.Background(), Options{
		Command: []string{"true"}, Dir: dir, Timeout: 10 * time.Second, Runs: 1,
	})
	if rep.Verdict != Inconclusive {
		t.Fatalf("verdict = %q, want inconclusive", rep.Verdict)
	}
	if !strings.Contains(rep.Reason, "git repository") {
		t.Errorf("reason = %q, want it to mention a git repository", rep.Reason)
	}
}

func TestMissingCommandIsInconclusiveNotAFailure(t *testing.T) {
	f := newFixture(t)
	f.write("value.txt", "ok")
	f.commit("init")

	rep := f.diagnose(func(o *Options) { o.Command = []string{"./definitely-not-here.sh"} })
	if rep.Verdict != Inconclusive {
		t.Fatalf("verdict = %q, want inconclusive; a command that cannot start "+
			"is not evidence about the code", rep.Verdict)
	}
	if rep.Stage != StageCurrent {
		t.Errorf("stage = %q, want current", rep.Stage)
	}
	if rep.Environment == nil || rep.Environment.Kind != "command_unavailable" {
		t.Fatalf("environment = %#v, want command_unavailable", rep.Environment)
	}
}

func TestFailureLogsAreRetained(t *testing.T) {
	f := newFixture(t)
	f.script(`
echo "stdout evidence"
echo "stderr evidence" >&2
if [ "$(cat value.txt)" != "ok" ]; then exit 1; fi
`)
	f.write("value.txt", "ok")
	f.commit("green at head")
	f.write("value.txt", "broken")
	parent := t.TempDir()

	rep := f.diagnose(func(o *Options) {
		o.Runs = 1
		o.KeepLogs = true
		o.LogDir = parent
	})
	if rep.Verdict != CausedByChange {
		t.Fatalf("verdict = %q, want caused_by_change", rep.Verdict)
	}
	if rep.LogDir == "" {
		t.Fatal("expected retained log directory")
	}
	if len(rep.Runs) != 2 {
		t.Fatalf("runs = %d, want 2", len(rep.Runs))
	}
	stdout, err := os.ReadFile(filepath.Join(rep.LogDir, rep.Runs[0].StdoutLog))
	if err != nil {
		t.Fatal(err)
	}
	stderr, err := os.ReadFile(filepath.Join(rep.LogDir, rep.Runs[0].StderrLog))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(stdout), "stdout evidence") || !strings.Contains(string(stderr), "stderr evidence") {
		t.Fatalf("logs did not retain both streams: stdout=%q stderr=%q", stdout, stderr)
	}
	info, err := os.Stat(rep.LogDir)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o700 {
		t.Errorf("log dir mode = %o, want 700", info.Mode().Perm())
	}
}

func TestRelativeLogParentProducesAbsoluteReportPath(t *testing.T) {
	f := newFixture(t)
	f.script("exit 1\n")
	f.write("value.txt", "ok")
	f.commit("failing at head")
	f.write("value.txt", "edited")

	oldDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	workingDir := t.TempDir()
	if err := os.Chdir(workingDir); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(oldDir)

	rep := f.diagnose(func(o *Options) {
		o.Runs = 1
		o.KeepLogs = true
		o.LogDir = "logs"
	})
	if rep.LogDir == "" || !filepath.IsAbs(rep.LogDir) {
		t.Fatalf("log dir = %q, want absolute path", rep.LogDir)
	}
}

func TestPassingLogsAreRemoved(t *testing.T) {
	f := newFixture(t)
	f.script("echo pass\n")
	f.write("value.txt", "ok")
	f.commit("green")
	parent := t.TempDir()

	rep := f.diagnose(func(o *Options) {
		o.KeepLogs = true
		o.LogDir = parent
	})
	if rep.Verdict != NotReproduced {
		t.Fatalf("verdict = %q, want not_reproduced", rep.Verdict)
	}
	if rep.LogDir != "" || rep.Runs[0].StdoutLog != "" || rep.Runs[0].StderrLog != "" {
		t.Fatalf("passing logs should be removed: %#v", rep)
	}
	entries, err := os.ReadDir(parent)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("log parent contains %d entries, want 0", len(entries))
	}
}

func TestLogFailureDoesNotChangeVerdict(t *testing.T) {
	f := newFixture(t)
	f.script(`
if [ "$(cat value.txt)" != "ok" ]; then exit 1; fi
`)
	f.write("value.txt", "ok")
	f.commit("green at head")
	f.write("value.txt", "broken")
	logParent := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(logParent, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}

	rep := f.diagnose(func(o *Options) {
		o.Runs = 1
		o.KeepLogs = true
		o.LogDir = logParent
	})
	if rep.Verdict != CausedByChange {
		t.Fatalf("verdict = %q, want caused_by_change", rep.Verdict)
	}
	if rep.LogDir != "" {
		t.Errorf("log dir = %q, want empty", rep.LogDir)
	}
	if len(rep.Notes) == 0 || !strings.Contains(strings.Join(rep.Notes, " "), "Log capture warning") {
		t.Fatalf("notes = %v, want log capture warning", rep.Notes)
	}
}

func TestRunsOneDisablesFlakeDetection(t *testing.T) {
	f := newFixture(t)
	f.script(`
if [ "$(cat value.txt)" != "ok" ]; then
  echo "--- FAIL: TestValue (0.00s)"
  exit 1
fi
`)
	f.write("value.txt", "ok")
	f.commit("green at head")
	f.write("value.txt", "broken")
	before := f.status()

	rep := f.diagnose(func(o *Options) { o.Runs = 1 })
	if rep.Verdict != CausedByChange {
		t.Fatalf("verdict = %q, want caused_by_change", rep.Verdict)
	}
	if got := countRuns(rep, TreeCurrent); got != 1 {
		t.Errorf("--runs 1 should run the working tree once, got %d", got)
	}
	f.assertPristine(before)
}

// The JSON report is what an agent pays context for, so a run repeats the
// headline signature only when it has something different to say.
func TestRunsOnlyCarryASignatureWhenItDiffers(t *testing.T) {
	f := newFixture(t)
	f.script(`
if [ ! -f helper.txt ]; then
  echo "main.go:3:2: undefined: helper"
  exit 1
fi
echo "--- FAIL: TestValue (0.00s)"
exit 1
`)
	f.write("value.txt", "ok")
	f.commit("head has no helper")
	f.write("helper.txt", "new file, not yet committed")
	before := f.status()

	rep := f.diagnose()
	if rep.Verdict != CausedByChange {
		t.Fatalf("verdict = %q, want caused_by_change", rep.Verdict)
	}
	if rep.Signature == nil {
		t.Fatal("the report should carry the failure being attributed")
	}
	for _, r := range rep.Runs {
		switch r.Tree {
		case TreeCurrent:
			// Identical to the headline, so it is dropped.
			if r.Signature != nil {
				t.Errorf("a current run restated the headline signature: %+v", r.Signature)
			}
		case TreeBaseline:
			// HEAD fails to build; that is the whole point of the verdict.
			if r.Signature == nil {
				t.Error("the baseline failed differently and must keep its signature")
			}
		}
	}
	f.assertPristine(before)
}

// A tree that fails inconsistently must keep both signatures: dropping the
// second would erase the evidence for the verdict.
func TestFlakyRunsKeepTheirDifferingSignatures(t *testing.T) {
	f := newFixture(t)
	counter := filepath.Join(t.TempDir(), "n")
	t.Setenv("CULPA_TEST_COUNTER", counter)

	f.script(`
n=$(cat "$CULPA_TEST_COUNTER" 2>/dev/null || echo 0)
echo $((n + 1)) > "$CULPA_TEST_COUNTER"
if [ $((n % 2)) -eq 0 ]; then
  echo "--- FAIL: TestOne (0.00s)"
else
  echo "--- FAIL: TestTwo (0.00s)"
fi
exit 1
`)
	f.write("value.txt", "ok")
	f.commit("two-faced suite")
	before := f.status()

	rep := f.diagnose()
	if rep.Verdict != Flaky {
		t.Fatalf("verdict = %q, want flaky", rep.Verdict)
	}
	kept := 0
	for _, r := range rep.Runs {
		if r.Signature != nil {
			kept++
		}
	}
	if kept == 0 {
		t.Error("the run that failed differently must keep its signature as evidence")
	}
	f.assertPristine(before)
}
