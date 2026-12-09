package web

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/charmbracelet/soft-serve/pkg/ops"
)

// Pull requests in the REST API:
//
//	GET    /v1/pulls                                  requests in every readable repository
//	GET    /v1/pulls/ID                               one request in full, by identifier (ICE-13)
//	PATCH  /v1/pulls/ID                               change it: title, description, base, status
//	POST   /v1/pulls/ID/comments                      comment on it, or on a line: {"body", "path", "line"}
//	PATCH  /v1/pulls/ID/comments/CID                  change a comment
//	DELETE /v1/pulls/ID/comments/CID                  delete a comment
//	POST   /v1/pulls/ID/reviews                       review it: {"state": "approved", "body"}
//	POST   /v1/pulls/ID/merge                         merge it: {"method", "delete_branch", "expect_head"}
//
//	GET    /v1/repos/NAME/-/pulls                     a repository's requests
//	POST   /v1/repos/NAME/-/pulls                     open one: {"head", "base", "title", "description", "draft"}
//	GET    /v1/repos/NAME/-/pulls/N                   and the same routes as above, by number
//	GET    /v1/repos/NAME/-/pull-settings             the repository's merge rule
//	PATCH  /v1/repos/NAME/-/pull-settings             change it: {"required_approvals": 1}
//
// Lists take status (open, draft, merged, closed or all; repeated or
// comma-separated), base, head, author (a username or "me"), q, limit,
// offset, and description=true to include descriptions. Open and draft
// requests are listed by default.

// pullService is the pull request side of an ops service.
func (c opsCall) pullService() (ops.PullService, bool) {
	s, ok := c.svc.(ops.PullService)
	if !ok {
		writeAPIError(c.w, http.StatusNotImplemented, "pull requests aren't available here")
	}
	return s, ok
}

// pulls answers the pull request routes under a repository.
func (c opsCall) pulls(repo, action string) {
	svc, ok := c.pullService()
	if !ok {
		return
	}
	ctx := c.r.Context()
	switch {
	case action == "pulls":
		switch c.r.Method {
		case http.MethodGet, http.MethodHead:
			q := pullQuery(c.r.URL.Query())
			q.Repo = repo
			l, err := svc.ListPulls(ctx, q)
			c.reply(http.StatusOK, l, err)
		case http.MethodPost:
			var in ops.PullCreate
			if c.decode(&in) {
				p, err := svc.OpenPull(ctx, repo, in)
				c.reply(http.StatusCreated, p, err)
			}
		default:
			c.notAllowed(http.MethodGet, http.MethodHead, http.MethodPost)
		}
	case strings.HasPrefix(action, "pulls/"):
		parts := strings.Split(strings.TrimPrefix(action, "pulls/"), "/")
		n, err := strconv.ParseInt(strings.TrimPrefix(parts[0], "#"), 10, 64)
		if err != nil || n < 1 {
			c.fail(ops.Invalid("invalid pull request number: %q", parts[0]))
			return
		}
		c.pull(svc, repo, n, parts[1:])
	case action == "pull-settings":
		switch c.r.Method {
		case http.MethodGet, http.MethodHead:
			s, err := svc.PullSettings(ctx, repo)
			c.reply(http.StatusOK, s, err)
		case http.MethodPatch:
			var in ops.PullSettings
			if c.decode(&in) {
				s, err := svc.SetPullSettings(ctx, repo, in)
				c.reply(http.StatusOK, s, err)
			}
		default:
			c.notAllowed(http.MethodGet, http.MethodHead, http.MethodPatch)
		}
	default:
		writeAPIError(c.w, http.StatusNotFound, "not found")
	}
}

// pull answers the routes under one request.
func (c opsCall) pull(svc ops.PullService, repo string, n int64, parts []string) {
	ctx := c.r.Context()
	switch {
	case len(parts) == 0:
		switch c.r.Method {
		case http.MethodGet, http.MethodHead:
			d, err := svc.Pull(ctx, repo, n)
			c.reply(http.StatusOK, d, err)
		case http.MethodPatch:
			var u ops.PullUpdate
			if c.decode(&u) {
				p, err := svc.UpdatePull(ctx, repo, n, u)
				c.reply(http.StatusOK, p, err)
			}
		default:
			c.notAllowed(http.MethodGet, http.MethodHead, http.MethodPatch)
		}
	case len(parts) == 1 && parts[0] == "comments":
		var in ops.PullCommentInput
		if c.allow(http.MethodPost) && c.decode(&in) {
			cm, err := svc.AddPullComment(ctx, repo, n, in)
			c.reply(http.StatusCreated, cm, err)
		}
	case len(parts) == 2 && parts[0] == "comments":
		id, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil {
			c.fail(ops.Invalid("invalid comment ID: %q", parts[1]))
			return
		}
		switch c.r.Method {
		case http.MethodPatch:
			var body struct {
				Body string `json:"body"`
			}
			if c.decode(&body) {
				cm, err := svc.UpdatePullComment(ctx, repo, n, id, body.Body)
				c.reply(http.StatusOK, cm, err)
			}
		case http.MethodDelete:
			c.done(svc.DeletePullComment(ctx, repo, n, id))
		default:
			c.notAllowed(http.MethodPatch, http.MethodDelete)
		}
	case len(parts) == 1 && parts[0] == "reviews":
		var in ops.PullReviewInput
		if c.allow(http.MethodPost) && c.decode(&in) {
			v, err := svc.ReviewPull(ctx, repo, n, in)
			c.reply(http.StatusCreated, v, err)
		}
	case len(parts) == 1 && parts[0] == "merge":
		var in ops.PullMerge
		if c.allow(http.MethodPost) && c.decode(&in) {
			p, err := svc.MergePull(ctx, repo, n, in)
			c.reply(http.StatusOK, p, err)
		}
	default:
		writeAPIError(c.w, http.StatusNotFound, "not found")
	}
}

// servePullsByID answers /v1/pulls: the list across repositories, and
// requests by identifier. rest is the path after /v1/pulls.
func servePullsByID(w http.ResponseWriter, r *http.Request, svc *ops.Local, anonymous bool, rest string) {
	c := opsCall{w: w, r: r, svc: svc, anonymous: anonymous}
	if rest == "" {
		if c.allow(http.MethodGet, http.MethodHead) {
			l, err := svc.ListPulls(r.Context(), pullQuery(r.URL.Query()))
			c.reply(http.StatusOK, l, err)
		}
		return
	}
	parts := strings.Split(rest, "/")
	repo, n, err := svc.FindPull(r.Context(), parts[0])
	if err != nil {
		c.fail(err)
		return
	}
	c.pull(svc, repo, n, parts[1:])
}

// pullQuery reads a list's filters from a query string.
func pullQuery(q url.Values) ops.PullQuery {
	var status []string
	for _, v := range q["status"] {
		for _, s := range strings.Split(v, ",") {
			if s = strings.TrimSpace(s); s != "" {
				status = append(status, s)
			}
		}
	}
	limit, _ := strconv.Atoi(q.Get("limit"))
	offset, _ := strconv.Atoi(q.Get("offset"))
	return ops.PullQuery{
		Status: status, Base: q.Get("base"), Head: q.Get("head"), Author: q.Get("author"), Query: q.Get("q"),
		Limit: limit, Offset: offset, Description: q.Get("description") == "true",
	}
}
