package web

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/charmbracelet/soft-serve/pkg/ops"
	"github.com/charmbracelet/soft-serve/pkg/proto"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The pull request tools. Like the issue tools, some of them change
// things, as the caller, under the same rules as the web pages, the REST
// API and SSH (ops.PullService). They are registered with the issue tools
// (see addIssueTools) and annotated the same way, so whatever gates the
// issue write tools gates these too.

const pullToolsGuide = `
Pull requests: a request asks to merge one branch of a repository into
another. Requests share their repository's numbering with issues, so ICE-13
is either an issue or a pull request. Statuses are open, draft, merged and
closed. Read get_pull_request first: it says whether the request can merge
and what blocks it, and gives diff_base and diff_head to pass to compare_refs
for the changes. Anyone who can read a repository can comment (sign in);
opening, editing and reviewing need write access; merging needs admin
access. "Fixes ICE-12" in a request's description or commits completes the
issue when it merges into the default branch.`

// pullTool adapts an ops call to an MCP tool handler, as opsTool does,
// with the pull requests' access rules in its refusal.
func pullTool[In, Out any](f func(context.Context, In) (Out, error)) mcp.ToolHandlerFor[In, Out] {
	return func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
		out, err := f(ctx, in)
		if err != nil {
			var zero Out
			switch opsStatus(err, false) {
			case http.StatusInternalServerError:
				return nil, zero, errInternal
			case http.StatusForbidden:
				if errors.Is(err, proto.ErrUnauthorized) {
					return nil, zero, mcpError("you don't have the access this needs: reading a repository's pull requests needs read access, commenting a signed-in caller, opening and reviewing write access, and merging admin access")
				}
			}
			return nil, zero, err
		}
		return nil, out, nil
	}
}

// pullRef names a pull request by identifier, or by repository and number.
type pullRef struct {
	ID     string `json:"id,omitempty" jsonschema:"the pull request's identifier, such as ICE-13; or give repo and number instead"`
	Repo   string `json:"repo,omitempty" jsonschema:"repository name, with number, when id is not given"`
	Number int64  `json:"number,omitempty" jsonschema:"the pull request's number in repo"`
}

func (r pullRef) resolve(ctx context.Context, svc ops.PullService) (string, int64, error) {
	if r.ID != "" {
		return svc.FindPull(ctx, r.ID)
	}
	if r.Repo == "" || r.Number < 1 {
		return "", 0, ops.Invalid("give the pull request's id, such as ICE-13, or its repo and number")
	}
	return r.Repo, r.Number, nil
}

type listPullsArgs struct {
	Repo               string   `json:"repo,omitempty" jsonschema:"repository name; every repository you can read when omitted"`
	Status             []string `json:"status,omitempty" jsonschema:"only these statuses: open, draft, merged, closed, or all; open and draft when omitted"`
	Base               string   `json:"base,omitempty" jsonschema:"only requests into this branch"`
	Head               string   `json:"head,omitempty" jsonschema:"only requests from this branch"`
	Author             string   `json:"author,omitempty" jsonschema:"only requests opened by this username; \"me\" for your own"`
	Query              string   `json:"query,omitempty" jsonschema:"only requests whose title, description or head branch contains this, or whose identifier it is"`
	Limit              int      `json:"limit,omitempty" jsonschema:"how many, up to 500; 50 when omitted"`
	Offset             int      `json:"offset,omitempty" jsonschema:"how many to skip, for the next page"`
	IncludeDescription bool     `json:"include_description,omitempty" jsonschema:"include each request's description"`
}

type openPullArgs struct {
	Repo        string `json:"repo" jsonschema:"repository name"`
	Head        string `json:"head" jsonschema:"the branch to merge"`
	Base        string `json:"base,omitempty" jsonschema:"the branch to merge it into; the default branch when omitted"`
	Title       string `json:"title,omitempty" jsonschema:"a short title, up to 256 characters; the head's commit summary when it has one commit, or the branch's name"`
	Description string `json:"description,omitempty" jsonschema:"what it does and why, in Markdown; say \"Fixes ICE-12\" to complete that issue when it merges"`
	Draft       bool   `json:"draft,omitempty" jsonschema:"open it as a draft, which can't merge until it's marked ready"`
}

type updatePullArgs struct {
	pullRef
	Title       *string `json:"title,omitempty" jsonschema:"new title"`
	Description *string `json:"description,omitempty" jsonschema:"new description, in Markdown; replaces the old one"`
	Base        *string `json:"base,omitempty" jsonschema:"a new branch to merge into"`
	Status      *string `json:"status,omitempty" jsonschema:"open (ready for review, or reopen), draft, or closed (without merging)"`
}

type pullCommentArgs struct {
	pullRef
	Body string `json:"body" jsonschema:"the comment, in Markdown"`
	Path string `json:"path,omitempty" jsonschema:"to comment on a line: the file's path, as the head branch has it"`
	Line int    `json:"line,omitempty" jsonschema:"to comment on a line: its number in the file as the head branch has it now, from 1"`
}

type editPullCommentArgs struct {
	pullRef
	CommentID int64  `json:"comment_id" jsonschema:"the comment's id, from get_pull_request"`
	Body      string `json:"body" jsonschema:"the new text, in Markdown"`
}

type reviewPullArgs struct {
	pullRef
	State string `json:"state" jsonschema:"approved, changes_requested or commented"`
	Body  string `json:"body,omitempty" jsonschema:"what you think, in Markdown; needed for commented"`
}

type mergePullArgs struct {
	pullRef
	Method       string `json:"method,omitempty" jsonschema:"merge (a merge commit, the default), squash, or fast_forward"`
	DeleteBranch bool   `json:"delete_branch,omitempty" jsonschema:"delete the head branch once merged"`
	Message      string `json:"message,omitempty" jsonschema:"the commit message for a merge commit or squash; one is written when omitted"`
	ExpectHead   string `json:"expect_head,omitempty" jsonschema:"the head commit you reviewed (head_sha from get_pull_request); the merge is refused if the branch has moved on"`
}

func addPullTools(s *mcp.Server, b *browser, writes bool) {
	svc := b.service()

	mcp.AddTool(s, &mcp.Tool{
		Name: "list_pull_requests",
		Description: "List pull requests, recently updated first: in one repository, or with no repo, every repository you can read. " +
			"Only open and draft ones unless you give statuses. Returns the page and the total that match.",
		Annotations: readOnly("List pull requests"),
	}, pullTool(func(ctx context.Context, in listPullsArgs) (ops.PullList, error) {
		return svc.ListPulls(ctx, ops.PullQuery{
			Repo: in.Repo, Status: in.Status, Base: in.Base, Head: in.Head, Author: in.Author, Query: in.Query,
			Limit: in.Limit, Offset: in.Offset, Description: in.IncludeDescription,
		})
	}))

	mcp.AddTool(s, &mcp.Tool{
		Name: "get_pull_request",
		Description: "Get one pull request in full: description, whether it can merge and what blocks it, reviews, comments (with their ids; " +
			"line comments have a path, a line and whether they're outdated), activity, and the issues it mentions. " +
			"For its changes, call compare_refs with its diff_base and diff_head.",
		Annotations: readOnly("Get pull request"),
	}, pullTool(func(ctx context.Context, in pullRef) (ops.PullDetail, error) {
		repo, n, err := in.resolve(ctx, svc)
		if err != nil {
			return ops.PullDetail{}, err
		}
		return svc.Pull(ctx, repo, n)
	}))

	if writes {
		addPullWriteTools(s, svc)
	}
}

// addPullWriteTools registers the pull request tools that change
// something, which the server offers only when MCP writes are on.
func addPullWriteTools(s *mcp.Server, svc *ops.Local) {
	mcp.AddTool(s, &mcp.Tool{
		Name:        "open_pull_request",
		Description: "Open a pull request to merge one branch of a repository into another (the default branch unless you name a base). Returns it with its identifier, such as ICE-13. Needs write access.",
		Annotations: writeTool("Open pull request", false),
	}, pullTool(func(ctx context.Context, in openPullArgs) (ops.Pull, error) {
		return svc.OpenPull(ctx, in.Repo, ops.PullCreate{Head: in.Head, Base: in.Base, Title: in.Title, Description: in.Description, Draft: in.Draft})
	}))

	mcp.AddTool(s, &mcp.Tool{
		Name: "update_pull_request",
		Description: "Change a pull request: only the fields you give change, and each change is recorded in its activity. " +
			"Use status to mark a draft ready (open), make it a draft, close it without merging, or reopen it. Needs write access.",
		Annotations: writeTool("Update pull request", false),
	}, pullTool(func(ctx context.Context, in updatePullArgs) (ops.Pull, error) {
		repo, n, err := in.resolve(ctx, svc)
		if err != nil {
			return ops.Pull{}, err
		}
		return svc.UpdatePull(ctx, repo, n, ops.PullUpdate{Title: in.Title, Description: in.Description, Base: in.Base, Status: in.Status})
	}))

	mcp.AddTool(s, &mcp.Tool{
		Name:        "comment_on_pull_request",
		Description: "Add a comment to a pull request, in Markdown; with a path and line, on that line of the file as the head branch has it now. Needs read access and a signed-in caller.",
		Annotations: writeTool("Comment on pull request", false),
	}, pullTool(func(ctx context.Context, in pullCommentArgs) (ops.PullComment, error) {
		repo, n, err := in.resolve(ctx, svc)
		if err != nil {
			return ops.PullComment{}, err
		}
		return svc.AddPullComment(ctx, repo, n, ops.PullCommentInput{Body: in.Body, Path: in.Path, Line: in.Line})
	}))

	mcp.AddTool(s, &mcp.Tool{
		Name:        "edit_pull_request_comment",
		Description: "Replace a pull request comment's text. Only its author or a repository admin can.",
		Annotations: writeTool("Edit pull request comment", false),
	}, pullTool(func(ctx context.Context, in editPullCommentArgs) (ops.PullComment, error) {
		repo, n, err := in.resolve(ctx, svc)
		if err != nil {
			return ops.PullComment{}, err
		}
		return svc.UpdatePullComment(ctx, repo, n, in.CommentID, in.Body)
	}))

	mcp.AddTool(s, &mcp.Tool{
		Name: "review_pull_request",
		Description: "Review a pull request: approve it, ask for changes, or comment as a review. You can't approve or ask for changes on one you opened. " +
			"When the repository requires approvals, only approvals from people with write access count. Needs write access.",
		Annotations: writeTool("Review pull request", false),
	}, pullTool(func(ctx context.Context, in reviewPullArgs) (ops.PullReview, error) {
		repo, n, err := in.resolve(ctx, svc)
		if err != nil {
			return ops.PullReview{}, err
		}
		return svc.ReviewPull(ctx, repo, n, ops.PullReviewInput{State: in.State, Body: in.Body})
	}))

	mcp.AddTool(s, &mcp.Tool{
		Name: "merge_pull_request",
		Description: "Merge a pull request on the server, with a merge commit, a squash or a fast-forward, and optionally delete its branch. " +
			"It's refused if the branches conflict, the base moved while merging, or the repository's approval rule isn't met. " +
			"This changes the base branch for everyone. Needs admin access.",
		Annotations: writeTool("Merge pull request", true),
	}, pullTool(func(ctx context.Context, in mergePullArgs) (ops.Pull, error) {
		repo, n, err := in.resolve(ctx, svc)
		if err != nil {
			return ops.Pull{}, err
		}
		return svc.MergePull(ctx, repo, n, ops.PullMerge{Method: in.Method, DeleteBranch: in.DeleteBranch, Message: in.Message, ExpectHead: in.ExpectHead})
	}))
}

// pullReadToolNames are the pull request tools that only read, which are
// always there, and pullWriteToolNames the ones that change something,
// which are there only when MCP writes are on.
var (
	pullReadToolNames  = strings.Fields("list_pull_requests get_pull_request")
	pullWriteToolNames = strings.Fields("open_pull_request update_pull_request comment_on_pull_request edit_pull_request_comment review_pull_request merge_pull_request")
)
