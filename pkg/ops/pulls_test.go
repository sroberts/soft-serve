package ops

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/charmbracelet/soft-serve/pkg/config"
	"github.com/charmbracelet/soft-serve/pkg/hooks"
	"github.com/charmbracelet/soft-serve/pkg/issue"
	"github.com/charmbracelet/soft-serve/pkg/proto"
	"github.com/charmbracelet/soft-serve/pkg/pull"
)

// work is a clone of one of the fixture's repositories to make commits in.
type work struct {
	t    *testing.T
	f    fixture
	repo string
	dir  string
}

func (w work) git(args ...string) string {
	w.t.Helper()
	cmd := exec.CommandContext(w.t.Context(), "git", args...)
	cmd.Dir = w.dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=A", "GIT_AUTHOR_EMAIL=a@example.com", "GIT_COMMITTER_NAME=A", "GIT_COMMITTER_EMAIL=a@example.com")
	out, err := cmd.CombinedOutput()
	if err != nil {
		w.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// newWork makes a first commit on main in repo, with files.
func newWork(t *testing.T, f fixture, repo string, files map[string]string) work {
	t.Helper()
	w := work{t: t, f: f, repo: repo, dir: t.TempDir()}
	w.git("init", "-q", "-b", "main")
	w.git("remote", "add", "origin", filepath.Join(config.FromContext(f.ctx).DataPath, "repos", repo+".git"))
	w.commit("First", files)
	w.push("main")
	cmd := exec.CommandContext(t.Context(), "git", "--git-dir", filepath.Join(config.FromContext(f.ctx).DataPath, "repos", repo+".git"), "symbolic-ref", "HEAD", "refs/heads/main")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("symbolic-ref: %v\n%s", err, out)
	}
	return w
}

func (w work) commit(msg string, files map[string]string) string {
	w.t.Helper()
	for name, body := range files {
		p := filepath.Join(w.dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			w.t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			w.t.Fatal(err)
		}
	}
	w.git("add", "-A")
	w.git("commit", "-q", "-m", msg)
	return w.git("rev-parse", "HEAD")
}

// push pushes a branch, and runs what the update hook would for it.
func (w work) push(branch string) {
	w.t.Helper()
	old := strings.TrimSpace(w.remoteSHA(branch))
	w.git("push", "-q", "-f", "origin", branch+":"+branch)
	r, err := w.f.be.Repository(w.f.ctx, w.repo)
	if err != nil {
		w.t.Fatal(err)
	}
	if old == "" {
		old = strings.Repeat("0", 40)
	}
	w.f.be.AfterServerUpdate(w.f.ctx, w.f.owner, r, hooks.HookArg{RefName: "refs/heads/" + branch, OldSha: old, NewSha: w.git("rev-parse", branch)})
}

func (w work) remoteSHA(branch string) string {
	cmd := exec.CommandContext(w.t.Context(), "git", "--git-dir", filepath.Join(config.FromContext(w.f.ctx).DataPath, "repos", w.repo+".git"), "rev-parse", "--verify", "-q", "refs/heads/"+branch)
	out, _ := cmd.Output()
	return strings.TrimSpace(string(out))
}

func TestPullsAccess(t *testing.T) {
	f := newFixture(t)
	ctx := f.ctx
	w := newWork(t, f, "secret", map[string]string{"a.txt": "one\n"})
	w.git("checkout", "-q", "-b", "feature")
	w.commit("Add b", map[string]string{"b.txt": "two\n"})
	w.push("feature")

	if _, err := f.as(f.reader).OpenPull(ctx, "secret", PullCreate{Head: "feature"}); !errors.Is(err, proto.ErrUnauthorized) {
		t.Errorf("reader opens: %v", err)
	}
	if _, err := f.as(f.stranger).OpenPull(ctx, "secret", PullCreate{Head: "feature"}); !errors.Is(err, proto.ErrRepoNotFound) {
		t.Errorf("stranger opens: %v", err)
	}
	if _, err := NewLocal(f.be, Actor{}).ListPulls(ctx, PullQuery{Repo: "secret"}); !errors.Is(err, proto.ErrUnauthorized) {
		t.Errorf("anonymous lists a private repository's: %v", err)
	}

	for _, bad := range []string{"../tags/x", "-x", "main^", "feature:main", "nope"} {
		if _, err := f.as(f.writer).OpenPull(ctx, "secret", PullCreate{Head: bad}); !IsInvalid(err) {
			t.Errorf("head %q: %v", bad, err)
		}
	}
	p, err := f.as(f.writer).OpenPull(ctx, "secret", PullCreate{Head: "feature"})
	if err != nil {
		t.Fatal(err)
	}
	if p.ID != "SEC-1" || p.Base != "main" || p.Title != "Add b" || p.Status != pull.Open || p.Author != "writer" {
		t.Errorf("opened %+v", p)
	}
	if _, err := f.as(f.writer).OpenPull(ctx, "secret", PullCreate{Head: "feature"}); !IsInvalid(err) {
		t.Errorf("a second request for the same branches: %v", err)
	}
	// Issues and requests share numbers.
	is, err := f.as(f.writer).CreateIssue(ctx, "secret", IssueCreate{Title: "next"})
	if err != nil || is.ID != "SEC-2" {
		t.Errorf("issue after a request: %+v %v", is, err)
	}

	// Readers read and comment; they don't review or merge.
	if _, err := f.as(f.reader).Pull(ctx, "secret", 1); err != nil {
		t.Errorf("reader reads: %v", err)
	}
	if _, err := f.as(f.reader).AddPullComment(ctx, "secret", 1, PullCommentInput{Body: "Nice."}); err != nil {
		t.Errorf("reader comments: %v", err)
	}
	if _, err := NewLocal(f.be, Actor{}).AddPullComment(ctx, "secret", 1, PullCommentInput{Body: "x"}); !errors.Is(err, proto.ErrUnauthorized) {
		t.Errorf("anonymous comments: %v", err)
	}
	if _, err := f.as(f.reader).ReviewPull(ctx, "secret", 1, PullReviewInput{State: "approve"}); !errors.Is(err, proto.ErrUnauthorized) {
		t.Errorf("reader reviews: %v", err)
	}
	if _, err := f.as(f.writer).ReviewPull(ctx, "secret", 1, PullReviewInput{State: "approve"}); !IsInvalid(err) {
		t.Errorf("author approves: %v", err)
	}
	if _, err := f.as(f.writer).MergePull(ctx, "secret", 1, PullMerge{}); !errors.Is(err, proto.ErrUnauthorized) {
		t.Errorf("writer merges: %v", err)
	}
	if _, err := f.as(f.reader).MergePull(ctx, "secret", 1, PullMerge{}); !errors.Is(err, proto.ErrUnauthorized) {
		t.Errorf("reader merges: %v", err)
	}
	if _, err := f.as(f.writer).SetPullSettings(ctx, "secret", PullSettings{RequiredApprovals: 1}); !errors.Is(err, proto.ErrUnauthorized) {
		t.Errorf("writer sets the rule: %v", err)
	}
	if _, _, err := f.as(f.stranger).FindPull(ctx, "SEC-1"); !IsNotFound(err) {
		t.Errorf("stranger finds: %v", err)
	}

	d, err := f.as(f.admin).Pull(ctx, "secret", 1)
	if err != nil {
		t.Fatal(err)
	}
	if d.Mergeability == nil || !d.Mergeability.CanMerge || d.Mergeability.State != "clean" || !d.Mergeability.FastForward {
		t.Errorf("mergeability for the repo admin: %+v", d.Mergeability)
	}
	if d2, _ := f.as(f.writer).Pull(ctx, "secret", 1); d2.Mergeability.CanMerge {
		t.Error("a writer is told they can merge")
	}
	merged, err := f.as(f.admin).MergePull(ctx, "secret", 1, PullMerge{Method: "fast-forward", DeleteBranch: true})
	if err != nil {
		t.Fatal(err)
	}
	if merged.Status != pull.Merged || merged.MergedBy != "repoadmin" || merged.MergeMethod != pull.MethodFastForward || merged.MergeSHA != w.git("rev-parse", "feature") {
		t.Errorf("merged %+v", merged)
	}
	if w.remoteSHA("main") != merged.MergeSHA || w.remoteSHA("feature") != "" {
		t.Errorf("after the merge: main %s, feature %q", w.remoteSHA("main"), w.remoteSHA("feature"))
	}
	if _, err := f.as(f.admin).MergePull(ctx, "secret", 1, PullMerge{}); !IsInvalid(err) {
		t.Errorf("merging twice: %v", err)
	}
}

func TestPullMergeModes(t *testing.T) {
	f := newFixture(t)
	ctx := f.ctx
	adm := f.as(f.owner)
	w := newWork(t, f, "secret", map[string]string{"a.txt": "one\ntwo\nthree\n", "b.txt": "b\n"})

	// The base moves on, so a fast-forward is refused but a merge works.
	w.git("checkout", "-q", "-b", "merge-me")
	w.commit("Change a", map[string]string{"a.txt": "one\nTWO\nthree\n"})
	w.push("merge-me")
	w.git("checkout", "-q", "main")
	w.commit("Change b", map[string]string{"b.txt": "B\n"})
	w.push("main")
	p, err := f.as(f.writer).OpenPull(ctx, "secret", PullCreate{Head: "merge-me", Description: "Fixes SEC-9"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := adm.MergePull(ctx, "secret", p.Number, PullMerge{Method: "fast_forward"}); !IsConflict(err) {
		t.Errorf("fast-forward over a moved base: %v", err)
	}
	if _, err := adm.MergePull(ctx, "secret", p.Number, PullMerge{ExpectHead: strings.Repeat("a", 40)}); !IsConflict(err) {
		t.Errorf("merge with a stale head: %v", err)
	}
	m, err := adm.MergePull(ctx, "secret", p.Number, PullMerge{Method: "merge", ExpectHead: w.remoteSHA("merge-me")})
	if err != nil {
		t.Fatal(err)
	}
	parents := strings.Fields(w.git("--git-dir", filepath.Join(config.FromContext(ctx).DataPath, "repos", "secret.git"), "rev-list", "--parents", "-n1", m.MergeSHA))
	if len(parents) != 3 {
		t.Errorf("a merge commit has two parents: %v", parents)
	}
	msg := w.git("--git-dir", filepath.Join(config.FromContext(ctx).DataPath, "repos", "secret.git"), "log", "-1", "--format=%an%n%B", m.MergeSHA)
	if !strings.HasPrefix(msg, "owner\nMerge SEC-1: Change a") {
		t.Errorf("merge commit message: %q", msg)
	}

	// Squash: one commit, one parent.
	w.git("fetch", "-q", "origin")
	w.git("checkout", "-q", "-b", "squash-me", "origin/main")
	w.commit("Squash one", map[string]string{"c.txt": "c\n"})
	w.commit("Squash two", map[string]string{"c.txt": "cc\n"})
	w.push("squash-me")
	p, err = f.as(f.writer).OpenPull(ctx, "secret", PullCreate{Head: "squash-me", Title: "Squash it"})
	if err != nil {
		t.Fatal(err)
	}
	m, err = adm.MergePull(ctx, "secret", p.Number, PullMerge{Method: "squash"})
	if err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) string {
		return w.git(append([]string{"--git-dir", filepath.Join(config.FromContext(ctx).DataPath, "repos", "secret.git")}, args...)...)
	}
	if parents := strings.Fields(git("rev-list", "--parents", "-n1", m.MergeSHA)); len(parents) != 2 {
		t.Errorf("a squash has one parent: %v", parents)
	}
	if body := git("log", "-1", "--format=%B", m.MergeSHA); !strings.Contains(body, "Squash it (SEC-2)") || !strings.Contains(body, "* Squash one\n* Squash two") {
		t.Errorf("squash message: %q", body)
	}
	if got := git("show", m.MergeSHA+":c.txt"); got != "cc" {
		t.Errorf("squashed content %q", got)
	}

	// Conflicts are refused, and nothing moves.
	w.git("checkout", "-q", "-b", "conflict", "origin/main")
	w.commit("One way", map[string]string{"a.txt": "uno\n"})
	w.push("conflict")
	w.git("fetch", "-q", "origin")
	w.git("checkout", "-q", "-B", "main", "origin/main")
	w.commit("Other way", map[string]string{"a.txt": "eins\n"})
	w.push("main")
	p, err = f.as(f.writer).OpenPull(ctx, "secret", PullCreate{Head: "conflict"})
	if err != nil {
		t.Fatal(err)
	}
	d, err := adm.Pull(ctx, "secret", p.Number)
	if err != nil || d.Mergeability.State != "conflicts" || len(d.Mergeability.Conflicts) != 1 || d.Mergeability.Conflicts[0] != "a.txt" || d.Mergeability.CanMerge {
		t.Errorf("conflicted mergeability: %+v %v", d.Mergeability, err)
	}
	before := w.remoteSHA("main")
	if _, err := adm.MergePull(ctx, "secret", p.Number, PullMerge{Method: "merge"}); !IsConflict(err) || !strings.Contains(err.Error(), "a.txt") {
		t.Errorf("conflicted merge: %v", err)
	}
	if w.remoteSHA("main") != before {
		t.Error("a refused merge moved the base")
	}
	if d, _ := adm.Pull(ctx, "secret", p.Number); d.Status != pull.Open {
		t.Errorf("status after a refused merge: %s", d.Status)
	}
}

func TestPullLineCommentsAndPushes(t *testing.T) {
	f := newFixture(t)
	ctx := f.ctx
	w := newWork(t, f, "secret", map[string]string{"a.txt": "one\ntwo\nthree\n"})
	if _, err := f.as(f.writer).CreateIssue(ctx, "secret", IssueCreate{Title: "Bug"}); err != nil { // SEC-1
		t.Fatal(err)
	}
	if _, err := f.as(f.writer).CreateIssue(ctx, "secret", IssueCreate{Title: "Mentioned"}); err != nil { // SEC-2
		t.Fatal(err)
	}
	w.git("checkout", "-q", "-b", "sec-2-thing")
	w.commit("Edit", map[string]string{"a.txt": "one\n2\nthree\n"})
	w.push("sec-2-thing")
	p, err := f.as(f.writer).OpenPull(ctx, "secret", PullCreate{Head: "sec-2-thing", Description: "Fixes SEC-1."})
	if err != nil {
		t.Fatal(err)
	}
	keep, err := f.as(f.reader).AddPullComment(ctx, "secret", p.Number, PullCommentInput{Body: "keep", Path: "a.txt", Line: 1})
	if err != nil || keep.LineText != "one" {
		t.Fatalf("line comment: %+v %v", keep, err)
	}
	if _, err := f.as(f.reader).AddPullComment(ctx, "secret", p.Number, PullCommentInput{Body: "change", Path: "a.txt", Line: 2}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.as(f.reader).AddPullComment(ctx, "secret", p.Number, PullCommentInput{Body: "x", Path: "a.txt", Line: 9}); !IsInvalid(err) {
		t.Errorf("a line that isn't there: %v", err)
	}

	w.commit("Edit again", map[string]string{"a.txt": "one\ndeux\nthree\n"})
	w.push("sec-2-thing")
	d, err := f.as(f.reader).Pull(ctx, "secret", p.Number)
	if err != nil {
		t.Fatal(err)
	}
	outdated := map[string]bool{}
	for _, c := range d.Comments {
		outdated[c.Body] = c.Outdated
	}
	if outdated["keep"] || !outdated["change"] {
		t.Errorf("outdated after a push: %v", outdated)
	}
	if d.HeadSHA != w.git("rev-parse", "HEAD") {
		t.Errorf("head %s", d.HeadSHA)
	}
	kinds := map[string]int{}
	for _, e := range d.Activity {
		kinds[e.Kind]++
	}
	if kinds[pull.EventPushed] != 1 {
		t.Errorf("activity: %v", kinds)
	}
	if len(d.Issues) != 2 || !d.Issues[0].Closes || d.Issues[1].Closes {
		t.Errorf("linked issues: %+v", d.Issues)
	}
	is, err := f.as(f.reader).Issue(ctx, "secret", 1)
	if err != nil || len(is.PullRequests) != 1 || is.PullRequests[0].ID != p.ID || !is.PullRequests[0].Closes {
		t.Errorf("the issue's requests: %+v %v", is.PullRequests, err)
	}

	// Approvals: the rule blocks until someone who can write approves.
	if _, err := f.as(f.owner).SetPullSettings(ctx, "secret", PullSettings{RequiredApprovals: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.as(f.owner).MergePull(ctx, "secret", p.Number, PullMerge{}); !IsInvalid(err) {
		t.Errorf("merge without approval: %v", err)
	}
	if _, err := f.as(f.admin).ReviewPull(ctx, "secret", p.Number, PullReviewInput{State: "request changes", Body: "no"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.as(f.admin).ReviewPull(ctx, "secret", p.Number, PullReviewInput{State: "approved"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.as(f.owner).MergePull(ctx, "secret", p.Number, PullMerge{Method: "squash"}); err != nil {
		t.Fatalf("merge with approval: %v", err)
	}
	// SEC-2 is only mentioned (by the branch, which started it).
	for n, want := range map[int64]string{1: issue.Done, 2: issue.InProgress} {
		if is, _ := f.as(f.reader).Issue(ctx, "secret", n); is.Status != want {
			t.Errorf("SEC-%d is %s, want %s", n, is.Status, want)
		}
	}
}

// A request whose head is merged by hand and pushed is marked merged.
func TestPullMergedByPush(t *testing.T) {
	f := newFixture(t)
	ctx := f.ctx
	w := newWork(t, f, "secret", map[string]string{"a.txt": "a\n"})
	w.git("checkout", "-q", "-b", "feature")
	w.commit("Feature", map[string]string{"f.txt": "f\n"})
	w.push("feature")
	p, err := f.as(f.writer).OpenPull(ctx, "secret", PullCreate{Head: "feature"})
	if err != nil {
		t.Fatal(err)
	}
	w.git("checkout", "-q", "main")
	w.git("merge", "-q", "--ff-only", "feature")
	w.push("main")
	d, err := f.as(f.writer).Pull(ctx, "secret", p.Number)
	if err != nil || d.Status != pull.Merged || d.MergeMethod != pull.MethodPush {
		t.Errorf("after a hand merge: %s %s %v", d.Status, d.MergeMethod, err)
	}
	// Closing and reopening.
	w.git("checkout", "-q", "-b", "other")
	w.commit("Other", map[string]string{"o.txt": "o\n"})
	w.push("other")
	p, err = f.as(f.writer).OpenPull(ctx, "secret", PullCreate{Head: "other", Draft: true})
	if err != nil || p.Status != pull.Draft {
		t.Fatalf("draft: %+v %v", p, err)
	}
	if _, err := f.as(f.owner).MergePull(ctx, "secret", p.Number, PullMerge{}); !IsInvalid(err) {
		t.Errorf("merging a draft: %v", err)
	}
	for _, st := range []string{"closed", "open", "draft"} {
		if got, err := f.as(f.writer).UpdatePull(ctx, "secret", p.Number, PullUpdate{Status: ptr(st)}); err != nil || got.Status != st {
			t.Errorf("to %s: %+v %v", st, got, err)
		}
	}
}

// Opening, commenting on, reviewing and merging a request are each
// recorded, with the request as the target.
func TestPullChangesAudited(t *testing.T) {
	f := newFixture(t)
	ctx := f.ctx
	w := newWork(t, f, "secret", map[string]string{"a.txt": "one\n"})
	w.git("checkout", "-q", "-b", "audit-me")
	w.commit("Change a", map[string]string{"a.txt": "two\n"})
	w.push("audit-me")

	p, err := f.as(f.writer).OpenPull(ctx, "secret", PullCreate{Head: "audit-me"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.as(f.writer).AddPullComment(ctx, "secret", p.Number, PullCommentInput{Body: "Looks fine."}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.as(f.owner).ReviewPull(ctx, "secret", p.Number, PullReviewInput{State: "approve"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.as(f.owner).MergePull(ctx, "secret", p.Number, PullMerge{Method: "squash", DeleteBranch: true}); err != nil {
		t.Fatal(err)
	}
	target := issueTarget("secret", p.Number)
	want := map[string]string{"pull.open": "writer", "pull.comment.create": "writer", "pull.review": "owner", "pull.merge": "owner"}
	for _, e := range f.auditLog(t) {
		if who, ok := want[e.Action]; ok && e.Target == target && e.Username == who {
			delete(want, e.Action)
		}
	}
	if len(want) != 0 {
		t.Errorf("not recorded: %v", want)
	}
}
