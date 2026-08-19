// Package diagnose answers one question: is this test failure yours?
//
// The flow is deliberately short. Run the suite in the working tree; if it
// passes there is nothing to explain. Run it again to establish the failure is
// deterministic, because attributing a flaky failure to anything is nonsense.
// Then run it once at the selected baseline in an isolated checkout and compare
// *which* failure each produced.
package diagnose

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/KazdelPotatoLover/culpa/internal/runner"
	"github.com/KazdelPotatoLover/culpa/internal/signature"
	"github.com/KazdelPotatoLover/culpa/internal/worktree"
)

// Verdict is the answer. The set is closed: every path through Run ends at
// exactly one of these.
type Verdict string

const (
	// NotReproduced means the command passes in the working tree right now.
	NotReproduced Verdict = "not_reproduced"
	// Flaky means the same tree produced different outcomes across runs.
	Flaky Verdict = "flaky"
	// PreExisting means the baseline fails the same way, so the change is not at fault.
	PreExisting Verdict = "pre_existing"
	// CausedByChange means the baseline is clean and the working tree is not.
	CausedByChange Verdict = "caused_by_change"
	// Inconclusive means culpa could not ask the question properly.
	Inconclusive Verdict = "inconclusive"
)

const (
	StageSetup          = "setup"
	StageCurrent        = "current"
	StageCurrentRepeat  = "current_repeat"
	StagePreflight      = "preflight"
	StageBaselineSetup  = "baseline_setup"
	StageBaseline       = "baseline"
	StageBaselineRepeat = "baseline_repeat"
)

// Tree names where a run happened.
const (
	TreeCurrent  = "current"
	TreeBaseline = "baseline"
)

// Outcome of a single run.
const (
	OutcomePass    = "pass"
	OutcomeFail    = "fail"
	OutcomeTimeout = "timeout"
	OutcomeError   = "error"
)

// Run records one execution for the report.
type Run struct {
	Tree      string `json:"tree"`
	Attempt   int    `json:"attempt"`
	Outcome   string `json:"outcome"`
	ExitCode  int    `json:"exit_code"`
	Millis    int64  `json:"ms"`
	StdoutLog string `json:"stdout_log,omitempty"`
	StderrLog string `json:"stderr_log,omitempty"`
	// Signature is present only when this run failed *differently* from
	// Report.Signature. A failed run without one matched it; see compactRuns.
	Signature *signature.Signature `json:"signature,omitempty"`
}

// EnvironmentIssue describes an external condition that prevented a reliable
// comparison. It refines inconclusive without adding a new verdict or exit code.
type EnvironmentIssue struct {
	Kind    string `json:"kind"`
	Tree    string `json:"tree,omitempty"`
	Attempt int    `json:"attempt,omitempty"`
	Marker  string `json:"marker,omitempty"`
}

// Report is culpa's complete output.
type Report struct {
	Verdict Verdict  `json:"verdict"`
	Command []string `json:"command"`

	// Signature is the failure being attributed, absent when nothing failed.
	Signature *signature.Signature `json:"signature,omitempty"`
	// NewFailures lists failures present now but not at the baseline. Populated only
	// for caused_by_change, and only when the framework was recognised.
	NewFailures []string `json:"new_failures,omitempty"`
	// AlsoFailingAtHead lists failures the change is not responsible for.
	AlsoFailingAtHead []string `json:"also_failing_at_head,omitempty"`

	Runs         []Run             `json:"runs"`
	BaselineRef  string            `json:"baseline_ref,omitempty"`
	BaselineSHA  string            `json:"baseline_sha,omitempty"`
	ChangedFiles []string          `json:"changed_files,omitempty"`
	Linked       []string          `json:"linked,omitempty"`
	Stage        string            `json:"stage,omitempty"`
	Environment  *EnvironmentIssue `json:"environment,omitempty"`
	LogDir       string            `json:"log_dir,omitempty"`

	// Reason explains an inconclusive verdict; Hint suggests a fix.
	Reason string   `json:"reason,omitempty"`
	Hint   string   `json:"hint,omitempty"`
	Notes  []string `json:"notes,omitempty"`
}

// Options configure a diagnosis.
type Options struct {
	Command []string
	Dir     string
	// Base is the Git revision used for the isolated baseline checkout.
	Base    string
	Timeout time.Duration
	// Runs is how many times the working tree is executed to prove the failure
	// is deterministic. 1 disables flake detection.
	Runs         int
	Links        []string
	DefaultLinks bool
	Regex        *regexp.Regexp
	// KeepLogs retains complete stdout/stderr for every run unless the verdict
	// is not_reproduced. LogDir selects the parent directory for the log bundle.
	KeepLogs bool
	LogDir   string
	// OnRun is called as each run completes, for live progress.
	OnRun func(Run)
}

// Diagnose performs the diagnosis. It never returns an error: a question culpa
// cannot answer is reported as Inconclusive with a reason.
func Diagnose(ctx context.Context, opts Options) (rep Report) {
	rep = Report{Command: opts.Command}
	logs := newLogSession(opts.KeepLogs, opts.LogDir)
	defer func() {
		logs.finish(&rep)
		rep.compactRuns()
	}()

	if opts.Runs < 1 {
		opts.Runs = 1
	}
	if opts.Base == "" {
		opts.Base = "HEAD"
	}
	rep.BaselineRef = opts.Base

	repoRoot, err := worktree.RepoRoot(ctx, opts.Dir)
	if err != nil {
		return inconclusive(rep, StageSetup, "culpa needs a git repository to compare against", err.Error(), nil)
	}
	sha, err := worktree.ResolveRevision(ctx, repoRoot, opts.Base)
	if err != nil {
		return inconclusive(rep, StageSetup, "the baseline revision could not be resolved: "+err.Error(),
			"choose an existing commit, branch, or tag with --base", nil)
	}
	rep.BaselineSHA = sha
	rep.ChangedFiles, _ = worktree.ChangedFiles(ctx, repoRoot, sha)

	sigOpts := signature.Options{Regex: opts.Regex}

	// --- the working tree, first run -------------------------------------
	first := execute(ctx, &opts, &rep, logs, TreeCurrent, 1, opts.Dir, sigOpts)
	firstEnvironment := classifyEnvironment(first, TreeCurrent, 1)

	if first.StartErr != nil {
		return inconclusive(rep, StageCurrent, "the command could not be started: "+first.StartErr.Error(),
			environmentHint(firstEnvironment), firstEnvironment)
	}
	if first.TimedOut {
		return inconclusive(rep, StageCurrent, "the command timed out in the working tree",
			environmentHint(firstEnvironment), firstEnvironment)
	}
	if first.Passed() {
		rep.Verdict = NotReproduced
		return rep
	}

	current := signature.Extract(first.Combined(), sigOpts)
	rep.Signature = &current

	if len(rep.ChangedFiles) > 0 {
		if err := worktree.Preflight(ctx, repoRoot); err != nil {
			issue := &EnvironmentIssue{Kind: "git_baseline", Tree: TreeBaseline, Marker: err.Error()}
			return inconclusive(rep, StagePreflight,
				"the baseline checkout cannot be created: "+err.Error(), environmentHint(issue), issue)
		}
	}

	// --- is the failure even deterministic? ------------------------------
	for i := 1; i < opts.Runs; i++ {
		attempt := i + 1
		r := execute(ctx, &opts, &rep, logs, TreeCurrent, attempt, opts.Dir, sigOpts)
		runEnvironment := classifyEnvironment(r, TreeCurrent, attempt)

		if !r.Usable() {
			return inconclusive(rep, StageCurrentRepeat, "a repeat run of the working tree could not complete",
				environmentHint(runEnvironment), runEnvironment)
		}
		if r.Passed() {
			if firstEnvironment != nil {
				return inconclusive(rep, StageCurrentRepeat,
					"an environmental failure appeared inconsistently in the working tree",
					environmentHint(firstEnvironment), firstEnvironment)
			}
			rep.Verdict = Flaky
			rep.Notes = append(rep.Notes,
				fmt.Sprintf("The working tree both passed and failed across %d runs; "+
					"attribution is meaningless until the test is stable.", i+1))
			return rep
		}
		if got := signature.Extract(r.Combined(), sigOpts); !sameFailure(current, got) {
			if firstEnvironment != nil || runEnvironment != nil {
				issue := firstEnvironment
				if issue == nil {
					issue = runEnvironment
				}
				return inconclusive(rep, StageCurrentRepeat,
					"the working tree produced inconsistent results involving an environmental failure",
					environmentHint(issue), issue)
			}
			rep.Verdict = Flaky
			rep.Notes = append(rep.Notes,
				"The working tree failed differently across runs: "+
					current.Describe()+" then "+got.Describe()+".")
			return rep
		}
	}

	// No changed files means the working tree has the same source as the
	// baseline. Checking out another tree would run identical code, so skip it.
	if len(rep.ChangedFiles) == 0 {
		if blocksCleanTree(firstEnvironment) {
			return inconclusive(rep, StageCurrent,
				"the clean working tree is blocked by the test environment",
				environmentHint(firstEnvironment), firstEnvironment)
		}
		rep.Verdict = PreExisting
		rep.Notes = append(rep.Notes,
			"There are no source changes relative to "+opts.Base+", so this failure cannot be caused by one.")
		return rep
	}

	// --- the selected baseline, in an isolated checkout -------------------
	linkCandidates := worktree.LinkCandidates(repoRoot, opts.Dir, opts.DefaultLinks, opts.Links)
	wt, err := worktree.Create(ctx, repoRoot, sha, linkCandidates)
	if err != nil {
		issue := &EnvironmentIssue{Kind: "git_baseline", Tree: TreeBaseline, Marker: err.Error()}
		return inconclusive(rep, StageBaselineSetup,
			"could not check out the baseline for comparison: "+err.Error(), environmentHint(issue), issue)
	}
	defer wt.Close()
	rep.Linked = wt.Linked()
	if note := sharedDependencyNote(rep.ChangedFiles, rep.Linked, opts.Base); note != "" {
		rep.Notes = append(rep.Notes, note)
	}

	baselineDir, err := correspondingDir(repoRoot, opts.Dir, wt.Path)
	if err != nil {
		return inconclusive(rep, StageBaselineSetup, "could not map the working directory into the baseline: "+err.Error(),
			"run culpa from inside the repository", nil)
	}
	if info, statErr := os.Stat(baselineDir); statErr != nil || !info.IsDir() {
		return inconclusive(rep, StageBaselineSetup,
			"the current working directory does not exist at the selected baseline",
			"run from the repository root with a command that selects the project explicitly", nil)
	}

	base := execute(ctx, &opts, &rep, logs, TreeBaseline, 1, baselineDir, sigOpts)
	baselineEnvironment := classifyEnvironment(base, TreeBaseline, 1)

	if base.StartErr != nil {
		return inconclusive(rep, StageBaseline,
			"the command could not be started at the baseline: "+base.StartErr.Error(),
			linkHint(nil), baselineEnvironment)
	}
	if base.TimedOut {
		return inconclusive(rep, StageBaseline, "the command timed out at the baseline",
			environmentHint(baselineEnvironment), baselineEnvironment)
	}

	if base.Passed() {
		rep.Verdict = CausedByChange
		rep.NewFailures = current.Value
		return rep
	}

	baseline := signature.Extract(base.Combined(), sigOpts)

	if sameEnvironment(firstEnvironment, baselineEnvironment) {
		return inconclusive(rep, StageBaseline,
			"the working tree and baseline are blocked by the same environmental failure",
			environmentHint(baselineEnvironment), baselineEnvironment)
	}
	if baselineEnvironment != nil && firstEnvironment == nil {
		hint := environmentHint(baselineEnvironment)
		if baselineEnvironment.Kind == "dependency_missing" {
			hint = linkHint(rep.Linked)
		}
		return inconclusive(rep, StageBaseline,
			"the baseline could not run reliably in the isolated checkout",
			hint, baselineEnvironment)
	}

	// --- a failing baseline exonerates the change, so verify it ----------
	//
	// Extra runs are spent here and not on a passing baseline on purpose. The
	// costly mistake is telling an agent "not your fault" when it is: it stops
	// looking. A flaky baseline is the only way that mistake happens, so the
	// check goes where the harm is.
	if current.ExplainedBy(baseline) {
		for i := 1; i < opts.Runs; i++ {
			attempt := i + 1
			r := execute(ctx, &opts, &rep, logs, TreeBaseline, attempt, baselineDir, sigOpts)
			runEnvironment := classifyEnvironment(r, TreeBaseline, attempt)
			if !r.Usable() {
				return inconclusive(rep, StageBaselineRepeat,
					"a repeat run of the baseline could not complete", environmentHint(runEnvironment), runEnvironment)
			}
			if r.Passed() || !current.ExplainedBy(signature.Extract(r.Combined(), sigOpts)) {
				if baselineEnvironment != nil || runEnvironment != nil {
					issue := baselineEnvironment
					if issue == nil {
						issue = runEnvironment
					}
					return inconclusive(rep, StageBaselineRepeat,
						"the baseline produced inconsistent results involving an environmental failure",
						environmentHint(issue), issue)
				}
				rep.Verdict = Flaky
				rep.Notes = append(rep.Notes,
					"The baseline failed inconsistently, so it cannot be used to exonerate the change.")
				return rep
			}
		}
		rep.Verdict = PreExisting
		rep.AlsoFailingAtHead = current.Value
		return rep
	}

	rep.Verdict = CausedByChange
	rep.NewFailures = current.New(baseline)
	if baseline.Kind == current.Kind {
		var shared []string
		for _, v := range current.Value {
			for _, b := range baseline.Value {
				if v == b {
					shared = append(shared, v)
				}
			}
		}
		rep.AlsoFailingAtHead = shared
	} else {
		rep.Notes = append(rep.Notes,
			"The baseline also fails, but differently ("+baseline.Describe()+"), so it does not explain this failure.")
	}
	return rep
}

func correspondingDir(repoRoot, currentDir, baselineRoot string) (string, error) {
	rel, err := filepath.Rel(repoRoot, currentDir)
	if err != nil {
		return "", err
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("working directory is outside the repository")
	}
	return filepath.Join(baselineRoot, rel), nil
}

func execute(ctx context.Context, opts *Options, rep *Report, logs *logSession, tree string, attempt int, dir string, sigOpts signature.Options) runner.Result {
	runLog := logs.open(tree, attempt)
	stdout, stderr := runLog.writers()
	res := runner.Run(ctx, runner.Spec{
		Args: opts.Command, Dir: dir, Timeout: opts.Timeout,
		Stdout: stdout, Stderr: stderr,
	})
	logs.errors = append(logs.errors, runLog.close()...)
	rep.record(opts, tree, attempt, res, sigOpts, runLog)
	return res
}

func (r *Report) record(opts *Options, tree string, attempt int, res runner.Result, sigOpts signature.Options, logs *runLog) {
	run := Run{Tree: tree, Attempt: attempt, ExitCode: res.ExitCode, Millis: res.Duration.Milliseconds()}
	if logs != nil {
		run.StdoutLog = logs.stdoutName
		run.StderrLog = logs.stderrName
	}
	switch {
	case res.StartErr != nil:
		run.Outcome = OutcomeError
	case res.TimedOut:
		run.Outcome = OutcomeTimeout
	case res.Passed():
		run.Outcome = OutcomePass
	default:
		run.Outcome = OutcomeFail
		s := signature.Extract(res.Combined(), sigOpts)
		run.Signature = &s
	}
	r.Runs = append(r.Runs, run)
	if opts.OnRun != nil {
		opts.OnRun(run)
	}
}

func sameFailure(a, b signature.Signature) bool {
	return a.ExplainedBy(b) && b.ExplainedBy(a)
}

// compactRuns drops per-run signatures that merely repeat the headline one.
//
// A run's signature is evidence, and evidence earns its tokens only when it
// says something the headline does not — that this run failed differently from
// the failure being attributed. Restating an identical list of test names once
// per run costs an agent real context for no information, and a suite failing
// fifty tests pays that four times over.
func (r *Report) compactRuns() {
	if r.Signature == nil {
		return
	}
	for i := range r.Runs {
		if s := r.Runs[i].Signature; s != nil && sameFailure(*s, *r.Signature) {
			r.Runs[i].Signature = nil
		}
	}
}

func inconclusive(rep Report, stage, reason, hint string, environment *EnvironmentIssue) Report {
	rep.Verdict = Inconclusive
	rep.Stage = stage
	rep.Reason = reason
	rep.Hint = hint
	rep.Environment = environment
	return rep
}

func linkHint(linked []string) string {
	base := "the checkout has no gitignored dependencies; pass --link <dir> for what the suite needs (e.g. --link node_modules)"
	if len(linked) > 0 {
		return base + "; currently linking: " + strings.Join(linked, ", ")
	}
	return base
}
