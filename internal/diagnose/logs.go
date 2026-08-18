package diagnose

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

type logSession struct {
	enabled bool
	parent  string
	dir     string
	errors  []string
}

type runLog struct {
	stdout     *os.File
	stderr     *os.File
	stdoutName string
	stderrName string
	stdoutSink *logSink
	stderrSink *logSink
}

type logSink struct {
	w   io.Writer
	err error
}

func (w *logSink) Write(p []byte) (int, error) {
	if w.err == nil {
		if _, err := w.w.Write(p); err != nil {
			w.err = err
		}
	}
	return len(p), nil
}

func newLogSession(enabled bool, parent string) *logSession {
	return &logSession{enabled: enabled, parent: parent}
}

func (s *logSession) open(tree string, attempt int) *runLog {
	if !s.enabled {
		return nil
	}
	if err := s.ensureDir(); err != nil {
		s.errors = append(s.errors, err.Error())
		s.enabled = false
		return nil
	}

	prefix := fmt.Sprintf("%s-%d", tree, attempt)
	stdoutName := prefix + ".stdout.log"
	stderrName := prefix + ".stderr.log"
	stdout, err := openPrivate(filepath.Join(s.dir, stdoutName))
	if err != nil {
		s.errors = append(s.errors, "create stdout log: "+err.Error())
		return nil
	}
	stderr, err := openPrivate(filepath.Join(s.dir, stderrName))
	if err != nil {
		_ = stdout.Close()
		_ = os.Remove(filepath.Join(s.dir, stdoutName))
		s.errors = append(s.errors, "create stderr log: "+err.Error())
		return nil
	}

	return &runLog{
		stdout: stdout, stderr: stderr,
		stdoutName: stdoutName, stderrName: stderrName,
		stdoutSink: &logSink{w: stdout}, stderrSink: &logSink{w: stderr},
	}
}

func (s *logSession) ensureDir() error {
	if s.dir != "" {
		return nil
	}
	parent := s.parent
	if parent != "" {
		absolute, err := filepath.Abs(parent)
		if err != nil {
			return fmt.Errorf("resolve log parent: %w", err)
		}
		parent = absolute
		if err := os.MkdirAll(parent, 0o700); err != nil {
			return fmt.Errorf("create log parent: %w", err)
		}
	}
	dir, err := os.MkdirTemp(parent, "culpa-logs-")
	if err != nil {
		return fmt.Errorf("create log directory: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		_ = os.RemoveAll(dir)
		return fmt.Errorf("secure log directory: %w", err)
	}
	s.dir = dir
	return nil
}

func openPrivate(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
}

func (r *runLog) writers() (io.Writer, io.Writer) {
	if r == nil {
		return nil, nil
	}
	return r.stdoutSink, r.stderrSink
}

func (r *runLog) close() []string {
	if r == nil {
		return nil
	}
	var errs []string
	if err := r.stdout.Close(); err != nil {
		errs = append(errs, "close stdout log: "+err.Error())
	}
	if err := r.stderr.Close(); err != nil {
		errs = append(errs, "close stderr log: "+err.Error())
	}
	if r.stdoutSink.err != nil {
		errs = append(errs, "write stdout log: "+r.stdoutSink.err.Error())
	}
	if r.stderrSink.err != nil {
		errs = append(errs, "write stderr log: "+r.stderrSink.err.Error())
	}
	return errs
}

func (s *logSession) finish(rep *Report) {
	if s.dir != "" && rep.Verdict == NotReproduced {
		if err := os.RemoveAll(s.dir); err != nil {
			s.errors = append(s.errors, "remove passing-run logs: "+err.Error())
		} else {
			for i := range rep.Runs {
				rep.Runs[i].StdoutLog = ""
				rep.Runs[i].StderrLog = ""
			}
			s.dir = ""
		}
	}
	if s.dir != "" {
		rep.LogDir = s.dir
	}
	if len(s.errors) > 0 {
		rep.Notes = append(rep.Notes, "Log capture warning: "+strings.Join(s.errors, "; "))
	}
}
