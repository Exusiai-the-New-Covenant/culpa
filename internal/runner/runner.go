// Package runner executes a test command and captures its outcome.
//
// It exists so the rest of culpa can treat "run the suite" as a pure function
// from (command, directory) to (exit code, output, duration). Two details make
// that harder than exec.Command: test runners spawn children that outlive a
// naive kill, and a runaway suite can emit gigabytes of output.
package runner

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os/exec"
	"time"
)

// Result is the outcome of a single command execution.
type Result struct {
	ExitCode int
	Stdout   string
	Stderr   string
	Duration time.Duration
	TimedOut bool

	// StartErr is set when the command could not be started at all (binary not
	// found, directory missing). It is distinct from a non-zero exit: a suite
	// that fails to launch tells us nothing about the code under test.
	StartErr error
}

// Passed reports whether the command completed successfully.
func (r Result) Passed() bool {
	return r.StartErr == nil && !r.TimedOut && r.ExitCode == 0
}

// Usable reports whether the result says anything about the code under test.
// A command that never started, or that we killed, is not evidence.
func (r Result) Usable() bool {
	return r.StartErr == nil && !r.TimedOut
}

// Combined returns stdout and stderr concatenated. Test frameworks disagree
// about which stream failures land on, so signature extraction reads both.
func (r Result) Combined() string {
	if r.Stdout == "" {
		return r.Stderr
	}
	if r.Stderr == "" {
		return r.Stdout
	}
	return r.Stdout + "\n" + r.Stderr
}

// Spec describes one execution.
type Spec struct {
	Args    []string // command and arguments; Args[0] is the binary
	Dir     string   // working directory
	Timeout time.Duration
	Env     []string // nil inherits the parent environment
	Stdout  io.Writer
	Stderr  io.Writer
}

// maxCapture bounds how much of each stream we keep in memory. Output beyond
// this is elided from the middle, preserving the head (which carries build
// errors) and the tail (which carries the failure summary).
const maxCapture = 8 << 20

// Run executes the command described by spec. It never returns an error:
// every failure mode is represented in the Result so callers can distinguish
// "the suite failed" from "we could not ask the question".
func Run(ctx context.Context, spec Spec) Result {
	if len(spec.Args) == 0 {
		return Result{StartErr: errors.New("no command given")}
	}

	runCtx := ctx
	var cancel context.CancelFunc
	if spec.Timeout > 0 {
		runCtx, cancel = context.WithTimeout(ctx, spec.Timeout)
		defer cancel()
	}

	cmd := exec.CommandContext(runCtx, spec.Args[0], spec.Args[1:]...)
	cmd.Dir = spec.Dir
	cmd.Env = spec.Env

	var stdout, stderr limitedBuffer
	stdout.limit = maxCapture
	stderr.limit = maxCapture
	cmd.Stdout = captureWriter{capture: &stdout, mirror: spec.Stdout}
	cmd.Stderr = captureWriter{capture: &stderr, mirror: spec.Stderr}

	// Put the child in its own process group so a timeout kills the whole tree.
	// `go test` and `pytest` both spawn helpers that survive a bare SIGKILL to
	// the direct child and would otherwise hold the pipes open forever.
	setProcessGroup(cmd)
	cmd.Cancel = func() error { return killProcessGroup(cmd) }
	cmd.WaitDelay = 5 * time.Second

	start := time.Now()
	err := cmd.Run()
	elapsed := time.Since(start)

	res := Result{
		Stdout:   stdout.String(),
		Stderr:   stderr.String(),
		Duration: elapsed,
	}

	switch {
	case err == nil:
		res.ExitCode = 0
	case errors.Is(runCtx.Err(), context.DeadlineExceeded):
		res.TimedOut = true
		res.ExitCode = -1
	case errors.Is(runCtx.Err(), context.Canceled):
		res.TimedOut = true
		res.ExitCode = -1
	default:
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			res.ExitCode = ee.ExitCode()
		} else {
			// Could not start: binary missing, dir gone, permission denied.
			res.StartErr = err
			res.ExitCode = -1
		}
	}
	return res
}

type captureWriter struct {
	capture io.Writer
	mirror  io.Writer
}

func (w captureWriter) Write(p []byte) (int, error) {
	if _, err := w.capture.Write(p); err != nil {
		return 0, err
	}
	if w.mirror != nil {
		_, _ = w.mirror.Write(p)
	}
	return len(p), nil
}

// limitedBuffer keeps the first and last halves of a stream, eliding the
// middle. Truncating only the tail would drop the failure summary; truncating
// only the head would drop compiler errors.
type limitedBuffer struct {
	limit   int
	head    bytes.Buffer
	tail    []byte
	elided  int
	tailCap int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if b.tailCap == 0 {
		b.tailCap = b.limit / 2
	}
	for len(p) > 0 {
		if b.head.Len() < b.limit-b.tailCap {
			room := (b.limit - b.tailCap) - b.head.Len()
			if room > len(p) {
				room = len(p)
			}
			b.head.Write(p[:room])
			p = p[room:]
			continue
		}
		// Head is full: append to a ring holding the most recent bytes.
		b.tail = append(b.tail, p...)
		if over := len(b.tail) - b.tailCap; over > 0 {
			b.tail = b.tail[over:]
			b.elided += over
		}
		break
	}
	return n, nil
}

func (b *limitedBuffer) String() string {
	if len(b.tail) == 0 {
		return b.head.String()
	}
	var sb bytes.Buffer
	sb.Write(b.head.Bytes())
	if b.elided > 0 {
		sb.WriteString("\n... [culpa: elided ")
		sb.WriteString(itoa(b.elided))
		sb.WriteString(" bytes] ...\n")
	}
	sb.Write(b.tail)
	return sb.String()
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
