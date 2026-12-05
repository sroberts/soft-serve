package backend

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"

	"github.com/charmbracelet/soft-serve/git"
	"github.com/charmbracelet/soft-serve/pkg/audit"
	"github.com/charmbracelet/soft-serve/pkg/hooks"
	"github.com/charmbracelet/soft-serve/pkg/proto"
	"github.com/charmbracelet/soft-serve/pkg/sshutils"
	"github.com/charmbracelet/soft-serve/pkg/webhook"
)

var _ hooks.Hooks = (*Backend)(nil)

// PostReceive is called by the git post-receive hook.
//
// It implements Hooks.
func (d *Backend) PostReceive(_ context.Context, _ io.Writer, _ io.Writer, repo string, args []hooks.HookArg) {
	d.logger.Debug("post-receive hook called", "repo", repo, "args", args)
}

// PreReceive is called by the git pre-receive hook.
//
// It implements Hooks.
func (d *Backend) PreReceive(_ context.Context, _ io.Writer, _ io.Writer, repo string, args []hooks.HookArg) {
	d.logger.Debug("pre-receive hook called", "repo", repo, "args", args)
}

// Update is called by the git update hook.
//
// It implements Hooks.
func (d *Backend) Update(ctx context.Context, _ io.Writer, _ io.Writer, repo string, arg hooks.HookArg) {
	d.logger.Debug("update hook called", "repo", repo, "arg", arg)

	user, err := d.pusher(ctx)
	// Every ref update is a change, whoever made it: an anonymous push
	// (with anon-access read-write) is recorded too.
	d.RecordChangeFrom(ctx, pushOrigin(), user, pushAction(arg), repo, pushDetail(arg))
	if err != nil {
		d.logger.Error("error finding user", "err", err)
		return
	}

	// Get repo
	r, err := d.Repository(ctx, repo)
	if err != nil {
		d.logger.Error("error finding repository", "repo", repo, "err", err)
		return
	}

	d.refUpdated(ctx, user, r, arg)
}

// refUpdated is what follows a change to one ref, whoever made it: a push
// (from the update hook, before the ref moves) or the server itself (a
// merge, after it moves): webhooks, issue links, and pull requests kept in
// step.
func (d *Backend) refUpdated(ctx context.Context, user proto.User, r proto.Repository, arg hooks.HookArg) {
	// TODO: run this async
	// This would probably need something like an RPC server to communicate with the hook process.
	if git.IsZeroHash(arg.OldSha) || git.IsZeroHash(arg.NewSha) {
		wh, err := webhook.NewBranchTagEvent(ctx, user, r, arg.RefName, arg.OldSha, arg.NewSha)
		if err != nil {
			d.logger.Error("error creating branch_tag webhook", "err", err)
		} else if err := webhook.SendEvent(ctx, wh); err != nil {
			d.logger.Error("error sending branch_tag webhook", "err", err)
		}
	}
	d.linkIssues(ctx, user, r, arg)
	d.syncPulls(ctx, user, r, arg)

	wh, err := webhook.NewPushEvent(ctx, user, r, arg.RefName, arg.OldSha, arg.NewSha)
	if err != nil {
		d.logger.Error("error creating push webhook", "err", err)
	} else if err := webhook.SendEvent(ctx, wh); err != nil {
		d.logger.Error("error sending push webhook", "err", err)
	}
}

// pusher is the user making a push, from the environment the server gave
// the hook: nil, with an error, when there is none.
func (d *Backend) pusher(ctx context.Context) (proto.User, error) {
	if pubkey := os.Getenv("SOFT_SERVE_PUBLIC_KEY"); pubkey != "" {
		pk, _, err := sshutils.ParseAuthorizedKey(pubkey)
		if err != nil {
			return nil, fmt.Errorf("parse public key: %w", err)
		}
		u, err := d.UserByPublicKey(ctx, pk)
		if err != nil {
			return nil, fmt.Errorf("find user by public key: %w", err)
		}
		return u, nil
	}
	if username := os.Getenv("SOFT_SERVE_USERNAME"); username != "" {
		u, err := d.User(ctx, username)
		if err != nil {
			return nil, fmt.Errorf("find user %q: %w", username, err)
		}
		return u, nil
	}
	return nil, errors.New("no user in the environment")
}

// pushOrigin is where a push came from. A server that predates the audit
// variables only ran hooks for SSH and HTTP pushes; SSH is the one that
// passes a public key.
func pushOrigin() audit.Origin {
	fallback := audit.HTTP
	if os.Getenv("SOFT_SERVE_PUBLIC_KEY") != "" {
		fallback = audit.SSH
	}
	return audit.FromEnviron(fallback)
}

// pushAction names a ref update for the audit log.
func pushAction(arg hooks.HookArg) string {
	switch {
	case git.IsZeroHash(arg.OldSha):
		return "ref.create"
	case git.IsZeroHash(arg.NewSha):
		return "ref.delete"
	}
	return "ref.update"
}

// pushDetail is the ref and the commits it moved between.
func pushDetail(arg hooks.HookArg) string {
	return fmt.Sprintf("%s %s..%s", arg.RefName, shortSha(arg.OldSha), shortSha(arg.NewSha))
}

func shortSha(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

// AfterServerUpdate runs the path a push takes after it changes refs, for
// a change the server made itself, such as a merge: what the update hook
// does for each ref (webhooks, issue links, pull requests), then what the
// post-update hook does. Custom hooks in the repository's hooks/*.d
// directories are not run.
func (d *Backend) AfterServerUpdate(ctx context.Context, user proto.User, r proto.Repository, args ...hooks.HookArg) {
	for _, arg := range args {
		d.refUpdated(ctx, user, r, arg)
	}
	if err := populateLastModified(ctx, d, r.Name()); err != nil {
		d.logger.Error("error populating last-modified", "repo", r.Name(), "err", err)
	}
}

// PostUpdate is called by the git post-update hook.
//
// It implements Hooks.
func (d *Backend) PostUpdate(ctx context.Context, _ io.Writer, _ io.Writer, repo string, args ...string) {
	d.logger.Debug("post-update hook called", "repo", repo, "args", args)

	var wg sync.WaitGroup

	// Populate last-modified file.
	wg.Add(1)
	go func() {
		defer wg.Done()
		if err := populateLastModified(ctx, d, repo); err != nil {
			d.logger.Error("error populating last-modified", "repo", repo, "err", err)
			return
		}
	}()

	wg.Wait()
}

func populateLastModified(ctx context.Context, d *Backend, name string) error {
	var rr *repo
	_rr, err := d.Repository(ctx, name)
	if err != nil {
		return err
	}

	if r, ok := _rr.(*repo); ok {
		rr = r
	} else {
		return proto.ErrRepoNotFound
	}

	r, err := rr.Open()
	if err != nil {
		return err
	}

	c, err := r.LatestCommitTime()
	if err != nil {
		return err
	}

	return rr.writeLastModified(c)
}
