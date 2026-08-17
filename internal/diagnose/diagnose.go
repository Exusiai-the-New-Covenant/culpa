// Package diagnose answers one question: is this test failure yours?
//
// The flow is deliberately short. Run the suite in the working tree; if it
// passes there is nothing to explain. Run it again to establish the failure is
// deterministic, because attributing a flaky failure to anything is nonsense.
// Then run it once at HEAD in an isolated checkout and compare *which* failure
// each produced.
package diagnose

import (
	"context"
	"fmt"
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
	// PreExisting means HEAD fails the same way, so the change is not at fault.
	PreExisting Verdict = "pre_existing"
	// CausedByChange means HEAD is clean and the working tree is not.
	CausedByChange Verdict = "caused_by_change"
	// Inconclusive means culpa could not ask the question properly.
	Inconclusive Verdict = "inconclusive"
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
	Tree    string `json:"tree"`
	Outcome string `json:"outcome"`
	Millis  int64  `json:"ms"`
	// Signature is present only when this run failed *differently* from
	// Report.Signature. A failed run without one matched it; see compactRuns.
	Signature *signature.Signature `json:"signature,omitempty"`
}

// Report is culpa's complete output.
type Report struct {
	Verdict Verdict  `json:"verdict"`
	Command []string `json:"command"`

	// Signature is the failure being attributed, absent when nothing failed.
	Signature *signature.Signature `json:"signature,omitempty"`
	// NewFailures lists failures present now but not at HEAD. Populated only
	// for caused_by_change, and only when the framework was recognised.
	NewFailures []string `json:"new_failures,omitempty"`
	// AlsoFailingAtHead lists failures the change is not responsible for.
	AlsoFailingAtHead []string `json:"also_failing_at_head,omitempty"`

	Runs         []Run    `json:"runs"`
	BaselineSHA  string   `json:"baseline_sha,omitempty"`
	ChangedFiles []string `json:"changed_files,omitempty"`
	Linked       []string `json:"linked,omitempty"`

	// Reason explains an inconclusive verdict; Hint suggests a fix.
	Reason string   `json:"reason,omitempty"`
	Hint   string   `json:"hint,omitempty"`
	Notes  []string `json:"notes,omitempty"`
}

// Options configure a diagnosis.
type Options struct {
	Command []string
	Dir     string
	Timeout time.Duration
	// Runs is how many times the working tree is executed to prove the failure
	// is deterministic. 1 disables flake detection.
	Runs  int
	Links []string
	Regex *regexp.Regexp
	// OnRun is called as each run completes, for live progress.
	OnRun func(Run)
}

// Diagnose performs the diagnosis. It never returns an error: a question culpa
// cannot answer is reported as Inconclusive with a reason.
func Diagnose(ctx context.Context, opts Options) (rep Report) {
	rep = Report{Command: opts.Command}
	defer func() { rep.compactRuns() }()

	if opts.Runs < 1 {
		opts.Runs = 1
	}

	repoRoot, err := worktree.RepoRoot(ctx, opts.Dir)
	if err != nil {
		return inconclusive(rep, "culpa needs a git repository to compare against", err.Error())
	}
	sha, err := worktree.HeadSHA(ctx, repoRoot)
	if err != nil {
		return inconclusive(rep, "the repository has no commit to use as a baseline",
			"make an initial commit, then re-run")
	}
	rep.BaselineSHA = sha
	rep.ChangedFiles, _ = worktree.ChangedFiles(ctx, repoRoot)

	sigOpts := signature.Options{Regex: opts.Regex}

	// --- the working tree, first run -------------------------------------
	first := runner.Run(ctx, runner.Spec{Args: opts.Command, Dir: opts.Dir, Timeout: opts.Timeout})
	rep.record(&opts, TreeCurrent, first, sigOpts)

	if first.StartErr != nil {
		return inconclusive(rep, "the command could not be started: "+first.StartErr.Error(),
			"check the command name and that it runs from "+opts.Dir)
	}
	if first.TimedOut {
		return inconclusive(rep, "the command timed out in the working tree",
			"raise --timeout, or narrow the command to the failing test")
	}
	if first.Passed() {
		rep.Verdict = NotReproduced
		return rep
	}

	current := signature.Extract(first.Combined(), sigOpts)
	rep.Signature = &current

	// --- is the failure even deterministic? ------------------------------
	for i := 1; i < opts.Runs; i++ {
		r := runner.Run(ctx, runner.Spec{Args: opts.Command, Dir: opts.Dir, Timeout: opts.Timeout})
		rep.record(&opts, TreeCurrent, r, sigOpts)

		if !r.Usable() {
			return inconclusive(rep, "a repeat run of the working tree could not complete",
				"raise --timeout, or use --runs 1 to skip flake detection")
		}
		if r.Passed() {
			rep.Verdict = Flaky
			rep.Notes = append(rep.Notes,
				fmt.Sprintf("The working tree both passed and failed across %d runs; "+
					"attribution is meaningless until the test is stable.", i+1))
			return rep
		}
		if got := signature.Extract(r.Combined(), sigOpts); !sameFailure(current, got) {
			rep.Verdict = Flaky
			rep.Notes = append(rep.Notes,
				"The working tree failed differently across runs: "+
					current.Describe()+" then "+got.Describe()+".")
			return rep
		}
	}

	// Nothing uncommitted means the working tree *is* HEAD. Checking out a
	// baseline would run the identical code, so skip it.
	if len(rep.ChangedFiles) == 0 {
		rep.Verdict = PreExisting
		rep.Notes = append(rep.Notes, "There are no uncommitted changes, so this failure cannot be caused by one.")
		return rep
	}

	// --- HEAD, in an isolated checkout ------------------------------------
	wt, err := worktree.Create(ctx, repoRoot, opts.Links)
	if err != nil {
		return inconclusive(rep, "could not check out HEAD for comparison: "+err.Error(), "")
	}
	defer wt.Close()
	rep.Linked = wt.Linked()

	base := runner.Run(ctx, runner.Spec{Args: opts.Command, Dir: wt.Path, Timeout: opts.Timeout})
	rep.record(&opts, TreeBaseline, base, sigOpts)

	if base.StartErr != nil {
		return inconclusive(rep, "the command could not be started at HEAD: "+base.StartErr.Error(), linkHint(nil))
	}
	if base.TimedOut {
		return inconclusive(rep, "the command timed out at HEAD", "raise --timeout")
	}

	if base.Passed() {
		rep.Verdict = CausedByChange
		rep.NewFailures = current.Value
		return rep
	}

	baseline := signature.Extract(base.Combined(), sigOpts)

	// A baseline that fails only because the isolated checkout is missing
	// gitignored dependencies is not evidence about the code. Only treat it as
	// an environment problem if the working tree did *not* have the same
	// complaint — otherwise it is a genuine pre-existing failure.
	if missing := missingEnvironment(base.Combined()); missing != "" && missingEnvironment(first.Combined()) == "" {
		return inconclusive(rep,
			"HEAD could not run the suite in an isolated checkout ("+missing+")",
			linkHint(rep.Linked))
	}

	// --- a failing baseline exonerates the change, so verify it ----------
	//
	// Extra runs are spent here and not on a passing baseline on purpose. The
	// costly mistake is telling an agent "not your fault" when it is: it stops
	// looking. A flaky baseline is the only way that mistake happens, so the
	// check goes where the harm is.
	if current.ExplainedBy(baseline) {
		for i := 1; i < opts.Runs; i++ {
			r := runner.Run(ctx, runner.Spec{Args: opts.Command, Dir: wt.Path, Timeout: opts.Timeout})
			rep.record(&opts, TreeBaseline, r, sigOpts)
			if !r.Usable() {
				return inconclusive(rep, "a repeat run of HEAD could not complete", "raise --timeout")
			}
			if r.Passed() || !current.ExplainedBy(signature.Extract(r.Combined(), sigOpts)) {
				rep.Verdict = Flaky
				rep.Notes = append(rep.Notes,
					"HEAD failed inconsistently, so it cannot be used to exonerate the change.")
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
			"HEAD also fails, but differently ("+baseline.Describe()+"), so it does not explain this failure.")
	}
	return rep
}

func (r *Report) record(opts *Options, tree string, res runner.Result, sigOpts signature.Options) {
	run := Run{Tree: tree, Millis: res.Duration.Milliseconds()}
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

func inconclusive(rep Report, reason, hint string) Report {
	rep.Verdict = Inconclusive
	rep.Reason = reason
	rep.Hint = hint
	return rep
}

// environmentMarkers are the ways a project says "a dependency that git ignores
// is not here". They mean the isolated checkout is incomplete, not that HEAD is
// broken.
var environmentMarkers = []string{
	"Cannot find module",
	"MODULE_NOT_FOUND",
	"ModuleNotFoundError",
	"ImportError: ",
	"command not found",
	"executable file not found",
	"No such file or directory",
	"cannot find package",
	"could not determine kind of name for C",
	"virtualenv",
}

func missingEnvironment(output string) string {
	for _, m := range environmentMarkers {
		if strings.Contains(output, m) {
			return m
		}
	}
	return ""
}

func linkHint(linked []string) string {
	base := "the checkout has no gitignored dependencies; pass --link <dir> for what the suite needs (e.g. --link node_modules)"
	if len(linked) > 0 {
		return base + "; currently linking: " + strings.Join(linked, ", ")
	}
	return base
}
