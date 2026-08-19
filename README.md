# culpa

**English** · [简体中文](README.zh-CN.md)

**Did my changes since a Git baseline cause this test failure?**

```
culpa -- go test ./internal/api
```

The default baseline is `HEAD`, so the usual question remains “did my
uncommitted changes cause this?”. Use `--base HEAD^` after committing to compare
the current tree with its parent.

One command, one deterministic verdict, encoded in the exit code. No MCP server,
no LLM, no config file, no dependencies. Your working tree is never modified.

> *culpa*, from Roman law: fault without intent — as distinct from *dolus*,
> which is deliberate. Breaking a test you did not mean to break is precisely
> culpa. The tool tells you whether this one is yours.

## Install

```sh
go install github.com/KazdelPotatoLover/culpa@latest
```

Or build from a checkout:

```sh
go build -o culpa .
```

Go 1.21+. No third-party dependencies.

## Usage for agents

When a test fails, run culpa before attempting any fix:

```sh
culpa -- <your test command>
```

Then branch on the exit code:

```sh
culpa -- go test ./...
case $? in
  0) # not_reproduced — the failure is gone, nothing to do
     ;;
  1) # caused_by_change — your edit broke it, read the diff and fix
     ;;
  2) # pre_existing — failure existed before your change, move on
     ;;
  3) # flaky — result is non-deterministic, do not act on it
     ;;
  4) # inconclusive — see stderr for a hint (usually a missing --link)
     ;;
esac
```

For structured output, pass `--json`:

```sh
culpa --json -- go test ./...
```

The JSON verdict, new failures, changed files, and baseline SHA are on stdout;
progress lines go to stderr so the JSON stays clean for parsing.

**Why this matters for agents.** Without culpa, the only option when a test
fails is to re-read the changed files and guess at a cause. That guess is wrong
whenever the failure pre-existed or whenever HEAD also fails but for a different
reason — and wrong guesses produce edit loops that waste tokens and time. culpa
turns attribution into a mechanical fact rather than a reasoning problem: one
extra command prevents the loop entirely.

Point the command at a single failing test to keep each run fast:

```sh
culpa -- go test -run TestFoo ./pkg
```

Use `--runs 1` only for a quick first pass: it disables flaky-test detection.

### Configuring your agent to use culpa automatically

Agents read a project-level instruction file on startup. Add a culpa rule there
so it applies without a per-session reminder.

**Claude Code** — add to `CLAUDE.md` in the repo root (or `~/.claude/CLAUDE.md`
for all projects):

```markdown
## Test failures

Before attempting to fix a failing test, always run culpa to determine
whether the failure was caused by your change:

    culpa -- <test command>

| exit | verdict            | action                                      |
|------|--------------------|---------------------------------------------|
| 0    | not_reproduced     | nothing to do                               |
| 1    | caused_by_change   | read the diff and fix the failure           |
| 2    | pre_existing       | do not attempt a fix; move to the next task |
| 3    | flaky              | do not act; note it and move on             |
| 4    | inconclusive       | check stderr for a hint, then decide        |

Use `--json` if you need the verdict in structured form. Target the specific
failing test to keep the extra runs fast; use `--runs 1` only when deliberately
trading away flaky-test detection.
```

**Codex** — add to `AGENTS.md` in the repo root (or `~/.codex/AGENTS.md`
for all projects):

```markdown
## Test failures

Before attempting to fix a failing test, always run culpa to determine
whether the failure was caused by your change:

    culpa -- <test command>

| exit | verdict            | action                                      |
|------|--------------------|---------------------------------------------|
| 0    | not_reproduced     | nothing to do                               |
| 1    | caused_by_change   | read the diff and fix the failure           |
| 2    | pre_existing       | do not attempt a fix; move to the next task |
| 3    | flaky              | do not act; note it and move on             |
| 4    | inconclusive       | check stderr for a hint, then decide        |

Use `--json` if you need the verdict in structured form. Target the specific
failing test to keep the extra runs fast; use `--runs 1` only when deliberately
trading away flaky-test detection.
```

The rule text is identical — only the filename differs.



An agent edits code, runs the tests, and one fails. It cannot tell three cases
apart:

- the test was already failing before it touched anything
- the test is flaky
- it really did break something

So it re-reads the files it changed and guesses. If the guess is wrong it edits
again and re-runs. That loop is one of the most expensive things an agent does,
and it is entirely avoidable — the answer is a mechanical fact about the
repository, not something that needs reasoning.

## Why not `git stash && go test`

Because that only tells you whether HEAD *also* exits non-zero, not whether it
fails for the *same reason*.

The common case where this bites: the agent wrote a new file and has not
committed it, so HEAD does not compile. `git stash && go test` sees a non-zero
exit at HEAD and concludes "pre-existing" — sending the agent to look for a bug
it did not write. Real transcript from this repo's test project:

```
=== what a naive 'git stash && go test' concludes ===
  working tree : exit 1
  HEAD         : exit 1  -> both non-zero, so: PRE-EXISTING (wrong)

=== what culpa concludes ===
culpa: go test ./...
  current#1    FAIL     exit=1    115ms  TestAdd
  current#2    FAIL     exit=1    114ms  TestAdd
  current#3    FAIL     exit=1    115ms  TestAdd
  baseline#1   FAIL     exit=1     84ms  output digest e389cb89

CAUSED BY YOUR CHANGE

  TestAdd fails in your working tree and not at HEAD (1335c21).
  1 uncommitted file(s): calc/calc.go
  culpa does not narrow further than the change as a whole.
  HEAD also fails, but differently (output digest e389cb89), so it does not explain this failure.
```

Matching *which* failure occurred, rather than *that something* failed, is the
whole reason this is a program and not three lines of shell.

## Benchmark

Four reproducible scenarios, each a throwaway git repository with a known ground
truth. The naive approach is `git stash --include-untracked && <cmd> && git stash pop`,
checking only whether HEAD exits non-zero.

| # | scenario | naive | culpa | expected |
|---|----------|-------|-------|----------|
| 1 | agent introduced a bug (sanity) | `caused_by_change` ✓ | `caused_by_change` ✓ | `caused_by_change` |
| 2 | pre-existing failure, agent changed an unrelated file (sanity) | `pre_existing` ✓ | `pre_existing` ✓ | `pre_existing` |
| 3 | agent created a new file (untracked) with a bug | `pre_existing` ✗ | `caused_by_change` ✓ | `caused_by_change` |
| 4 | HEAD also fails, but with a different error | `pre_existing` ✗ | `caused_by_change` ✓ | `caused_by_change` |

**naive: 2 / 4 correct. culpa: 4 / 4 correct.**

Scenarios 3 and 4 are the cases that matter in practice.

Scenario 3 reproduces the untracked-file problem described above: stash removes
the new file, HEAD fails to compile, naive concludes "pre-existing" and sends the
agent hunting for a bug it did not write. culpa runs HEAD in a separate worktree
where the file was never present, so HEAD compiles cleanly and the comparison is
valid.

Scenario 4 covers the case where HEAD has a pre-existing failure but the agent
introduced a *different* one — an off-by-one versus a panic. Both exits are
non-zero, so naive reports "pre-existing". culpa extracts the failing test names
and output signature from each run and sees they do not match, so it correctly
reports `caused_by_change`.

The scenarios and the script that generates them are in the
[experiment/](experiment/) directory of this repository.

## Install

```sh
go install github.com/KazdelPotatoLover/culpa@latest
```

Or build from a checkout:

```sh
go build -o culpa .
```

Go 1.21+. No third-party dependencies.

## Verdicts

| exit | verdict            | meaning                                            |
| ---- | ------------------ | -------------------------------------------------- |
| 0    | `not_reproduced`   | the command passes; there is nothing to attribute  |
| 1    | `caused_by_change` | it fails now and not the same way at the baseline   |
| 2    | `pre_existing`     | the baseline fails the same way; not your change    |
| 3    | `flaky`            | the same tree gave different outcomes across runs  |
| 4    | `inconclusive`     | the question could not be asked; see the hint      |

The set is closed — every path ends at exactly one of these. `inconclusive`
always carries a failed stage, a reason and, where one exists, a suggested fix.
Recognised environment blockers refine `inconclusive`; they do not introduce a
new verdict or exit code.

```sh
culpa -- pytest tests/ || case $? in
  1) echo "mine, keep looking at the diff" ;;
  2) echo "not mine, move on" ;;
  3) echo "flaky, do not trust this signal" ;;
esac
```

## How it works

1. Run the command in your working tree. If it passes → `not_reproduced`.
2. Run it twice more. If the outcome or the failing set changes → `flaky`, and
   stop; attributing an unstable failure would be guesswork.
3. Check out the selected baseline into a **temporary git worktree** and run it
   in the same repository-relative working directory.
4. Compare *which* failure each produced and answer.

Step 3 is why your working tree is safe: nothing is ever stashed, checked out,
or reverted in place. The baseline runs in its own directory, which is removed
afterwards.

### Failure signatures

culpa identifies a failure rather than counting exit codes. It recognises
`go test`, `pytest`, `jest`/`vitest`, and `cargo test` output and extracts the
set of failing test names. For anything else it falls back to a digest of the
normalised output tail — pointers, UUIDs, durations, temp paths, home
directories, goroutine numbers, line/column positions and timestamps are
stripped first, so the same failure hashes the same way across runs.

Two signatures of different kinds never match: a compile error and a failing
assertion are not the same event, however similar their exit codes look.

Comparison is **subset**, not equality. If your tree fails `{TestA}` and the
baseline fails `{TestA, TestB}`, the failure you asked about already existed, so the
answer is `pre_existing`. Requiring equality would report a new failure and send
you hunting for a bug you did not write.

Override framework detection entirely with `--signature-regex`. Each match
contributes its first capture group, or the whole match if there is none.

### Where the extra runs go

The working tree is run `--runs` times (default 3) to prove the failure is
deterministic. The baseline is run **once if it passes**, and repeated only if
it **fails**.

That asymmetry is deliberate. The costly mistake is telling you "not your fault"
when it is, because you stop looking. A flaky baseline is the only way that
mistake happens, so the extra budget goes there and nowhere else.

## Comparing a committed change

`--base` accepts any commit, branch, or tag. The changed-file list includes
committed, staged, unstaged, and untracked files relative to that revision:

```sh
culpa --base HEAD^ -- pnpm --dir ui test -- path/to/test.tsx
culpa --base main -- go test ./...
```

The revision is resolved to a commit before any test runs, so a moving branch
cannot change halfway through the diagnosis.

## Gitignored dependencies

A fresh baseline checkout has no `node_modules`, no `.venv`, no `target/`.
culpa symlinks a small default allowlist into the baseline checkout. It checks
both the repository root and the current project directory, so running from
`ui/` automatically finds `ui/node_modules`:

```sh
culpa --cwd ui -- pnpm test -- path/to/test.tsx
```

```
node_modules  .venv  venv  vendor  target  .next  .turbo
.env  .env.local  .env.test
```

Deliberately absent: `__pycache__` and `.pytest_cache` (sharing them across two
checkouts causes stale-bytecode failures), and `dist`/`build` (usually tracked,
and when they are not, they are outputs no test should need). Go needs no entry
at all — its module and build caches live under `$HOME` and are already shared.

Add more with `--link` (repeatable), or drop the defaults with
`--no-default-links`:

```sh
culpa --link .cache --link fixtures/big -- npm test
```

Anything already tracked by git is skipped — the real checkout wins. Paths that
are absolute or escape the repository are rejected.

If the baseline fails with a "cannot find module"-shaped error that your working
tree did not produce, culpa reports `inconclusive` and points at `--link` rather
than blaming your change.

Linked dependencies still come from the current working tree; they do not make
the baseline hermetic. If a package manifest or lockfile changed while a
dependency directory is shared, culpa prints a warning because those installed
dependencies may not represent the selected baseline.

## Environment diagnostics

After the first working-tree failure, culpa checks that the system temporary
directory and Git's common metadata directory are writable before spending more
runs. It also recognises conservative classes of external failure: command
startup, timeout, permission or sandbox restrictions, socket binding, occupied
ports, missing dependencies, unavailable services and exhausted resources.

An environment marker does not automatically exonerate the change. If it occurs
only in the modified tree and HEAD passes, the verdict is still
`caused_by_change`. It becomes `inconclusive` when the same blocker affects both
trees, prevents the baseline from running, or makes repeated runs disagree.

**On safety:** the symlinks point at real directories in your tree, so teardown
unlinks them explicitly before letting git remove the worktree — `os.Remove` on
a symlink removes the link and never touches its target. There is a test
(`TestCloseNeverFollowsSymlinks`) that writes a real file under `node_modules`,
runs a full create/link/close cycle, and asserts the file is still there with
its contents intact.

## JSON

```sh
culpa --json -- go test ./...
```

```json
{
  "verdict": "caused_by_change",
  "command": ["go", "test", "./..."],
  "signature": {
    "kind": "test_names",
    "value": ["TestAdd"],
    "framework": "go test"
  },
  "new_failures": ["TestAdd"],
  "runs": [
    {
      "tree": "current", "attempt": 1, "outcome": "fail",
      "exit_code": 1, "ms": 130,
      "stdout_log": "current-1.stdout.log",
      "stderr_log": "current-1.stderr.log"
    },
    {
      "tree": "current", "attempt": 2, "outcome": "fail", "exit_code": 1, "ms": 132,
      "stdout_log": "current-2.stdout.log", "stderr_log": "current-2.stderr.log"
    },
    {
      "tree": "current", "attempt": 3, "outcome": "fail", "exit_code": 1, "ms": 127,
      "stdout_log": "current-3.stdout.log", "stderr_log": "current-3.stderr.log"
    },
    {
      "tree": "baseline", "attempt": 1, "outcome": "fail", "exit_code": 1, "ms": 76,
      "stdout_log": "baseline-1.stdout.log", "stderr_log": "baseline-1.stderr.log",
      "signature": {"kind": "output_hash", "value": ["e389cb89…"]}
    }
  ],
  "baseline_ref": "HEAD",
  "baseline_sha": "1335c21d2a5b42b49167e025ecf04d9e98a2e88d",
  "changed_files": ["calc/calc.go"],
  "log_dir": "/tmp/culpa-logs-123456789",
  "notes": ["The baseline also fails, but differently (output digest e389cb89), so it does not explain this failure."]
}
```

Field notes:

- `signature.kind` is `test_names`, `regex`, or `output_hash`. For
  `output_hash`, `value` is a single hex digest.
- `baseline_ref` and `baseline_sha` identify the resolved comparison point.
- `new_failures` — present now, not at the baseline. `also_failing_at_head` — the
  failures your change is not responsible for.
- A run in `runs` carries a `signature` **only when it differs** from the
  top-level one. A failed run without it matched the headline failure. This
  keeps the report small on suites that fail fifty tests at once.
- Every run includes its attempt number and exit code. `stdout_log` and
  `stderr_log` are relative to `log_dir`.
- `stage`, `reason` and `hint` appear on `inconclusive`. Recognised blockers add
  an `environment` object with `kind`, `tree`, `attempt` and `marker`.
- Report goes to stdout; per-run progress goes to stderr, so `--json` piped
  anywhere stays clean. `--quiet` suppresses progress entirely.

For every verdict except `not_reproduced`, culpa retains complete stdout and
stderr in a private temporary directory and prints its path. Passing-run logs
are deleted. Use `--log-dir` to choose the parent directory or
`--no-keep-logs` to disable retention. Test output may contain secrets; retained
logs are mode `0600` inside a mode `0700` directory and are not deleted
automatically. Prefer a directory outside the working tree so the test command
cannot observe its own logs.

## Flags

```
--runs N              runs of the working tree, to prove determinism (default 3)
--base REV            Git revision for the baseline checkout (default HEAD)
--cwd DIR             working directory for both trees
--timeout D           maximum duration of a single run (default 10m)
--json                emit the report as JSON on stdout
--quiet               suppress per-run progress on stderr
--log-dir DIR         parent directory for retained stdout/stderr logs
--no-keep-logs        do not retain logs for non-passing verdicts
--signature-regex RE  identify the failure with this regexp instead of
                      detecting the test framework
--link PATH           gitignored path to symlink into the baseline checkout
                      (repeatable)
--no-default-links    do not link the built-in allowlist
--version
```

## Known trade-offs

- **It costs 2–4 test runs.** Noticeable on a slow suite. `--runs 1` trades
  flake detection for speed; point the command at the single failing test
  (`culpa -- go test -run TestFoo ./pkg`) rather than the whole suite.
- **git only.** No hg, no svn, no non-versioned directories.
- **A project that depends on a gitignored directory outside the default
  allowlist needs `--link`,** otherwise the baseline cannot run and you get
  `inconclusive`.
- **Linked dependencies are shared, not historical.** If dependency metadata
  changed, the installed tree may reflect the current source rather than the
  baseline; culpa warns but cannot reconstruct an old installation automatically.
- **It answers attribution, not location.** `caused_by_change` means "somewhere
  in the changes relative to the baseline". It does not narrow to a file, a
  hunk, or a line.
- **Environment detection is intentionally conservative.** culpa does not probe
  arbitrary Docker, Redis or database services; it classifies known blockers
  from setup failures and command output.
- **Retained logs can contain sensitive output and consume disk.** They are
  private by default but remain until you delete them.
- **Suites that are not hermetic** — that write to a shared database, bind a
  fixed port, or depend on cwd — may behave differently in the baseline
  checkout. Both use the same repository-relative cwd, but their absolute
  checkout paths are different.
- **Linux and macOS.** It compiles on Windows and CI proves that much, but the
  suite is not exercised there and `os.Symlink` needs elevation or Developer
  Mode, so `--link` is unreliable. Treat Windows as unsupported until someone
  reports otherwise.

## Not doing (and why)

**Hunk-level delta debugging.** Bisecting the uncommitted diff to the specific
hunk that causes the failure is the most interesting version of this idea. It
also needs hunk parsing, `git apply` of arbitrary subsets, three-valued ddmin,
and a budget controller — and it spends a full test run per step, which is
impractical on exactly the slow suites where it would help most.

It stays out until there is evidence it is needed: whether an agent handed
`caused_by_change` still takes many rounds to find the actual line, and how
often `inconclusive` fires in practice. If `inconclusive` is common, the thing
to fix is the symlink heuristic, not to add a feature.

## Development

```sh
go test ./...
```

Fixture-based integration tests build throwaway git repositories whose "test
suite" is a shell script, so each scenario is provoked exactly and runs in
milliseconds. Every scenario ends by asserting that `git status --porcelain` is
byte-identical to before the run and that no worktree was left behind.

## License

MIT — see [LICENSE](LICENSE).
