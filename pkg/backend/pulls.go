package backend

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"github.com/charmbracelet/soft-serve/git"
	"github.com/charmbracelet/soft-serve/pkg/access"
	"github.com/charmbracelet/soft-serve/pkg/db"
	"github.com/charmbracelet/soft-serve/pkg/hooks"
	"github.com/charmbracelet/soft-serve/pkg/issue"
	"github.com/charmbracelet/soft-serve/pkg/proto"
	"github.com/charmbracelet/soft-serve/pkg/pull"
	"github.com/charmbracelet/soft-serve/pkg/webhook"
)

// maxPullCommits bounds how many of a request's commits are read for issue
// mentions.
const maxPullCommits = 200

// syncPulls keeps pull requests in step with a change to a branch:
//
//   - a push to a request's head branch records the new head, marks line
//     comments outdated when their line changed, and finds the issues the
//     new commits mention;
//   - a push to a request's base branch that brings in all of its head
//     marks it merged, as when someone merges by hand and pushes.
func (d *Backend) syncPulls(ctx context.Context, user proto.User, r proto.Repository, arg hooks.HookArg) {
	branch, ok := strings.CutPrefix(arg.RefName, git.RefsHeads)
	if !ok || git.IsZeroHash(arg.NewSha) {
		return
	}
	h := db.FromContext(ctx)
	if h == nil {
		return
	}
	gr, err := r.Open()
	if err != nil {
		d.logger.Error("pulls: opening repository", "repo", r.Name(), "err", err)
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	heads, err := pull.Active(ctx, h, r.ID(), branch, "")
	if err != nil {
		d.logger.Error("pulls: finding requests from a branch", "repo", r.Name(), "branch", branch, "err", err)
	}
	for _, p := range heads {
		if p.HeadSHA != arg.NewSha {
			d.pullPushed(ctx, h, gr.Path, user, r, p, arg.NewSha)
		}
	}

	into, err := pull.ActiveInto(ctx, h, r.ID(), branch)
	if err != nil {
		d.logger.Error("pulls: finding requests into a branch", "repo", r.Name(), "branch", branch, "err", err)
	}
	for _, p := range into {
		head := p.HeadSHA
		if now, err := branchSHA(ctx, gr.Path, p.HeadBranch); err == nil {
			head = now
		}
		if head == "" {
			continue
		}
		if in, err := isAncestor(ctx, gr.Path, head, arg.NewSha); err != nil || !in {
			continue
		}
		p.Status, p.MergeMethod, p.MergeSHA, p.BaseSHA, p.HeadSHA = pull.Merged, pull.MethodPush, arg.NewSha, arg.OldSha, head
		p.MergedByID = userID(user)
		err := h.TransactionContext(ctx, func(tx *db.Tx) error {
			if err := pull.Update(ctx, tx, p); err != nil {
				return err
			}
			return pull.Log(ctx, tx, p.ID, userID(user), pull.EventMerged, "", pull.MethodPush)
		})
		if err != nil {
			d.logger.Error("pulls: marking merged", "pull", p.Identifier(), "err", err)
			continue
		}
		d.ClosePullIssues(ctx, user, r, p)
		d.SendPullEvent(ctx, user, r, p, webhook.PullRequestEventMerged, nil)
	}
}

func userID(u proto.User) sql.NullInt64 {
	if u == nil {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: u.ID(), Valid: true}
}

// pullPushed records a new head for a request.
func (d *Backend) pullPushed(ctx context.Context, h *db.DB, dir string, user proto.User, r proto.Repository, p pull.Row, sha string) {
	old := p.HeadSHA
	p.HeadSHA = sha
	comments, err := pull.Comments(ctx, h, p.ID)
	if err != nil {
		d.logger.Error("pulls: reading comments", "pull", p.Identifier(), "err", err)
	}
	var outdated []int64
	for _, c := range comments {
		if c.Path == "" || c.Outdated {
			continue
		}
		if text, ok := lineAt(ctx, dir, sha, c.Path, c.Line); !ok || text != c.LineText {
			outdated = append(outdated, c.ID)
		}
	}
	msgs, _ := d.CommitMessages(ctx, r, git.RefsHeads+p.BaseBranch, sha, maxPullCommits)
	err = h.TransactionContext(ctx, func(tx *db.Tx) error {
		if err := pull.Update(ctx, tx, p); err != nil {
			return err
		}
		if err := pull.Log(ctx, tx, p.ID, userID(user), pull.EventPushed, old, sha); err != nil {
			return err
		}
		for _, id := range outdated {
			if err := pull.SetOutdated(ctx, tx, id); err != nil {
				return err
			}
		}
		links, err := pull.FindLinks(ctx, tx, p.RepoID, p.Key, p.HeadBranch, append([]string{p.Title, p.Description}, msgs...)...)
		if err != nil {
			return err
		}
		return pull.SetIssueLinks(ctx, tx, p.ID, links)
	})
	if err != nil {
		d.logger.Error("pulls: recording a push", "pull", p.Identifier(), "err", err)
		return
	}
	d.SendPullEvent(ctx, user, r, p, webhook.PullRequestEventUpdated, nil)
}

// DefaultBranch is a repository's default branch, or "" for none.
func (d *Backend) DefaultBranch(ctx context.Context, r proto.Repository) string {
	gr, err := r.Open()
	if err != nil {
		return ""
	}
	out, err := gitCmd(ctx, gr.Path, "symbolic-ref", "-q", "HEAD")
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(strings.TrimSpace(out), git.RefsHeads)
}

// ClosePullIssues completes the issues a merged request says it fixes,
// when it merged into the default branch, as a commit saying so would.
func (d *Backend) ClosePullIssues(ctx context.Context, user proto.User, r proto.Repository, p pull.Row) {
	if user == nil || p.BaseBranch != d.DefaultBranch(ctx, r) {
		return
	}
	if !user.IsAdmin() && d.AccessLevelForUser(ctx, r.Name(), user) < access.ReadWriteAccess {
		return
	}
	h := db.FromContext(ctx)
	links, err := pull.Issues(ctx, h, p.ID)
	if err != nil {
		d.logger.Error("pulls: reading linked issues", "pull", p.Identifier(), "err", err)
		return
	}
	for _, l := range links {
		if !l.Closes || issue.IsClosed(l.Status) {
			continue
		}
		err := h.TransactionContext(ctx, func(tx *db.Tx) error {
			row, err := issue.ByID(ctx, tx, l.IssueID)
			if err != nil {
				return err
			}
			from := row.Status
			row.Status = issue.Done
			if err := issue.Update(ctx, tx, row, true); err != nil {
				return err
			}
			return issue.Log(ctx, tx, row.ID, userID(user), issue.EventStatus, from, issue.Done)
		})
		if err != nil {
			d.logger.Error("pulls: closing an issue", "pull", p.Identifier(), "issue", issue.FormatID(l.Key, l.Number), "err", err)
		}
	}
}

// SendPullEvent sends a pull request webhook event, logging any failure:
// a webhook never stops the change it reports.
func (d *Backend) SendPullEvent(ctx context.Context, user proto.User, r proto.Repository, p pull.Row, action webhook.PullRequestEventAction, v *pull.Review) {
	pr := webhook.PullRequest{
		ID: p.Identifier(), Number: p.Number, Title: p.Title, Description: p.Description, Status: p.Status,
		Base: p.BaseBranch, Head: p.HeadBranch, HeadSHA: p.HeadSHA, MergeSHA: p.MergeSHA, MergeMethod: p.MergeMethod,
		Author: p.Creator.String, CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt,
	}
	var review *webhook.PullRequestReview
	if v != nil {
		review = &webhook.PullRequestReview{Reviewer: v.Reviewer.String, State: v.State, Body: v.Body, CommitSHA: v.CommitSHA}
	}
	ev, err := webhook.NewPullRequestEvent(ctx, user, r, action, pr, review)
	if err != nil {
		d.logger.Error("error creating pull_request webhook", "err", err)
		return
	}
	if err := webhook.SendEvent(ctx, ev); err != nil {
		d.logger.Error("error sending pull_request webhook", "err", err)
	}
}
