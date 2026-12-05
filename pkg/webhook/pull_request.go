package webhook

import (
	"context"
	"time"

	"github.com/charmbracelet/soft-serve/pkg/config"
	"github.com/charmbracelet/soft-serve/pkg/db"
	"github.com/charmbracelet/soft-serve/pkg/proto"
	"github.com/charmbracelet/soft-serve/pkg/store"
)

// PullRequestEvent is a pull request event.
type PullRequestEvent struct {
	Common

	// Action is what happened to the pull request.
	Action PullRequestEventAction `json:"action" url:"action"`
	// PullRequest is the request as it is now.
	PullRequest PullRequest `json:"pull_request" url:"pull_request"`
	// Review is the review, for a reviewed event.
	Review *PullRequestReview `json:"review,omitempty" url:"review,omitempty"`
}

// PullRequestEventAction is a pull request event action.
type PullRequestEventAction string

const (
	// PullRequestEventOpened is a pull request opened event.
	PullRequestEventOpened PullRequestEventAction = "opened"
	// PullRequestEventUpdated is a pull request whose title, description,
	// base or draft state changed, or whose head branch was pushed.
	PullRequestEventUpdated PullRequestEventAction = "updated"
	// PullRequestEventReviewed is a pull request someone reviewed.
	PullRequestEventReviewed PullRequestEventAction = "reviewed"
	// PullRequestEventMerged is a pull request merged.
	PullRequestEventMerged PullRequestEventAction = "merged"
	// PullRequestEventClosed is a pull request closed without merging.
	PullRequestEventClosed PullRequestEventAction = "closed"
	// PullRequestEventReopened is a closed pull request opened again.
	PullRequestEventReopened PullRequestEventAction = "reopened"
)

// PullRequest is a pull request in an event.
type PullRequest struct {
	// ID is the request's identifier, such as ICE-13.
	ID          string `json:"id" url:"id"`
	Number      int64  `json:"number" url:"number"`
	Title       string `json:"title" url:"title"`
	Description string `json:"description" url:"description"`
	// Status is open, draft, merged or closed.
	Status string `json:"status" url:"status"`
	// Base is the branch it merges into, and Head the branch it merges.
	Base    string `json:"base" url:"base"`
	Head    string `json:"head" url:"head"`
	HeadSHA string `json:"head_sha" url:"head_sha"`
	// MergeSHA is the base branch's commit after the merge, and
	// MergeMethod how it was merged: merge, squash, fast_forward or push.
	MergeSHA    string    `json:"merge_sha,omitempty" url:"merge_sha,omitempty"`
	MergeMethod string    `json:"merge_method,omitempty" url:"merge_method,omitempty"`
	Author      string    `json:"author,omitempty" url:"author,omitempty"`
	CreatedAt   time.Time `json:"created_at" url:"created_at"`
	UpdatedAt   time.Time `json:"updated_at" url:"updated_at"`
}

// PullRequestReview is a review in an event.
type PullRequestReview struct {
	Reviewer string `json:"reviewer" url:"reviewer"`
	// State is approved, changes_requested or commented.
	State     string `json:"state" url:"state"`
	Body      string `json:"body" url:"body"`
	CommitSHA string `json:"commit_sha" url:"commit_sha"`
}

// NewPullRequestEvent makes a pull request event.
func NewPullRequestEvent(ctx context.Context, user proto.User, repo proto.Repository, action PullRequestEventAction, pr PullRequest, review *PullRequestReview) (PullRequestEvent, error) {
	payload := PullRequestEvent{
		Action:      action,
		PullRequest: pr,
		Review:      review,
		Common: Common{
			EventType: EventPullRequest,
			Repository: Repository{
				ID:          repo.ID(),
				Name:        repo.Name(),
				Description: repo.Description(),
				ProjectName: repo.ProjectName(),
				Private:     repo.IsPrivate(),
				CreatedAt:   repo.CreatedAt(),
				UpdatedAt:   repo.UpdatedAt(),
			},
		},
	}
	if user != nil {
		payload.Sender = User{ID: user.ID(), Username: user.Username()}
	}

	cfg := config.FromContext(ctx)
	payload.Repository.HTTPURL = repoURL(cfg.HTTP.PublicURL, repo.Name())
	payload.Repository.SSHURL = repoURL(cfg.SSH.PublicURL, repo.Name())
	payload.Repository.GitURL = repoURL(cfg.Git.PublicURL, repo.Name())

	dbx := db.FromContext(ctx)
	datastore := store.FromContext(ctx)
	owner, err := datastore.GetUserByID(ctx, dbx, repo.UserID())
	if err != nil {
		return PullRequestEvent{}, db.WrapError(err)
	}
	payload.Repository.Owner.ID = owner.ID
	payload.Repository.Owner.Username = owner.Username
	payload.Repository.DefaultBranch, _ = getDefaultBranch(repo)

	return payload, nil
}
