package backend

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/soft-serve/git"
	"github.com/charmbracelet/soft-serve/pkg/hooks"
	"github.com/charmbracelet/soft-serve/pkg/proto"
	"github.com/charmbracelet/soft-serve/pkg/pull"
)

// Merging on the server. Nothing is checked out: `git merge-tree
// --write-tree` (git 2.38 and later) merges two commits into a tree in the
// object store, `git commit-tree` makes the commit, and `git update-ref`
// moves the base branch only if it still points where the merge started,
// so a push that lands in between makes the merge fail rather than be
// lost. After the ref moves, the same path a push takes runs: webhooks,
// issue links, pull requests kept in step, and the last-modified time.

// Errors a merge can fail with. Each is the caller's to fix, not the
// server's.
var (
	// ErrMergeConflict is a merge whose branches change the same lines.
	ErrMergeConflict = errors.New("the branches conflict")
	// ErrNotFastForward is a fast-forward asked for when the base has
	// commits the head doesn't.
	ErrNotFastForward = errors.New("the base has commits the head doesn't, so it can't be fast-forwarded")
	// ErrNothingToMerge is a head the base already has.
	ErrNothingToMerge = errors.New("the base already has everything the head has")
	// ErrRefMoved is a branch that moved since it was looked at, or while
	// merging.
	ErrRefMoved = errors.New("the branch moved")
	// ErrNoBranch is a branch that isn't there.
	ErrNoBranch = errors.New("no such branch")
)

// MergeConflictError lists the files that conflict.
type MergeConflictError struct{ Files []string }

func (e *MergeConflictError) Error() string {
	if len(e.Files) == 0 {
		return ErrMergeConflict.Error()
	}
	return ErrMergeConflict.Error() + ": " + strings.Join(e.Files, ", ")
}

// Unwrap makes errors.Is(err, ErrMergeConflict) true.
func (e *MergeConflictError) Unwrap() error { return ErrMergeConflict }

// MergeCheck is whether head can be merged into base now.
type MergeCheck struct {
	BaseSHA   string
	HeadSHA   string
	MergeBase string
	// UpToDate is set when base already has everything head has.
	UpToDate bool
	// FastForward is set when base has nothing head doesn't, so it can be
	// moved to head.
	FastForward bool
	// Conflicts are the files a merge commit or squash would conflict in.
	Conflicts []string
}

// minMergeGitVersion has `git merge-tree --write-tree`.
var minMergeGitVersion = git.Version{Major: 2, Minor: 38}

// beforeUpdateRef runs just before a merge moves the base; tests use it
// to move the base first.
var beforeUpdateRef = func() {}

// mergeLocks keeps two merges into one repository from running at once in
// this process; update-ref's check covers everyone else.
var mergeLocks sync.Map

func lockRepo(name string) func() {
	mu, _ := mergeLocks.LoadOrStore(name, &sync.Mutex{})
	m := mu.(*sync.Mutex)
	m.Lock()
	return m.Unlock
}

// runGit runs git in dir and returns what it prints and its exit code. An
// error is returned only when git couldn't run, or exited with a code not
// in ok.
func runGit(ctx context.Context, dir string, env []string, ok []int, args ...string) (string, int, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	if env != nil {
		cmd.Env = append(os.Environ(), env...)
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	code := 0
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		code = ee.ExitCode()
	} else if err != nil {
		return "", -1, err
	}
	if code == 0 {
		return out.String(), 0, nil
	}
	for _, c := range ok {
		if c == code {
			return out.String(), code, nil
		}
	}
	if msg := strings.TrimSpace(errb.String()); msg != "" {
		return "", code, fmt.Errorf("git %s: %s", args[0], msg)
	}
	return "", code, fmt.Errorf("git %s: exit status %d", args[0], code)
}

// branchSHA is the commit a branch points at.
func branchSHA(ctx context.Context, dir, branch string) (string, error) {
	out, code, err := runGit(ctx, dir, nil, []int{1, 128}, "rev-parse", "--verify", "-q", "refs/heads/"+branch+"^{commit}")
	if err != nil {
		return "", err
	}
	if code != 0 {
		return "", fmt.Errorf("%w: %s", ErrNoBranch, branch)
	}
	return strings.TrimSpace(out), nil
}

// isAncestor reports whether commit a is in b's history.
func isAncestor(ctx context.Context, dir, a, b string) (bool, error) {
	_, code, err := runGit(ctx, dir, nil, []int{1}, "merge-base", "--is-ancestor", a, b)
	return code == 0, err
}

// BranchSHA is the commit a repository's branch points at.
func (d *Backend) BranchSHA(ctx context.Context, r proto.Repository, branch string) (string, error) {
	gr, err := r.Open()
	if err != nil {
		return "", err
	}
	return branchSHA(ctx, gr.Path, branch)
}

// CheckMerge reports whether head can be merged into base, both branch
// names, without changing anything.
func (d *Backend) CheckMerge(ctx context.Context, r proto.Repository, base, head string) (MergeCheck, error) {
	gr, err := r.Open()
	if err != nil {
		return MergeCheck{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	var c MergeCheck
	if c.BaseSHA, err = branchSHA(ctx, gr.Path, base); err != nil {
		return c, err
	}
	if c.HeadSHA, err = branchSHA(ctx, gr.Path, head); err != nil {
		return c, err
	}
	return c, d.check(ctx, gr.Path, &c)
}

func (d *Backend) check(ctx context.Context, dir string, c *MergeCheck) error {
	out, code, err := runGit(ctx, dir, nil, []int{1}, "merge-base", c.BaseSHA, c.HeadSHA)
	if err != nil {
		return err
	}
	if code == 1 {
		return fmt.Errorf("%w: the branches have no history in common", ErrMergeConflict)
	}
	c.MergeBase = strings.TrimSpace(out)
	c.UpToDate = c.MergeBase == c.HeadSHA
	c.FastForward = c.MergeBase == c.BaseSHA
	if c.UpToDate || c.FastForward {
		return nil
	}
	_, c.Conflicts, err = d.mergeTree(ctx, dir, c.BaseSHA, c.HeadSHA)
	return err
}

// mergeTree merges two commits into a tree, and returns it, or the files
// that conflict.
func (d *Backend) mergeTree(ctx context.Context, dir, base, head string) (string, []string, error) {
	if reason := d.mergeGate(); reason != "" {
		return "", nil, errors.New(reason)
	}
	out, code, err := runGit(ctx, dir, nil, []int{1}, "merge-tree", "--write-tree", "--name-only", "--no-messages", base, head)
	if err != nil {
		return "", nil, err
	}
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	tree := strings.TrimSpace(lines[0])
	if code == 1 {
		var files []string
		for _, l := range lines[1:] {
			if l = strings.TrimSpace(l); l != "" {
				files = append(files, l)
			}
		}
		if len(files) == 0 {
			files = []string{}
		}
		return "", files, nil
	}
	return tree, nil, nil
}

// mergeGate says why merges are off, or "" when git can do them.
func (d *Backend) mergeGate() string {
	v, err := binVersion()
	if err != nil {
		return fmt.Sprintf("cannot determine git version: %v", err)
	}
	if v.Less(minMergeGitVersion) {
		return fmt.Sprintf("git %s is older than %s, which merging on the server needs", v, minMergeGitVersion)
	}
	return ""
}

// MergeOptions describe a merge of one branch into another.
type MergeOptions struct {
	// Base is the branch merged into, and Head the branch merged.
	Base, Head string
	// Method is pull.MethodMerge, MethodSquash or MethodFastForward.
	Method string
	// ExpectHead, if set, is the commit head must be at: what was
	// reviewed.
	ExpectHead string
	// Message is the commit message, for a merge commit or squash.
	Message string
	// OnMerged, if set, runs once the base has moved, before the path a
	// push takes, so that path sees what it recorded.
	OnMerged func(MergeResult) error
}

// MergeResult is what a merge did.
type MergeResult struct {
	Method  string
	OldBase string
	NewBase string
	Head    string
}

// committer is the name and address a merge commit is made under: the
// user's name, at an address that can't be anyone's.
func committer(user proto.User) []string {
	name := "Soft Serve"
	if user != nil {
		name = user.Username()
	}
	email := strings.ToLower(strings.ReplaceAll(name, " ", "-")) + "@soft-serve.invalid"
	return []string{
		"GIT_AUTHOR_NAME=" + name, "GIT_AUTHOR_EMAIL=" + email,
		"GIT_COMMITTER_NAME=" + name, "GIT_COMMITTER_EMAIL=" + email,
	}
}

// Merge merges one branch of a repository into another, as user, and runs
// the path a push takes for the base branch. Access is the caller's to
// check.
func (d *Backend) Merge(ctx context.Context, user proto.User, r proto.Repository, o MergeOptions) (MergeResult, error) {
	if user == nil {
		return MergeResult{}, proto.ErrUnauthorized
	}
	gr, err := r.Open()
	if err != nil {
		return MergeResult{}, err
	}
	defer lockRepo(r.Name())()
	gctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()

	c := MergeCheck{}
	if c.BaseSHA, err = branchSHA(gctx, gr.Path, o.Base); err != nil {
		return MergeResult{}, err
	}
	if c.HeadSHA, err = branchSHA(gctx, gr.Path, o.Head); err != nil {
		return MergeResult{}, err
	}
	if o.ExpectHead != "" && o.ExpectHead != c.HeadSHA {
		return MergeResult{}, fmt.Errorf("%w: %s has new commits", ErrRefMoved, o.Head)
	}
	if err := d.check(gctx, gr.Path, &c); err != nil {
		return MergeResult{}, err
	}
	if c.UpToDate {
		return MergeResult{}, ErrNothingToMerge
	}

	res := MergeResult{Method: o.Method, OldBase: c.BaseSHA, Head: c.HeadSHA}
	env := committer(user)
	switch o.Method {
	case pull.MethodFastForward:
		if !c.FastForward {
			return MergeResult{}, ErrNotFastForward
		}
		res.NewBase = c.HeadSHA
	case pull.MethodMerge, pull.MethodSquash:
		tree, conflicts, err := d.mergeTree(gctx, gr.Path, c.BaseSHA, c.HeadSHA)
		if err != nil {
			return MergeResult{}, err
		}
		if conflicts != nil {
			return MergeResult{}, &MergeConflictError{Files: conflicts}
		}
		args := []string{"commit-tree", "--no-gpg-sign", tree, "-p", c.BaseSHA}
		if o.Method == pull.MethodMerge {
			args = append(args, "-p", c.HeadSHA)
		}
		args = append(args, "-m", o.Message)
		out, _, err := runGit(gctx, gr.Path, env, nil, args...)
		if err != nil {
			return MergeResult{}, err
		}
		res.NewBase = strings.TrimSpace(out)
	default:
		return MergeResult{}, fmt.Errorf("unknown merge method %q", o.Method)
	}

	beforeUpdateRef()
	ref := git.RefsHeads + o.Base
	if _, _, err := runGit(gctx, gr.Path, env, nil, "update-ref", "-m", "merge "+o.Head+" ("+o.Method+")", ref, res.NewBase, c.BaseSHA); err != nil {
		if now, nerr := branchSHA(gctx, gr.Path, o.Base); nerr == nil && now != c.BaseSHA {
			return MergeResult{}, fmt.Errorf("%w: %s changed while merging", ErrRefMoved, o.Base)
		}
		return MergeResult{}, err
	}
	if o.OnMerged != nil {
		if err := o.OnMerged(res); err != nil {
			d.logger.Error("merge: recording it", "repo", r.Name(), "err", err)
		}
	}
	d.AfterServerUpdate(ctx, user, r, hooks.HookArg{RefName: ref, OldSha: c.BaseSHA, NewSha: res.NewBase})
	return res, nil
}

// CommitMessages are the messages of the commits head has that base
// doesn't (any revisions), newest first, up to limit.
func (d *Backend) CommitMessages(ctx context.Context, r proto.Repository, base, head string, limit int) ([]string, error) {
	gr, err := r.Open()
	if err != nil {
		return nil, err
	}
	out, _, err := runGit(ctx, gr.Path, nil, nil, "log", "-z", "--format=%B", fmt.Sprintf("-n%d", limit), base+".."+head, "--")
	if err != nil {
		return nil, err
	}
	var msgs []string
	for _, m := range strings.Split(out, "\x00") {
		if m = strings.TrimSpace(m); m != "" {
			msgs = append(msgs, m)
		}
	}
	return msgs, nil
}

// LineAt is line n (from 1) of a file at a commit, and whether it's there.
func (d *Backend) LineAt(ctx context.Context, r proto.Repository, sha, path string, n int) (string, bool) {
	gr, err := r.Open()
	if err != nil {
		return "", false
	}
	return lineAt(ctx, gr.Path, sha, path, n)
}

func lineAt(ctx context.Context, dir, sha, path string, n int) (string, bool) {
	if n < 1 || strings.HasPrefix(path, "-") {
		return "", false
	}
	out, code, err := runGit(ctx, dir, nil, []int{128}, "cat-file", "blob", sha+":"+path)
	if err != nil || code != 0 {
		return "", false
	}
	lines := strings.Split(out, "\n")
	if n > len(lines) || (n == len(lines) && lines[n-1] == "") {
		return "", false
	}
	return strings.TrimSuffix(lines[n-1], "\r"), true
}
