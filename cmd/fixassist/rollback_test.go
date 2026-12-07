package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func commitFile(t *testing.T, dir, name, body, msg string) string {
	t.Helper()
	ctx := context.Background()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "-A"}, {"commit", "-qm", msg}} {
		if _, err := git(ctx, dir, args...); err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
	}
	out, err := git(ctx, dir, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(b)
}

func TestRevertCommit(t *testing.T) {
	ctx := context.Background()
	dir := hookRepo(t, map[string]string{"a.txt": "one\n"})

	// A squash merge is one commit: reverting it brings the old code back.
	fix := commitFile(t, dir, "a.txt", "two\n", "fix")
	if err := revertCommit(ctx, dir, fix); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, filepath.Join(dir, "a.txt")); got != "one\n" {
		t.Errorf("after the revert: %q", got)
	}

	// The code changed since the fix: a conflict leaves nothing half-done.
	fix2 := commitFile(t, dir, "a.txt", "three\n", "fix2")
	commitFile(t, dir, "a.txt", "four\n", "later")
	err := revertCommit(ctx, dir, fix2)
	if err == nil || !strings.Contains(err.Error(), "conflicts") {
		t.Fatalf("conflicting revert: %v", err)
	}
	if out, _ := git(ctx, dir, "status", "--porcelain"); strings.TrimSpace(string(out)) != "" {
		t.Errorf("a conflicting revert left changes behind:\n%s", out)
	}
	if _, err := git(ctx, dir, "rev-parse", "-q", "--verify", "REVERT_HEAD"); err == nil {
		t.Error("a revert is still in progress")
	}

	// A merge commit is reverted against its first parent.
	head, err := git(ctx, dir, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := git(ctx, dir, "checkout", "-qb", "feature"); err != nil {
		t.Fatal(err)
	}
	commitFile(t, dir, "b.txt", "new\n", "feature")
	if _, err := git(ctx, dir, "checkout", "-q", strings.TrimSpace(string(head))); err != nil {
		t.Fatal(err)
	}
	if _, err := git(ctx, dir, "merge", "--no-ff", "-q", "-m", "merge feature", "feature"); err != nil {
		t.Fatal(err)
	}
	merge, _ := git(ctx, dir, "rev-parse", "HEAD")
	if err := revertCommit(ctx, dir, strings.TrimSpace(string(merge))); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "b.txt")); err == nil {
		t.Error("the merge's file is still there after the revert")
	}

	// Only a commit id reaches git: nothing that git would read as an option.
	for _, bad := range []string{"--upload-pack=touch x", "HEAD~1", "", "zzzzzzz"} {
		if err := revertCommit(ctx, dir, bad); err == nil || !strings.Contains(err.Error(), "isn't a commit id") {
			t.Errorf("revertCommit(%q): %v", bad, err)
		}
	}
}

// Auto-merge is pinned to the reviewed commit, and only a full commit id
// reaches gh.
func TestMergeArgs(t *testing.T) {
	head := "0123456789abcdef0123456789abcdef01234567"
	got := strings.Join(mergeArgs("https://github.com/a/b/pull/1", head), " ")
	if got != "pr merge https://github.com/a/b/pull/1 --auto --squash --match-head-commit "+head {
		t.Errorf("pinned: %s", got)
	}
	for _, bad := range []string{"", "abc123", "--admin", head + " --admin"} {
		if got := strings.Join(mergeArgs("https://github.com/a/b/pull/1", bad), " "); strings.Contains(got, "match-head") || strings.Contains(got, "admin") {
			t.Errorf("head %q: %s", bad, got)
		}
	}
}
