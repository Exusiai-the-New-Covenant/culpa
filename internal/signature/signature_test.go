package signature

import (
	"regexp"
	"strings"
	"testing"
)

const goTestFailure = `
=== RUN   TestUserCreate
    user_test.go:42: expected 200, got 500
--- FAIL: TestUserCreate (0.00s)
=== RUN   TestUserList
--- PASS: TestUserList (0.00s)
FAIL
FAIL	github.com/foo/bar/internal/api	0.012s
FAIL
`

const goBuildFailure = `
# github.com/foo/bar/internal/api
internal/api/user.go:12:6: undefined: newHelper
FAIL	github.com/foo/bar/internal/api [build failed]
`

const goSubtestFailure = `
--- FAIL: TestParse (0.00s)
    --- FAIL: TestParse/empty_input (0.00s)
        parse_test.go:15: unexpected error
FAIL
`

const pytestFailure = `
=================================== FAILURES ===================================
_________________________________ test_create __________________________________

    def test_create():
>       assert resp.status == 200
E       assert 500 == 200

tests/test_user.py:18: AssertionError
=========================== short test summary info ============================
FAILED tests/test_user.py::test_create - assert 500 == 200
========================= 1 failed, 3 passed in 0.12s ==========================
`

const cargoFailure = `
running 2 tests
test tests::ok ... ok
test tests::broken ... FAILED

failures:

---- tests::broken stdout ----
thread 'tests::broken' panicked at src/lib.rs:12:9:
assertion ` + "`left == right`" + ` failed

failures:
    tests::broken

test result: FAILED. 1 passed; 1 failed; 0 ignored; 0 measured
`

const jestFailure = `
 FAIL  src/user.test.js
  ✕ creates a user (3 ms)
  ✓ lists users (1 ms)

  ● creates a user

    expect(received).toBe(expected)

      12 |   const u = create();
`

func TestExtractRecognisesFrameworks(t *testing.T) {
	cases := []struct {
		name      string
		output    string
		framework string
		want      []string
	}{
		{"go test", goTestFailure, "go test", []string{"TestUserCreate"}},
		{"go subtests", goSubtestFailure, "go test", []string{"TestParse", "TestParse/empty_input"}},
		{"pytest", pytestFailure, "pytest", []string{"tests/test_user.py::test_create"}},
		{"cargo", cargoFailure, "cargo test", []string{"tests::broken"}},
		{"jest", jestFailure, "jest", []string{"creates a user"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Extract(tc.output, Options{})
			if got.Kind != KindTestNames {
				t.Fatalf("kind = %q, want test_names (value %v)", got.Kind, got.Value)
			}
			if got.Framework != tc.framework {
				t.Errorf("framework = %q, want %q", got.Framework, tc.framework)
			}
			if strings.Join(got.Value, "|") != strings.Join(tc.want, "|") {
				t.Errorf("value = %v, want %v", got.Value, tc.want)
			}
		})
	}
}

// The case the whole package exists for: HEAD fails to build because a new file
// is missing, while the current tree fails an assertion. Both exit non-zero;
// they are not the same failure, and treating them as one would report a bug
// the agent just wrote as pre-existing.
func TestBuildFailureDoesNotExplainTestFailure(t *testing.T) {
	current := Extract(goTestFailure, Options{})
	baseline := Extract(goBuildFailure, Options{})

	if baseline.Kind == KindTestNames {
		t.Fatalf("build failure should not yield test names, got %v", baseline.Value)
	}
	if current.ExplainedBy(baseline) {
		t.Error("an assertion failure must not be explained by a build failure")
	}
	if got := current.New(baseline); len(got) != 1 || got[0] != "TestUserCreate" {
		t.Errorf("New() = %v, want [TestUserCreate]", got)
	}
}

func TestExplainedByUsesSubsetNotEquality(t *testing.T) {
	// The agent asks about TestA. At HEAD both TestA and TestB were already
	// failing. TestA is pre-existing even though the sets differ.
	current := Signature{Kind: KindTestNames, Value: []string{"TestA"}}
	baseline := Signature{Kind: KindTestNames, Value: []string{"TestA", "TestB"}}

	if !current.ExplainedBy(baseline) {
		t.Error("a failure also present at HEAD should be explained by it")
	}
	if got := current.New(baseline); len(got) != 0 {
		t.Errorf("nothing should be new, got %v", got)
	}

	// One new failure among pre-existing ones is still the agent's doing.
	current = Signature{Kind: KindTestNames, Value: []string{"TestA", "TestC"}}
	if current.ExplainedBy(baseline) {
		t.Error("a new failure must not be explained away by pre-existing ones")
	}
	if got := current.New(baseline); len(got) != 1 || got[0] != "TestC" {
		t.Errorf("New() = %v, want [TestC]", got)
	}
}

func TestEmptySignatureExplainsNothing(t *testing.T) {
	empty := Signature{Kind: KindTestNames}
	if empty.ExplainedBy(Signature{Kind: KindTestNames, Value: []string{"TestA"}}) {
		t.Error("an empty signature must never count as explained")
	}
}

func TestHashIgnoresVolatileDetail(t *testing.T) {
	a := `
panic: runtime error at 0x00c000180000
	/home/alice/project/internal/api/user.go:42:6: boom
	elapsed 1.234ms
	goroutine 17 [running]
`
	// Same failure, different machine, different line, different timing.
	b := `
panic: runtime error at 0x00c0009f1234
	/home/bob/project/internal/api/user.go:57:6: boom
	elapsed 9.9s
	goroutine 4 [running]
`
	if hashOutput(a) != hashOutput(b) {
		t.Error("addresses, paths, line numbers and durations should not change the digest")
	}

	c := strings.Replace(a, "boom", "different failure", 1)
	if hashOutput(a) == hashOutput(c) {
		t.Error("a different message must produce a different digest")
	}
}

func TestStripsANSIBeforeMatching(t *testing.T) {
	coloured := "\x1b[31m--- FAIL: TestColoured (0.00s)\x1b[0m\nFAIL\n"
	got := Extract(coloured, Options{})
	if got.Kind != KindTestNames || len(got.Value) != 1 || got.Value[0] != "TestColoured" {
		t.Errorf("colour codes broke extraction: %+v", got)
	}
}

func TestRegexOverrideWins(t *testing.T) {
	opts := Options{Regex: regexp.MustCompile(`(?m)^BOOM: (\w+)$`)}
	got := Extract("--- FAIL: TestIgnored (0.0s)\nBOOM: widget\n", opts)
	if got.Kind != KindRegex {
		t.Fatalf("kind = %q, want regex", got.Kind)
	}
	if len(got.Value) != 1 || got.Value[0] != "widget" {
		t.Errorf("value = %v, want [widget]", got.Value)
	}
}

// A --signature-regex that matches nothing must not silently match everything.
func TestRegexOverrideWithNoMatchFallsBackToHash(t *testing.T) {
	opts := Options{Regex: regexp.MustCompile(`^NEVER$`)}
	got := Extract(goTestFailure, Options{Regex: opts.Regex})
	if got.Kind != KindOutputHash {
		t.Fatalf("kind = %q, want output_hash", got.Kind)
	}
	other := Extract(goBuildFailure, Options{Regex: opts.Regex})
	if got.ExplainedBy(other) {
		t.Error("different outputs must not match just because the regex missed")
	}
}

func TestPytestIgnoresPlainErrorLogLines(t *testing.T) {
	out := `
ERROR    root:app.py:31 database connection lost
=========================== short test summary info ============================
FAILED tests/test_db.py::test_connect - ConnectionError
`
	got := Extract(out, Options{})
	if len(got.Value) != 1 || got.Value[0] != "tests/test_db.py::test_connect" {
		t.Errorf("value = %v, want just the FAILED line", got.Value)
	}
}

func TestJestIgnoresConsoleBullets(t *testing.T) {
	out := `
  ● Console

    console.log
      hello

  ● renders correctly

    expect(received).toBe(expected)
`
	got := Extract(out, Options{})
	if len(got.Value) != 1 || got.Value[0] != "renders correctly" {
		t.Errorf("value = %v, want [renders correctly]", got.Value)
	}
}
