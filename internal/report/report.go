// Package report renders a diagnosis for humans and for machines.
//
// The JSON form is the contract an agent reads, so it stays flat, small, and
// free of anything that varies between runs on identical input.
package report

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/KazdelPotatoLover/culpa/internal/diagnose"
)

// Exit codes encode the verdict so a shell caller can branch without parsing.
const (
	ExitNotReproduced  = 0
	ExitCausedByChange = 1
	ExitPreExisting    = 2
	ExitFlaky          = 3
	ExitInconclusive   = 4
)

// ExitCode maps a verdict to a process exit status.
func ExitCode(rep diagnose.Report) int {
	switch rep.Verdict {
	case diagnose.NotReproduced:
		return ExitNotReproduced
	case diagnose.CausedByChange:
		return ExitCausedByChange
	case diagnose.PreExisting:
		return ExitPreExisting
	case diagnose.Flaky:
		return ExitFlaky
	default:
		return ExitInconclusive
	}
}

// RunLine formats one completed run for live progress.
func RunLine(run diagnose.Run) string {
	tree := run.Tree
	if tree == diagnose.TreeBaseline {
		tree = "baseline"
	}
	tree = fmt.Sprintf("%s#%d", tree, run.Attempt)
	detail := ""
	if run.Signature != nil {
		detail = truncate(run.Signature.Describe(), 60)
	}
	return fmt.Sprintf("  %-12s %-8s exit=%-3d %6s  %s",
		tree, strings.ToUpper(run.Outcome), run.ExitCode, formatMillis(run.Millis), detail)
}

// JSON writes the machine-readable form.
func JSON(w io.Writer, rep diagnose.Report) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(rep)
}

// Human writes the verdict block that follows the progress lines.
func Human(w io.Writer, rep diagnose.Report) {
	fmt.Fprintln(w)
	fmt.Fprintln(w, headline(rep.Verdict))
	fmt.Fprintln(w)
	for _, line := range body(rep) {
		fmt.Fprintln(w, "  "+line)
	}
	for _, note := range rep.Notes {
		fmt.Fprintln(w, "  "+note)
	}
	fmt.Fprintln(w)
}

func headline(v diagnose.Verdict) string {
	switch v {
	case diagnose.NotReproduced:
		return "NOT REPRODUCED"
	case diagnose.Flaky:
		return "FLAKY"
	case diagnose.PreExisting:
		return "PRE-EXISTING"
	case diagnose.CausedByChange:
		return "CAUSED BY YOUR CHANGE"
	default:
		return "INCONCLUSIVE"
	}
}

func body(rep diagnose.Report) []string {
	var lines []string

	switch rep.Verdict {
	case diagnose.NotReproduced:
		lines = append(lines, "The command passes in your working tree. There is no failure to attribute.")

	case diagnose.Flaky:
		lines = append(lines, "The same tree produced different outcomes across runs.")
		lines = append(lines, "culpa stops here: attributing an unstable failure would be guesswork.")

	case diagnose.PreExisting:
		if rep.Signature != nil {
			lines = append(lines, fmt.Sprintf("%s already fails at %s.",
				rep.Signature.Describe(), baselineLabel(rep)))
		}
		// With no source difference there is no change to exonerate, and the
		// note already says so.
		if len(rep.ChangedFiles) > 0 {
			lines = append(lines, "Your changes relative to the baseline did not cause this.")
		}

	case diagnose.CausedByChange:
		if len(rep.NewFailures) > 0 {
			lines = append(lines, fmt.Sprintf("%s fails in your working tree and not at %s.",
				strings.Join(rep.NewFailures, ", "), baselineLabel(rep)))
		} else if rep.Signature != nil {
			lines = append(lines, fmt.Sprintf("%s fails in your working tree and not at %s.",
				rep.Signature.Describe(), baselineLabel(rep)))
		}
		if len(rep.AlsoFailingAtHead) > 0 {
			lines = append(lines, "Already failing at the baseline, not yours: "+strings.Join(rep.AlsoFailingAtHead, ", "))
		}
		lines = append(lines, changedSummary(rep))
		lines = append(lines, "culpa does not narrow further than the change as a whole.")

	case diagnose.Inconclusive:
		if rep.Stage != "" {
			lines = append(lines, "Failed stage: "+rep.Stage)
		}
		if rep.Reason != "" {
			lines = append(lines, rep.Reason+".")
		}
		if rep.Environment != nil {
			detail := "Environment: " + rep.Environment.Kind
			if rep.Environment.Tree != "" {
				detail += " at " + rep.Environment.Tree
				if rep.Environment.Attempt > 0 {
					detail += fmt.Sprintf(" run %d", rep.Environment.Attempt)
				}
			}
			if rep.Environment.Marker != "" {
				detail += " (" + truncate(rep.Environment.Marker, 100) + ")"
			}
			lines = append(lines, detail)
		}
		if rep.Hint != "" {
			lines = append(lines, "Hint: "+rep.Hint)
		}
	}

	if len(rep.Linked) > 0 && rep.Verdict != diagnose.NotReproduced {
		lines = append(lines, "Linked into the baseline checkout: "+strings.Join(rep.Linked, ", "))
	}
	if rep.LogDir != "" {
		lines = append(lines, "Raw logs: "+rep.LogDir)
	}
	return lines
}

func changedSummary(rep diagnose.Report) string {
	files := rep.ChangedFiles
	customBase := rep.BaselineRef != "" && rep.BaselineRef != "HEAD"
	switch n := len(files); {
	case n == 0:
		return "No files differ from the baseline."
	case n <= 4:
		if customBase {
			return fmt.Sprintf("%d file(s) changed relative to %s: %s", n, rep.BaselineRef, strings.Join(files, ", "))
		}
		return fmt.Sprintf("%d uncommitted file(s): %s", n, strings.Join(files, ", "))
	default:
		if customBase {
			return fmt.Sprintf("%d files changed relative to %s, including %s", n, rep.BaselineRef, strings.Join(files[:3], ", "))
		}
		return fmt.Sprintf("%d uncommitted files, including %s", n, strings.Join(files[:3], ", "))
	}
}

func baselineLabel(rep diagnose.Report) string {
	ref := rep.BaselineRef
	if ref == "" {
		ref = "HEAD"
	}
	if sha := shortSHA(rep.BaselineSHA); sha != "" {
		return fmt.Sprintf("%s (%s)", ref, sha)
	}
	return ref
}

func shortSHA(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

func formatMillis(ms int64) string {
	if ms < 1000 {
		return fmt.Sprintf("%dms", ms)
	}
	return fmt.Sprintf("%.1fs", float64(ms)/1000)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n-1] + "…"
}
