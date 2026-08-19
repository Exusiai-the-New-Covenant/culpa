package worktree

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// newTestRepo creates a git repository with one commit and returns its root.
// Global and system git config are neutralised so a developer's own settings
// (commit signing, hooks, templates) cannot make these tests flaky.
func newTestRepo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()

	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		cmd.Env = append(os.Environ(),
			"GIT_CONFIG_GLOBAL=/dev/null",
			"GIT_CONFIG_SYSTEM=/dev/null",
			"GIT_AUTHOR_NAME=culpa", "GIT_AUTHOR_EMAIL=culpa@example.com",
			"GIT_COMMITTER_NAME=culpa", "GIT_COMMITTER_EMAIL=culpa@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}

	run("init", "-b", "main")
	writeFile(t, filepath.Join(root, "app.txt"), "committed content\n")
	writeFile(t, filepath.Join(root, ".gitignore"), "node_modules/\n.env\n")
	run("add", ".")
	run("commit", "-m", "initial")
	return root
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestCreateChecksOutHeadNotWorkingTree(t *testing.T) {
	root := newTestRepo(t)
	writeFile(t, filepath.Join(root, "app.txt"), "UNCOMMITTED EDIT\n")

	w, err := Create(context.Background(), root, "HEAD", nil)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	defer w.Close()

	got, err := os.ReadFile(filepath.Join(w.Path, "app.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "committed content\n" {
		t.Errorf("baseline should hold HEAD content, got %q", got)
	}

	// And the user's edit must still be sitting there untouched.
	got, err = os.ReadFile(filepath.Join(root, "app.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "UNCOMMITTED EDIT\n" {
		t.Errorf("working tree was modified: %q", got)
	}
}

func TestPreflightLeavesNoGitMetadataProbe(t *testing.T) {
	root := newTestRepo(t)
	before, err := os.ReadDir(filepath.Join(root, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	if err := Preflight(context.Background(), root); err != nil {
		t.Fatalf("Preflight: %v", err)
	}
	after, err := os.ReadDir(filepath.Join(root, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(before) {
		t.Fatalf("preflight left Git metadata behind: before=%d after=%d", len(before), len(after))
	}
}

// TestCloseNeverFollowsSymlinks is the safety property the whole design rests
// on. The worktree contains a symlink pointing at the user's real node_modules.
// Tearing the worktree down must unlink it, never descend into it.
func TestCloseNeverFollowsSymlinks(t *testing.T) {
	root := newTestRepo(t)

	realDep := filepath.Join(root, "node_modules", "left-pad", "index.js")
	writeFile(t, realDep, "module.exports = 1\n")

	w, err := Create(context.Background(), root, "HEAD", []string{"node_modules"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	link := filepath.Join(w.Path, "node_modules")
	info, err := os.Lstat(link)
	if err != nil {
		t.Fatalf("expected a symlink in the worktree: %v", err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("node_modules should be a symlink, got mode %v", info.Mode())
	}
	// It must actually resolve, or linking bought us nothing.
	if _, err := os.ReadFile(filepath.Join(link, "left-pad", "index.js")); err != nil {
		t.Fatalf("symlink does not resolve to the real dependency: %v", err)
	}

	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	if _, err := os.Stat(realDep); err != nil {
		t.Fatalf("Close destroyed the user's node_modules: %v", err)
	}
	content, err := os.ReadFile(realDep)
	if err != nil || string(content) != "module.exports = 1\n" {
		t.Fatalf("dependency content damaged: %q %v", content, err)
	}
	if _, err := os.Stat(w.Path); !os.IsNotExist(err) {
		t.Errorf("worktree directory should be gone, got err=%v", err)
	}
}

func TestCloseIsIdempotentAndPrunesRegistration(t *testing.T) {
	root := newTestRepo(t)
	w, err := Create(context.Background(), root, "HEAD", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("first Close: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("second Close should be a no-op: %v", err)
	}

	cmd := exec.Command("git", "worktree", "list", "--porcelain")
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), w.Path) {
		t.Errorf("stale worktree registration remains:\n%s", out)
	}
}

// A tracked path must not be replaced by a link to the modified tree, or the
// baseline would silently run against the user's changes.
func TestSkipsPathsAlreadyInTheCheckout(t *testing.T) {
	root := newTestRepo(t)

	w, err := Create(context.Background(), root, "HEAD", []string{"app.txt"})
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()

	info, err := os.Lstat(filepath.Join(w.Path, "app.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		t.Error("tracked file was replaced with a symlink into the working tree")
	}
	if len(w.Linked()) != 0 {
		t.Errorf("expected nothing linked, got %v", w.Linked())
	}
}

func TestRejectsLinksEscapingTheRepository(t *testing.T) {
	root := newTestRepo(t)
	w, err := Create(context.Background(), root, "HEAD", []string{"../elsewhere", "/etc"})
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()

	if len(w.Linked()) != 0 {
		t.Errorf("escaping paths must not be linked, got %v", w.Linked())
	}
}

func TestChangedFilesIncludesUntrackedButNotIgnored(t *testing.T) {
	root := newTestRepo(t)
	writeFile(t, filepath.Join(root, "app.txt"), "edited\n")
	writeFile(t, filepath.Join(root, "brand new.txt"), "new\n")
	writeFile(t, filepath.Join(root, "node_modules", "junk.js"), "ignored\n")

	files, err := ChangedFiles(context.Background(), root, "HEAD")
	if err != nil {
		t.Fatal(err)
	}

	got := strings.Join(files, "|")
	for _, want := range []string{"app.txt", "brand new.txt"} {
		if !strings.Contains(got, want) {
			t.Errorf("expected %q in changed files, got %v", want, files)
		}
	}
	if strings.Contains(got, "node_modules") {
		t.Errorf("ignored paths must not count as changes, got %v", files)
	}
}

func TestChangedFilesIncludesCommittedChangesSinceBaseline(t *testing.T) {
	root := newTestRepo(t)
	base, err := ResolveRevision(context.Background(), root, "HEAD")
	if err != nil {
		t.Fatal(err)
	}

	writeFile(t, filepath.Join(root, "app.txt"), "committed later\n")
	cmd := exec.Command("git", "commit", "-am", "later")
	cmd.Dir = root
	cmd.Env = append(os.Environ(),
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_AUTHOR_NAME=culpa", "GIT_AUTHOR_EMAIL=culpa@example.com",
		"GIT_COMMITTER_NAME=culpa", "GIT_COMMITTER_EMAIL=culpa@example.com",
	)
	if out, commitErr := cmd.CombinedOutput(); commitErr != nil {
		t.Fatalf("commit: %v\n%s", commitErr, out)
	}

	files, err := ChangedFiles(context.Background(), root, base)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files[0] != "app.txt" {
		t.Fatalf("changed files = %v, want [app.txt]", files)
	}
}

func TestLinkCandidatesIncludeCurrentProjectDefaults(t *testing.T) {
	root := t.TempDir()
	current := filepath.Join(root, "ui")
	candidates := LinkCandidates(root, current, true, []string{"fixtures"})

	want := []string{"ui/node_modules", "node_modules", "fixtures"}
	joined := strings.Join(candidates, "|")
	for _, path := range want {
		if !strings.Contains(joined, filepath.Clean(path)) {
			t.Errorf("expected %q in candidates, got %v", path, candidates)
		}
	}
}
