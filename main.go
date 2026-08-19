// Command culpa answers whether a test failure was caused by your uncommitted
// changes.
//
//	culpa -- go test ./internal/api
//
// It runs the suite in the working tree, checks the failure is deterministic,
// then runs it again at a selected Git baseline in an isolated checkout and
// compares which failure each produced. The working tree is never modified.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/KazdelPotatoLover/culpa/internal/diagnose"
	"github.com/KazdelPotatoLover/culpa/internal/report"
)

const version = "0.3.0"

type stringList []string

func (s *stringList) String() string { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error {
	if v == "" {
		return errors.New("empty value")
	}
	*s = append(*s, v)
	return nil
}

func main() {
	fs := flag.NewFlagSet("culpa", flag.ExitOnError)
	fs.Usage = usage(fs)

	var (
		runs        = fs.Int("runs", 3, "run the working tree this many times to prove the failure is deterministic (1 disables flake detection)")
		base        = fs.String("base", "HEAD", "Git revision to use for the baseline checkout")
		workingDir  = fs.String("cwd", "", "working directory for both trees (relative to the current directory)")
		timeout     = fs.Duration("timeout", 10*time.Minute, "maximum duration of a single run")
		asJSON      = fs.Bool("json", false, "emit the report as JSON on stdout")
		quiet       = fs.Bool("quiet", false, "suppress per-run progress on stderr")
		logDir      = fs.String("log-dir", "", "parent directory for retained stdout/stderr logs")
		noKeepLogs  = fs.Bool("no-keep-logs", false, "do not retain stdout/stderr logs for non-passing verdicts")
		sigRegex    = fs.String("signature-regex", "", "identify the failure with this regexp instead of detecting the test framework")
		noDefaults  = fs.Bool("no-default-links", false, "do not link the built-in allowlist of gitignored paths")
		showVersion = fs.Bool("version", false, "print version and exit")
		links       stringList
	)
	fs.Var(&links, "link", "gitignored path to symlink into the baseline checkout (repeatable)")

	_ = fs.Parse(os.Args[1:])

	if *showVersion {
		fmt.Println("culpa", version)
		return
	}

	command := fs.Args()
	if len(command) == 0 {
		fs.Usage()
		os.Exit(64) // EX_USAGE
	}
	if *noKeepLogs && *logDir != "" {
		fmt.Fprintln(os.Stderr, "culpa: --log-dir and --no-keep-logs cannot be used together")
		os.Exit(64)
	}

	var re *regexp.Regexp
	if *sigRegex != "" {
		var err error
		re, err = regexp.Compile(*sigRegex)
		if err != nil {
			fmt.Fprintf(os.Stderr, "culpa: invalid --signature-regex: %v\n", err)
			os.Exit(64)
		}
	}

	cwd, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(os.Stderr, "culpa: %v\n", err)
		os.Exit(report.ExitInconclusive)
	}
	runDir := cwd
	if *workingDir != "" {
		runDir = *workingDir
		if !filepath.IsAbs(runDir) {
			runDir = filepath.Join(cwd, runDir)
		}
		runDir, err = filepath.Abs(runDir)
		if err != nil {
			fmt.Fprintf(os.Stderr, "culpa: resolve --cwd: %v\n", err)
			os.Exit(report.ExitInconclusive)
		}
	}

	// A cancelled context unwinds through diagnose, which lets its deferred
	// worktree cleanup run. Exiting straight from the handler would leave a
	// stale checkout and a live symlink behind.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	opts := diagnose.Options{
		Command:      command,
		Dir:          runDir,
		Base:         *base,
		Timeout:      *timeout,
		Runs:         *runs,
		Links:        links,
		DefaultLinks: !*noDefaults,
		Regex:        re,
		KeepLogs:     !*noKeepLogs,
		LogDir:       *logDir,
	}
	if !*quiet {
		fmt.Fprintf(os.Stderr, "culpa: %s\n", strings.Join(command, " "))
		opts.OnRun = func(r diagnose.Run) {
			fmt.Fprintln(os.Stderr, report.RunLine(r))
		}
	}

	rep := diagnose.Diagnose(ctx, opts)

	if *asJSON {
		if err := report.JSON(os.Stdout, rep); err != nil {
			fmt.Fprintf(os.Stderr, "culpa: %v\n", err)
			os.Exit(report.ExitInconclusive)
		}
	} else {
		report.Human(os.Stdout, rep)
	}
	os.Exit(report.ExitCode(rep))
}

func usage(fs *flag.FlagSet) func() {
	return func() {
		w := fs.Output()
		fmt.Fprint(w, `culpa - did your uncommitted changes cause this test failure?

Usage:
  culpa [flags] -- <test command>

Examples:
  culpa -- go test ./internal/api
  culpa --base HEAD^ -- go test ./internal/api
  culpa --cwd ui -- pnpm test
  culpa --json -- pytest tests/test_user.py
  culpa --log-dir /tmp/culpa-logs -- pytest tests/test_user.py
  culpa --runs 1 -- cargo test          # skip flake detection on a slow suite

Verdicts and exit codes:
  0  not_reproduced     the command passes; there is nothing to attribute
  1  caused_by_change   it fails now and not the same way at the baseline
  2  pre_existing       the baseline fails the same way; not your change
  3  flaky              the same tree gave different outcomes
  4  inconclusive       the question could not be asked; see the hint

culpa runs the command in your working directory and, for the baseline, in the
same repository-relative directory of a temporary checkout. Your working tree
is never modified.

Flags:
`)
		fs.PrintDefaults()
	}
}
