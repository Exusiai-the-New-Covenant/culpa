// Package worktree provides an isolated checkout of HEAD for the baseline run.
//
// culpa never modifies the user's working tree. The current-tree runs happen
// in place (executing a test command is not destructive), and the one run that
// needs different file contents — the baseline at HEAD — happens in a throwaway
// git worktree under the system temp directory.
//
// The cost of that isolation is that a fresh checkout lacks everything git
// ignores: node_modules, virtualenvs, build caches, .env files. Without them
// most suites cannot start. So we symlink a small allowlist of such paths from
// the real tree into the worktree.
//
// Symlinks pointing back into the user's tree are the one place this package
// could do real damage, so Close removes every link it created *before* asking
// git to delete the worktree directory. See Close for the reasoning.
package worktree

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// DefaultLinks are paths commonly gitignored yet required to run a test suite.
//
// Deliberately absent: __pycache__ and .pytest_cache (sharing them across two
// checkouts causes stale-bytecode failures), and dist/build (usually tracked,
// and when they are not, they are outputs no test should need).
//
// Go needs no entry here: its module and build caches live under $HOME and are
// therefore already shared with the worktree.
var DefaultLinks = []string{
	"node_modules",
	".venv",
	"venv",
	"vendor",
	"target",
	".next",
	".turbo",
	".env",
	".env.local",
	".env.test",
}

// Worktree is a temporary checkout of HEAD.
type Worktree struct {
	// Path is the directory to run the baseline command in.
	Path string

	repoRoot string
	parent   string
	links    []string // absolute paths of symlinks we created
	linked   []string // their repo-relative names, for reporting
	skipped  []string // candidates that existed but could not be linked

	closeOnce sync.Once
	closeErr  error
}

// RepoRoot resolves the top level of the git repository containing dir.
func RepoRoot(ctx context.Context, dir string) (string, error) {
	out, err := git(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", fmt.Errorf("not a git repository (or git failed): %w", err)
	}
	return strings.TrimSpace(out), nil
}

// ResolveRevision returns the commit culpa will use as the baseline.
func ResolveRevision(ctx context.Context, repoRoot, revision string) (string, error) {
	out, err := git(ctx, repoRoot, "rev-parse", "--verify", revision+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("resolve baseline revision %q: %w", revision, err)
	}
	return strings.TrimSpace(out), nil
}

// ChangedFiles lists paths that differ from revision, including untracked files
// that git does not ignore. This is the change culpa is attributing a failure to.
func ChangedFiles(ctx context.Context, repoRoot, revision string) ([]string, error) {
	tracked, err := git(ctx, repoRoot, "diff", "--name-only", "-z", revision, "--")
	if err != nil {
		return nil, err
	}
	untracked, err := git(ctx, repoRoot, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return nil, err
	}

	seen := make(map[string]bool)
	var files []string
	for _, output := range []string{tracked, untracked} {
		for _, path := range strings.Split(output, "\x00") {
			if path != "" && !seen[path] {
				seen[path] = true
				files = append(files, path)
			}
		}
	}
	sort.Strings(files)
	return files, nil
}

// LinkCandidates returns explicit repository-relative links plus the built-in
// defaults at both the repository root and the current project directory.
func LinkCandidates(repoRoot, currentDir string, includeDefaults bool, explicit []string) []string {
	seen := make(map[string]bool)
	var candidates []string
	add := func(path string) {
		clean := filepath.Clean(path)
		if !seen[clean] {
			seen[clean] = true
			candidates = append(candidates, clean)
		}
	}

	if includeDefaults {
		if rel, err := filepath.Rel(repoRoot, currentDir); err == nil && rel != "." &&
			rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			for _, path := range DefaultLinks {
				add(filepath.Join(rel, path))
			}
		}
		for _, path := range DefaultLinks {
			add(path)
		}
	}
	for _, path := range explicit {
		add(path)
	}
	return candidates
}

// Preflight verifies the two locations git worktree add must write: the common
// Git metadata directory and the system temporary directory. It leaves no
// files behind.
func Preflight(ctx context.Context, repoRoot string) error {
	out, err := git(ctx, repoRoot, "rev-parse", "--git-common-dir")
	if err != nil {
		return fmt.Errorf("resolve common Git directory: %w", err)
	}
	commonDir := strings.TrimSpace(out)
	if !filepath.IsAbs(commonDir) {
		commonDir = filepath.Join(repoRoot, commonDir)
	}
	probeDir := commonDir
	worktreesDir := filepath.Join(commonDir, "worktrees")
	if info, statErr := os.Stat(worktreesDir); statErr == nil && info.IsDir() {
		probeDir = worktreesDir
	}

	probe, err := os.CreateTemp(probeDir, ".culpa-write-check-")
	if err != nil {
		return fmt.Errorf("Git metadata is not writable: %w", err)
	}
	probePath := probe.Name()
	if err := probe.Close(); err != nil {
		_ = os.Remove(probePath)
		return fmt.Errorf("close Git metadata probe: %w", err)
	}
	if err := os.Remove(probePath); err != nil {
		return fmt.Errorf("remove Git metadata probe: %w", err)
	}

	tempDir, err := os.MkdirTemp("", "culpa-write-check-")
	if err != nil {
		return fmt.Errorf("system temporary directory is not writable: %w", err)
	}
	if err := os.Remove(tempDir); err != nil {
		return fmt.Errorf("remove temporary directory probe: %w", err)
	}
	return nil
}

// Create checks out revision into a temporary directory and links the requested
// gitignored paths into it. The caller must Close the result.
func Create(ctx context.Context, repoRoot, revision string, linkCandidates []string) (*Worktree, error) {
	parent, err := os.MkdirTemp("", "culpa-")
	if err != nil {
		return nil, fmt.Errorf("create temp dir: %w", err)
	}

	// git refuses to populate a directory that already exists, so name a child
	// of the temp dir that MkdirTemp has not created.
	path := filepath.Join(parent, "baseline")

	if _, err := git(ctx, repoRoot, "worktree", "add", "--detach", path, revision); err != nil {
		os.RemoveAll(parent)
		return nil, fmt.Errorf("git worktree add: %w", err)
	}

	w := &Worktree{Path: path, repoRoot: repoRoot, parent: parent}
	w.linkAll(linkCandidates)
	return w, nil
}

func (w *Worktree) linkAll(candidates []string) {
	for _, name := range candidates {
		clean := filepath.Clean(name)
		// Refuse anything that escapes the repository. A stray --link ../../etc
		// would otherwise plant a symlink to somewhere unrelated.
		if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
			w.skipped = append(w.skipped, name)
			continue
		}

		src := filepath.Join(w.repoRoot, clean)
		if _, err := os.Lstat(src); err != nil {
			continue // not present in this project; nothing to link
		}

		dst := filepath.Join(w.Path, clean)
		if _, err := os.Lstat(dst); err == nil {
			// Already in the checkout, which means git tracks it. Linking would
			// replace real content with a pointer to the modified tree.
			continue
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			w.skipped = append(w.skipped, name)
			continue
		}
		if err := os.Symlink(src, dst); err != nil {
			w.skipped = append(w.skipped, name)
			continue
		}
		w.links = append(w.links, dst)
		w.linked = append(w.linked, clean)
	}
}

// Linked reports which candidate paths were symlinked into the worktree.
func (w *Worktree) Linked() []string { return append([]string(nil), w.linked...) }

// Close removes the worktree. It is safe to call more than once.
//
// Ordering matters. Every symlink we created points at a directory in the
// user's real tree, so we unlink them ourselves first: os.Remove on a symlink
// removes the link and never touches its target. Only then do we let git
// delete the directory. os.RemoveAll is a second layer of defence — it also
// unlinks rather than descends — but the tool's promise not to touch the user's
// files should not rest on the internals of someone else's recursive delete.
func (w *Worktree) Close() error {
	w.closeOnce.Do(func() {
		var errs []string

		for _, link := range w.links {
			if err := os.Remove(link); err != nil && !os.IsNotExist(err) {
				// Refuse to continue: deleting the tree with a live symlink in
				// it is exactly the situation this ordering exists to prevent.
				w.closeErr = fmt.Errorf("remove symlink %s: %w", link, err)
				return
			}
		}

		ctx := context.Background()
		if _, err := git(ctx, w.repoRoot, "worktree", "remove", "--force", w.Path); err != nil {
			errs = append(errs, err.Error())
		}
		if err := os.RemoveAll(w.parent); err != nil {
			errs = append(errs, err.Error())
		}
		if _, err := git(ctx, w.repoRoot, "worktree", "prune"); err != nil {
			errs = append(errs, err.Error())
		}

		if len(errs) > 0 {
			w.closeErr = fmt.Errorf("clean up worktree: %s", strings.Join(errs, "; "))
		}
	})
	return w.closeErr
}

func git(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("git %s: %s", strings.Join(args, " "), msg)
	}
	return stdout.String(), nil
}
