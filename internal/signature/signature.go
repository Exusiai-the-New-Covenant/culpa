// Package signature identifies *which* failure a command produced, so culpa can
// tell "the baseline fails too" apart from "the baseline fails for an unrelated
// reason".
//
// This distinction is the reason culpa is a program rather than three lines of
// shell. `git stash && go test` tells you the baseline also exits non-zero; it
// does not tell you the baseline exits non-zero because a file you have not
// committed yet is missing, which would make "pre-existing" a silent lie.
//
// Everything here is a pure function over captured output. No IO, no git.
package signature

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"sort"
	"strings"
)

// Kind describes how a signature was derived. Two signatures of different kinds
// never match: a compile error and a failing assertion are not the same event,
// however similar their exit codes look.
type Kind string

const (
	// KindTestNames is the strong form: we recognised the framework and know
	// exactly which tests failed.
	KindTestNames Kind = "test_names"
	// KindRegex comes from a user-supplied --signature-regex.
	KindRegex Kind = "regex"
	// KindOutputHash is the fallback: a hash of normalised output.
	KindOutputHash Kind = "output_hash"
)

// Signature is a comparable description of one failure.
type Signature struct {
	Kind Kind `json:"kind"`
	// Value holds failing test names for KindTestNames and KindRegex, or a
	// single hex digest for KindOutputHash.
	Value []string `json:"value"`
	// Framework names the matcher that recognised the output, when one did.
	Framework string `json:"framework,omitempty"`
}

// ExplainedBy reports whether every failure in s also occurred in baseline.
//
// Subset rather than equality is deliberate. If the current tree fails
// {TestA} and HEAD fails {TestA, TestB}, the failure the agent is asking about
// already existed, so the answer is "pre-existing" even though the sets differ.
// Requiring equality would report that as a new failure and send the agent
// hunting for a bug it did not write.
func (s Signature) ExplainedBy(baseline Signature) bool {
	if s.Kind != baseline.Kind {
		return false
	}
	if len(s.Value) == 0 {
		return false
	}
	have := make(map[string]bool, len(baseline.Value))
	for _, v := range baseline.Value {
		have[v] = true
	}
	for _, v := range s.Value {
		if !have[v] {
			return false
		}
	}
	return true
}

// New returns the failures in s that did not occur in baseline. For hash
// signatures this is all-or-nothing, which is the best the fallback can do.
func (s Signature) New(baseline Signature) []string {
	if s.Kind != baseline.Kind {
		return append([]string(nil), s.Value...)
	}
	had := make(map[string]bool, len(baseline.Value))
	for _, v := range baseline.Value {
		had[v] = true
	}
	var out []string
	for _, v := range s.Value {
		if !had[v] {
			out = append(out, v)
		}
	}
	return out
}

// Describe renders the signature for humans.
func (s Signature) Describe() string {
	switch s.Kind {
	case KindTestNames:
		return strings.Join(s.Value, ", ")
	case KindRegex:
		return strings.Join(s.Value, ", ")
	default:
		if len(s.Value) == 1 {
			return "output digest " + s.Value[0][:min(8, len(s.Value[0]))]
		}
		return "unrecognised output"
	}
}

// Options tunes extraction.
type Options struct {
	// Regex, when set, replaces framework detection entirely. Each match
	// contributes its first capture group, or the whole match if there is none.
	Regex *regexp.Regexp
}

// Extract derives a signature from a failing command's combined output.
func Extract(output string, opts Options) Signature {
	output = stripANSI(output)

	if opts.Regex != nil {
		if names := matchAll(opts.Regex, output); len(names) > 0 {
			return Signature{Kind: KindRegex, Value: names}
		}
		// An explicit regex means "this is how you identify my failure", so
		// framework detection must not creep back in and answer a different
		// question. A regex that matches nothing is itself information: this
		// run did not produce that failure. Digest the output so the run still
		// compares against others instead of matching everything.
		return Signature{Kind: KindOutputHash, Value: []string{hashOutput(output)}}
	}

	for _, m := range matchers {
		if names := m.extract(output); len(names) > 0 {
			return Signature{Kind: KindTestNames, Value: names, Framework: m.name}
		}
	}

	return Signature{Kind: KindOutputHash, Value: []string{hashOutput(output)}}
}

type matcher struct {
	name    string
	extract func(string) []string
}

var (
	// `--- FAIL: TestName (0.00s)`, indented for subtests.
	reGoTest = regexp.MustCompile(`(?m)^\s*--- FAIL: (\S+)`)
	// `---- tests::name stdout ----` precedes each failing Rust test's output.
	reCargoTest = regexp.MustCompile(`(?m)^---- (\S+) stdout ----`)
	// pytest's short summary: `FAILED tests/test_x.py::test_y - AssertionError`
	rePytest = regexp.MustCompile(`(?m)^(?:FAILED|ERROR)\s+(\S+)`)
	// jest/vitest mark failing tests with U+2715.
	reJestTick = regexp.MustCompile(`(?m)^\s*✕\s+(.+?)\s*(?:\(\d+\s*m?s\))?$`)
	// jest's failure blocks: `● Suite › test name`
	reJestBullet = regexp.MustCompile(`(?m)^\s*●\s+(.+?)\s*$`)

	reANSI = regexp.MustCompile(`\x1b\[[0-9;?]*[a-zA-Z]`)
)

// jest reuses ● for section headers that are not test failures.
var jestNonTest = []string{
	"Console", "Validation Error", "Deprecation Warning",
	"Test suite failed to run", "Cannot find module",
}

var matchers = []matcher{
	{"go test", func(s string) []string { return matchAll(reGoTest, s) }},
	{"cargo test", func(s string) []string { return matchAll(reCargoTest, s) }},
	{"pytest", func(s string) []string {
		var out []string
		for _, name := range matchAll(rePytest, s) {
			// Guard against ordinary log lines beginning with ERROR.
			if strings.Contains(name, "::") || strings.HasSuffix(name, ".py") {
				out = append(out, name)
			}
		}
		return dedupe(out)
	}},
	{"jest", func(s string) []string {
		if names := matchAll(reJestTick, s); len(names) > 0 {
			return names
		}
		var out []string
		for _, name := range matchAll(reJestBullet, s) {
			if !hasAnyPrefix(name, jestNonTest) {
				out = append(out, name)
			}
		}
		return dedupe(out)
	}},
}

func matchAll(re *regexp.Regexp, s string) []string {
	var out []string
	for _, m := range re.FindAllStringSubmatch(s, -1) {
		v := m[0]
		if len(m) > 1 {
			v = m[1]
		}
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return dedupe(out)
}

func dedupe(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(in))
	out := in[:0:0]
	for _, v := range in {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	sort.Strings(out)
	return out
}

func hasAnyPrefix(s string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

// hashTailLines bounds how much output the fallback digest considers. Long
// suites put the summary at the end; short failures fit entirely.
const hashTailLines = 50

var noise = []*regexp.Regexp{
	regexp.MustCompile(`0x[0-9a-fA-F]+`),                                           // pointers
	regexp.MustCompile(`\b[0-9a-fA-F]{8}-(?:[0-9a-fA-F]{4}-){3}[0-9a-fA-F]{12}\b`), // uuids
	regexp.MustCompile(`\b\d+(?:\.\d+)?(?:ns|µs|us|ms|s)\b`),                       // durations
	regexp.MustCompile(`/tmp/[^\s:"')]+`),                                          // temp paths
	regexp.MustCompile(`/(?:home|Users)/[^/\s:"')]+`),                              // home dirs
	regexp.MustCompile(`goroutine \d+`),
	regexp.MustCompile(`:\d+:\d+`),                                    // file:line:col
	regexp.MustCompile(`:\d+\b`),                                      // file:line
	regexp.MustCompile(`\b\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}\S*`), // timestamps
}

// hashOutput digests the tail of the output with volatile detail removed.
//
// Line numbers are stripped on purpose. Inserting a line above an error shifts
// every position below it, and a failure that moved is still the same failure —
// the message is the signal, the coordinates are not.
func hashOutput(output string) string {
	var kept []string
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		for _, re := range noise {
			line = re.ReplaceAllString(line, "?")
		}
		kept = append(kept, line)
	}
	if len(kept) > hashTailLines {
		kept = kept[len(kept)-hashTailLines:]
	}
	sum := sha256.Sum256([]byte(strings.Join(kept, "\n")))
	return hex.EncodeToString(sum[:])
}

func stripANSI(s string) string { return reANSI.ReplaceAllString(s, "") }
