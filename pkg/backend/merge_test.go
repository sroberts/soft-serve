package backend

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/charmbracelet/soft-serve/pkg/config"
	"github.com/charmbracelet/soft-serve/pkg/db"
	"github.com/charmbracelet/soft-serve/pkg/proto"
	"github.com/charmbracelet/soft-serve/pkg/pull"
	"github.com/charmbracelet/soft-serve/pkg/store"
)

func mergeFixture(t *testing.T) (context.Context, *Backend, proto.Repository, func(args ...string) string, proto.User) {
	t.Helper()
	be, cfg := newTestBackend(t)
	ctx := config.WithContext(context.Background(), cfg)
	ctx = db.WithContext(ctx, be.db)
	ctx = store.WithContext(ctx, be.store)
	r, err := be.CreateRepository(ctx, "repo", nil, proto.RepositoryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
			"GIT_AUTHOR_NAME=A", "GIT_AUTHOR_EMAIL=a@example.com", "GIT_COMMITTER_NAME=A", "GIT_COMMITTER_EMAIL=a@example.com")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	commit := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		git("add", "-A")
		git("commit", "-q", "-m", "change "+name)
	}
	git("init", "-q", "-b", "main")
	git("remote", "add", "origin", filepath.Join(cfg.DataPath, "repos", "repo.git"))
	commit("a.txt", "a\n")
	git("push", "-q", "origin", "main")
	git("checkout", "-q", "-b", "feature")
	commit("f.txt", "f\n")
	git("push", "-q", "origin", "feature")
	git("checkout", "-q", "main")
	commit("m.txt", "m\n")
	admin, err := be.User(ctx, "admin")
	if err != nil {
		t.Fatal(err)
	}
	return ctx, be, r, git, admin
}

// A push to the base after a merge reads it, but before the merge moves it,
// makes the merge fail rather than lose the push.
func TestMergeRefusesMovedBase(t *testing.T) {
	ctx, be, r, git, admin := mergeFixture(t)
	moved := git("rev-parse", "HEAD")
	beforeUpdateRef = func() { git("push", "-q", "origin", "main") }
	t.Cleanup(func() { beforeUpdateRef = func() {} })

	recorded := false
	_, err := be.Merge(ctx, admin, r, MergeOptions{
		Base: "main", Head: "feature", Method: pull.MethodMerge, Message: "m",
		OnMerged: func(MergeResult) error { recorded = true; return nil },
	})
	if !errors.Is(err, ErrRefMoved) {
		t.Fatalf("merge over a moved base: %v", err)
	}
	if recorded {
		t.Error("a refused merge was recorded")
	}
	if got := git("ls-remote", "origin", "refs/heads/main"); !strings.HasPrefix(got, moved) {
		t.Errorf("the push was lost: %s, want %s", got, moved)
	}
}

func TestMergeCheck(t *testing.T) {
	ctx, be, r, _, admin := mergeFixture(t)
	c, err := be.CheckMerge(ctx, r, "main", "feature")
	if err != nil || c.UpToDate || !c.FastForward || c.Conflicts != nil {
		t.Errorf("check: %+v %v", c, err)
	}
	if _, err := be.CheckMerge(ctx, r, "main", "nope"); !errors.Is(err, ErrNoBranch) {
		t.Errorf("missing branch: %v", err)
	}
	res, err := be.Merge(ctx, admin, r, MergeOptions{Base: "main", Head: "feature", Method: pull.MethodFastForward})
	if err != nil || res.NewBase != res.Head {
		t.Fatalf("fast-forward: %+v %v", res, err)
	}
	if _, err := be.Merge(ctx, admin, r, MergeOptions{Base: "main", Head: "feature", Method: pull.MethodMerge}); !errors.Is(err, ErrNothingToMerge) {
		t.Errorf("merging again: %v", err)
	}
}

func TestLineAt(t *testing.T) {
	ctx, be, r, git, _ := mergeFixture(t)
	git("push", "-q", "origin", "main")
	sha := git("rev-parse", "HEAD")
	if l, ok := be.LineAt(ctx, r, sha, "a.txt", 1); !ok || l != "a" {
		t.Errorf("line 1: %q %v", l, ok)
	}
	for _, n := range []int{0, 2} {
		if _, ok := be.LineAt(ctx, r, sha, "a.txt", n); ok {
			t.Errorf("line %d is there", n)
		}
	}
	if _, ok := be.LineAt(ctx, r, sha, "--help", 1); ok {
		t.Error("an option for a path")
	}
}
