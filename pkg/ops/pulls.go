package ops

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"charm.land/log/v2"
	"github.com/charmbracelet/soft-serve/git"
	"github.com/charmbracelet/soft-serve/pkg/access"
	"github.com/charmbracelet/soft-serve/pkg/backend"
	"github.com/charmbracelet/soft-serve/pkg/db"
	"github.com/charmbracelet/soft-serve/pkg/issue"
	"github.com/charmbracelet/soft-serve/pkg/proto"
	"github.com/charmbracelet/soft-serve/pkg/pull"
	"github.com/charmbracelet/soft-serve/pkg/webhook"
)

// PullService is pull requests between a repository's branches. Anyone who
// can read a repository can read its requests, and when signed in, comment
// on them. Opening, editing, closing and reviewing need read-write access;
// merging needs admin access, as does the rule for how many approvals a
// merge needs. Requests are numbered with the repository's issues, so
// ICE-13 is one or the other.
type PullService interface {
	// ListPulls lists pull requests in one repository, or with no
	// repository in q, every repository the actor can read.
	ListPulls(ctx context.Context, q PullQuery) (PullList, error)
	// Pull is one request in full: whether it can merge, its comments,
	// reviews, activity and the issues it mentions.
	Pull(ctx context.Context, repo string, number int64) (PullDetail, error)
	// FindPull finds the repository and number of an identifier such as
	// ICE-13.
	FindPull(ctx context.Context, id string) (repo string, number int64, err error)
	// OpenPull opens a request to merge one branch into another.
	OpenPull(ctx context.Context, repo string, c PullCreate) (Pull, error)
	// UpdatePull changes the fields set in u, and logs each change. Its
	// status moves between open and draft, closes it, or reopens it.
	UpdatePull(ctx context.Context, repo string, number int64, u PullUpdate) (Pull, error)
	// AddPullComment comments on a request, or with a path and line, on a
	// line of its diff as the head has it now.
	AddPullComment(ctx context.Context, repo string, number int64, c PullCommentInput) (PullComment, error)
	// UpdatePullComment changes a comment. Only its author, or one of the
	// repository's admins, can.
	UpdatePullComment(ctx context.Context, repo string, number, id int64, body string) (PullComment, error)
	// DeletePullComment deletes a comment, under the same rule.
	DeletePullComment(ctx context.Context, repo string, number, id int64) error
	// ReviewPull approves a request, asks for changes, or comments as a
	// review. Nobody can approve or ask for changes on their own request.
	ReviewPull(ctx context.Context, repo string, number int64, v PullReviewInput) (PullReview, error)
	// MergePull merges a request on the server.
	MergePull(ctx context.Context, repo string, number int64, m PullMerge) (Pull, error)
	// PullSettings are a repository's rules for requests.
	PullSettings(ctx context.Context, repo string) (PullSettings, error)
	// SetPullSettings changes them.
	SetPullSettings(ctx context.Context, repo string, s PullSettings) (PullSettings, error)
}

var _ PullService = (*Local)(nil)

// Pull is a pull request, as lists show it.
type Pull struct {
	// ID is the request's identifier, such as ICE-13.
	ID     string `json:"id"`
	Repo   string `json:"repo"`
	Number int64  `json:"number"`
	Title  string `json:"title"`
	// Status is open, draft, merged or closed.
	Status string `json:"status"`
	// Base is the branch it merges into; Head the branch it merges, and
	// HeadSHA the commit it was last seen at.
	Base    string `json:"base"`
	Head    string `json:"head"`
	HeadSHA string `json:"head_sha,omitempty"`
	Author  string `json:"author,omitempty"`
	// Description is left out of lists unless asked for.
	Description string `json:"description,omitempty"`
	// CommentCount counts general and line comments. Approvals and
	// ChangesRequested count reviewers whose latest verdict is that, among
	// those who can still write to the repository.
	CommentCount     int `json:"comment_count"`
	Approvals        int `json:"approvals"`
	ChangesRequested int `json:"changes_requested"`
	// MergeSHA is the base's commit after the merge, MergeMethod how it
	// was merged (merge, squash, fast_forward, or push when it was merged
	// by hand and pushed), and MergedBy who did it.
	MergeSHA    string     `json:"merge_sha,omitempty"`
	MergeMethod string     `json:"merge_method,omitempty"`
	MergedBy    string     `json:"merged_by,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
	MergedAt    *time.Time `json:"merged_at,omitempty"`
	ClosedAt    *time.Time `json:"closed_at,omitempty"`
}

// PullDetail is a request in full.
type PullDetail struct {
	Pull
	// DiffBase and DiffHead are what to compare to see the request's
	// changes (GET /v1/repos/NAME/-/compare?base=&head=, or the
	// compare_refs tool): the branches while it's open, and the commits it
	// merged once it's merged.
	DiffBase string `json:"diff_base"`
	DiffHead string `json:"diff_head"`
	// HeadMissing is set when the head branch is gone.
	HeadMissing bool `json:"head_missing,omitempty"`
	// Mergeability is whether it can merge now, and whether the actor can
	// merge it; only for open and draft requests.
	Mergeability      *PullMergeability `json:"mergeability,omitempty"`
	RequiredApprovals int               `json:"required_approvals"`
	Comments          []PullComment     `json:"comments"`
	Reviews           []PullReview      `json:"reviews"`
	Activity          []PullEvent       `json:"activity"`
	Issues            []PullIssue       `json:"issues"`
}

// PullMergeability is whether a request can merge now.
type PullMergeability struct {
	// State is clean (a merge commit or squash works), conflicts,
	// up_to_date (the base has it all already) or missing_branch.
	State string `json:"state"`
	// FastForward is set when the base has nothing the head doesn't.
	FastForward bool     `json:"fast_forward"`
	Conflicts   []string `json:"conflicts,omitempty"`
	BaseSHA     string   `json:"base_sha,omitempty"`
	HeadSHA     string   `json:"head_sha,omitempty"`
	// Methods are the merge methods that would work now.
	Methods []string `json:"methods"`
	// CanMerge is whether the actor can merge it now; Blockers say why
	// not, when they can't.
	CanMerge bool     `json:"can_merge"`
	Blockers []string `json:"blockers,omitempty"`
}

// PullComment is a comment on a request. A line comment has Path and Line
// (in the file as the head had it at CommitSHA) and the line's text then;
// Outdated is set once a later push changed that line.
type PullComment struct {
	ID        int64     `json:"id"`
	Author    string    `json:"author,omitempty"`
	Body      string    `json:"body"`
	Path      string    `json:"path,omitempty"`
	Line      int       `json:"line,omitempty"`
	CommitSHA string    `json:"commit_sha,omitempty"`
	LineText  string    `json:"line_text,omitempty"`
	Outdated  bool      `json:"outdated,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	Edited    bool      `json:"edited"`
}

// PullReview is a review: approved, changes_requested or commented, at a
// commit.
type PullReview struct {
	ID        int64     `json:"id"`
	Reviewer  string    `json:"reviewer,omitempty"`
	State     string    `json:"state"`
	Body      string    `json:"body,omitempty"`
	CommitSHA string    `json:"commit_sha"`
	CreatedAt time.Time `json:"created_at"`
}

// PullEvent is a change in a request's activity: Kind is created, title,
// description, base, status, pushed, merged or branch_deleted, and From and
// To are the values before and after.
type PullEvent struct {
	Actor     string    `json:"actor,omitempty"`
	Kind      string    `json:"kind"`
	From      string    `json:"from,omitempty"`
	To        string    `json:"to,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// PullIssue is an issue a request mentions. Closes is set when it says it
// fixes it, which completes the issue when the request merges into the
// default branch.
type PullIssue struct {
	ID     string `json:"id"`
	Number int64  `json:"number"`
	Title  string `json:"title"`
	Status string `json:"status"`
	Closes bool   `json:"closes"`
}

// IssuePull is a pull request that mentions an issue.
type IssuePull struct {
	ID     string `json:"id"`
	Number int64  `json:"number"`
	Title  string `json:"title"`
	Status string `json:"status"`
	Closes bool   `json:"closes"`
}

// PullQuery selects pull requests.
type PullQuery struct {
	// Repo is the repository; every readable one when empty.
	Repo string `json:"repo,omitempty"`
	// Status, if any, are the statuses to include: open, draft, merged,
	// closed, or all. Open and draft requests are listed without it.
	Status []string `json:"status,omitempty"`
	// Base and Head are branches to include.
	Base string `json:"base,omitempty"`
	Head string `json:"head,omitempty"`
	// Author is a username, or "me".
	Author string `json:"author,omitempty"`
	// Query matches the title, the description, the head branch or the
	// identifier.
	Query  string `json:"q,omitempty"`
	Limit  int    `json:"limit,omitempty"`
	Offset int    `json:"offset,omitempty"`
	// Description includes each request's description.
	Description bool `json:"description,omitempty"`
}

// PullList is a page of requests and how many there are in all.
type PullList struct {
	PullRequests []Pull `json:"pull_requests"`
	Total        int    `json:"total"`
}

// PullCreate describes a request to open.
type PullCreate struct {
	// Head is the branch to merge, and Base the branch to merge it into:
	// the default branch when empty.
	Head string `json:"head"`
	Base string `json:"base,omitempty"`
	// Title defaults to the head's commit summary when it has one commit,
	// or the branch's name.
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	// Draft opens it as a draft, which can't be merged until it's marked
	// ready.
	Draft bool `json:"draft,omitempty"`
}

// PullUpdate changes the fields of a request that are set. Status is open
// (ready for review, or reopened), draft, or closed.
type PullUpdate struct {
	Title       *string `json:"title,omitempty"`
	Description *string `json:"description,omitempty"`
	Base        *string `json:"base,omitempty"`
	Status      *string `json:"status,omitempty"`
}

// PullCommentInput is a comment to add: general, or with Path and Line, on
// that line of the file as the head has it now.
type PullCommentInput struct {
	Body string `json:"body"`
	Path string `json:"path,omitempty"`
	Line int    `json:"line,omitempty"`
}

// PullReviewInput is a review to add: State is approved,
// changes_requested or commented.
type PullReviewInput struct {
	State string `json:"state"`
	Body  string `json:"body,omitempty"`
}

// PullMerge describes a merge.
type PullMerge struct {
	// Method is merge (a merge commit, the default), squash or
	// fast_forward.
	Method string `json:"method,omitempty"`
	// DeleteBranch deletes the head branch after merging.
	DeleteBranch bool `json:"delete_branch,omitempty"`
	// Message replaces the commit message of a merge commit or squash.
	Message string `json:"message,omitempty"`
	// ExpectHead, if set, is the head commit that was reviewed; the merge
	// is refused if the branch has moved on since.
	ExpectHead string `json:"expect_head,omitempty"`
}

// PullSettings are a repository's rules for pull requests.
type PullSettings struct {
	// RequiredApprovals is how many approvals, from people who can write
	// to the repository, a request needs before it can merge; 0 for none.
	RequiredApprovals int `json:"required_approvals"`
}

// ConflictError is a request that can't be carried out because of the
// repository's state: branches that conflict, or that moved. Its message is
// safe to show the caller.
type ConflictError struct{ msg string }

func (e *ConflictError) Error() string { return e.msg }

// Conflict returns a ConflictError.
func Conflict(format string, args ...any) error {
	return &ConflictError{msg: fmt.Sprintf(format, args...)}
}

// IsConflict reports whether err is a ConflictError.
func IsConflict(err error) bool {
	var ce *ConflictError
	return errors.As(err, &ce)
}

const maxRequiredApprovals = 10

// pullRepo is the gate for a repository's requests: reading needs read
// access, and anything else a signed-in actor with need.
func (l *Local) pullRepo(ctx context.Context, name string, need access.AccessLevel) (proto.Repository, access.AccessLevel, error) {
	r, level, err := l.issueRepo(ctx, name, need)
	if err != nil {
		return nil, level, err
	}
	if _, err := tracker(ctx, r); err != nil {
		return nil, level, err
	}
	return r, level, nil
}

func pullErr(err error, what string) error {
	if errors.Is(err, pull.ErrNotFound) || errors.Is(err, db.ErrRecordNotFound) {
		return NotFound("%s not found", what)
	}
	return err
}

// writers is who among userIDs can write to a repository now.
func (l *Local) writers(ctx context.Context, r proto.Repository, ids []int64) map[int64]bool {
	out := map[int64]bool{}
	for _, id := range ids {
		if _, seen := out[id]; seen {
			continue
		}
		u, err := l.be.UserByID(ctx, id)
		out[id] = err == nil && (u.IsAdmin() || l.be.AccessLevelForUser(ctx, r.Name(), u) >= access.ReadWriteAccess)
	}
	return out
}

// verdicts counts a request's approvals and requests for changes, from
// reviewers who can still write.
func (l *Local) verdicts(ctx context.Context, r proto.Repository, vs []pull.Review) (approvals, changes int) {
	latest := pull.Verdicts(vs)
	ids := make([]int64, 0, len(latest))
	for id := range latest {
		ids = append(ids, id)
	}
	ok := l.writers(ctx, r, ids)
	for id, v := range latest {
		if !ok[id] {
			continue
		}
		switch v.State {
		case pull.Approved:
			approvals++
		case pull.ChangesRequested:
			changes++
		}
	}
	return approvals, changes
}

func at(t sql.NullTime) *time.Time {
	if !t.Valid {
		return nil
	}
	u := t.Time.UTC()
	return &u
}

func (l *Local) pullOut(ctx context.Context, h db.Handler, r proto.Repository, p pull.Row, comments int, withDescription bool) (Pull, error) {
	out := Pull{
		ID: p.Identifier(), Repo: p.RepoName, Number: p.Number, Title: p.Title, Status: p.Status,
		Base: p.BaseBranch, Head: p.HeadBranch, HeadSHA: p.HeadSHA, Author: p.Creator.String,
		CommentCount: comments, MergeSHA: p.MergeSHA, MergeMethod: p.MergeMethod, MergedBy: p.MergedBy.String,
		CreatedAt: p.CreatedAt.UTC(), UpdatedAt: p.UpdatedAt.UTC(), MergedAt: at(p.MergedAt), ClosedAt: at(p.ClosedAt),
	}
	if withDescription {
		out.Description = p.Description
	}
	vs, err := pull.Reviews(ctx, h, p.ID)
	if err != nil {
		return Pull{}, err
	}
	out.Approvals, out.ChangesRequested = l.verdicts(ctx, r, vs)
	return out, nil
}

// pullsOut fills in the comment counts and reviews of a page of requests.
func (l *Local) pullsOut(ctx context.Context, h db.Handler, rows []pull.Row, withDescription bool) ([]Pull, error) {
	ids := make([]int64, len(rows))
	for i, r := range rows {
		ids[i] = r.ID
	}
	counts, err := pull.CommentCounts(ctx, h, ids)
	if err != nil {
		return nil, err
	}
	repos := map[string]proto.Repository{}
	out := make([]Pull, len(rows))
	for i, p := range rows {
		r, ok := repos[p.RepoName]
		if !ok {
			if r, err = l.be.Repository(ctx, p.RepoName); err != nil {
				return nil, err
			}
			repos[p.RepoName] = r
		}
		if out[i], err = l.pullOut(ctx, h, r, p, counts[p.ID], withDescription); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// ListPulls implements PullService.
func (l *Local) ListPulls(ctx context.Context, q PullQuery) (PullList, error) {
	ctx = l.withUser(ctx)
	h := db.FromContext(ctx)
	f := pull.Filter{Base: q.Base, Head: q.Head, Query: q.Query, Limit: q.Limit, Offset: q.Offset}
	if q.Repo != "" {
		r, _, err := l.pullRepo(ctx, q.Repo, access.ReadOnlyAccess)
		if err != nil {
			return PullList{}, err
		}
		f.RepoIDs = []int64{r.ID()}
	} else {
		ids, err := l.readableRepoIDs(ctx)
		if err != nil {
			return PullList{}, err
		}
		f.RepoIDs = ids
	}
	for _, s := range q.Status {
		if strings.EqualFold(strings.TrimSpace(s), "all") {
			f.Statuses = pull.Statuses
			break
		}
		st, ok := pull.ParseStatus(s)
		if !ok {
			return PullList{}, Invalid("unknown status %q: use one of %s, or all", s, strings.Join(pull.Statuses, ", "))
		}
		f.Statuses = append(f.Statuses, st)
	}
	if a := strings.TrimSpace(q.Author); a != "" {
		id, err := l.userID(ctx, a)
		if err != nil {
			return PullList{}, err
		}
		f.AuthorID = &id
	}
	rows, total, err := pull.List(ctx, h, f)
	if err != nil {
		return PullList{}, err
	}
	out, err := l.pullsOut(ctx, h, rows, q.Description)
	if err != nil {
		return PullList{}, err
	}
	return PullList{PullRequests: out, Total: total}, nil
}

// FindPull implements PullService.
func (l *Local) FindPull(ctx context.Context, id string) (string, int64, error) {
	ctx = l.withUser(ctx)
	key, n, ok := issue.ParseID(id)
	if !ok {
		return "", 0, Invalid("%q isn't a pull request identifier like ICE-13", id)
	}
	h := db.FromContext(ctx)
	t, err := issue.TrackerByKey(ctx, h, key)
	if err != nil {
		return "", 0, pullErr(issueErr(err, "pull request "+id), "pull request "+id)
	}
	repos, err := l.be.Repositories(ctx)
	if err != nil {
		return "", 0, err
	}
	for _, r := range repos {
		if r.ID() != t.RepoID {
			continue
		}
		if _, _, err := l.pullRepo(ctx, r.Name(), access.ReadOnlyAccess); err != nil {
			return "", 0, NotFound("pull request %s not found", strings.ToUpper(id))
		}
		return r.Name(), n, nil
	}
	return "", 0, NotFound("pull request %s not found", strings.ToUpper(id))
}

// Pull implements PullService.
func (l *Local) Pull(ctx context.Context, name string, number int64) (PullDetail, error) {
	ctx = l.withUser(ctx)
	r, level, err := l.pullRepo(ctx, name, access.ReadOnlyAccess)
	if err != nil {
		return PullDetail{}, err
	}
	h := db.FromContext(ctx)
	p, err := pull.ByNumber(ctx, h, r.ID(), number)
	if err != nil {
		return PullDetail{}, pullErr(err, "pull request")
	}
	return l.pullDetail(ctx, h, r, level, p)
}

func (l *Local) pullDetail(ctx context.Context, h db.Handler, r proto.Repository, level access.AccessLevel, p pull.Row) (PullDetail, error) {
	counts, err := pull.CommentCounts(ctx, h, []int64{p.ID})
	if err != nil {
		return PullDetail{}, err
	}
	one, err := l.pullOut(ctx, h, r, p, counts[p.ID], true)
	if err != nil {
		return PullDetail{}, err
	}
	d := PullDetail{Pull: one, Comments: []PullComment{}, Reviews: []PullReview{}, Activity: []PullEvent{}, Issues: []PullIssue{}}
	if d.RequiredApprovals, err = pull.RequiredApprovals(ctx, h, r.ID()); err != nil {
		return PullDetail{}, err
	}
	headNow, herr := l.be.BranchSHA(ctx, r, p.HeadBranch)
	d.HeadMissing = herr != nil
	switch {
	case p.Status == pull.Merged && p.BaseSHA != "" && p.HeadSHA != "":
		d.DiffBase, d.DiffHead = p.BaseSHA, p.HeadSHA
	case d.HeadMissing && p.HeadSHA != "":
		d.DiffBase, d.DiffHead = p.BaseBranch, p.HeadSHA
	default:
		d.DiffBase, d.DiffHead = p.BaseBranch, p.HeadBranch
	}
	if !d.HeadMissing && pull.IsActive(p.Status) {
		d.HeadSHA = headNow
	}

	cs, err := pull.Comments(ctx, h, p.ID)
	if err != nil {
		return PullDetail{}, err
	}
	for _, c := range cs {
		d.Comments = append(d.Comments, pullCommentOut(c))
	}
	vs, err := pull.Reviews(ctx, h, p.ID)
	if err != nil {
		return PullDetail{}, err
	}
	for _, v := range vs {
		d.Reviews = append(d.Reviews, pullReviewOut(v))
	}
	es, err := pull.Events(ctx, h, p.ID)
	if err != nil {
		return PullDetail{}, err
	}
	for _, e := range es {
		d.Activity = append(d.Activity, PullEvent{Actor: e.Actor.String, Kind: e.Kind, From: e.From, To: e.To, CreatedAt: e.CreatedAt.UTC()})
	}
	is, err := pull.Issues(ctx, h, p.ID)
	if err != nil {
		return PullDetail{}, err
	}
	for _, i := range is {
		d.Issues = append(d.Issues, PullIssue{ID: issue.FormatID(i.Key, i.Number), Number: i.Number, Title: i.Title, Status: i.Status, Closes: i.Closes})
	}
	if pull.IsActive(p.Status) {
		d.Mergeability = l.mergeability(ctx, r, level, p, d)
	}
	return d, nil
}

// mergeability works out whether a request can merge now, and whether the
// actor can merge it.
func (l *Local) mergeability(ctx context.Context, r proto.Repository, level access.AccessLevel, p pull.Row, d PullDetail) *PullMergeability {
	m := &PullMergeability{Methods: []string{}}
	c, err := l.be.CheckMerge(ctx, r, p.BaseBranch, p.HeadBranch)
	switch {
	case errors.Is(err, backend.ErrNoBranch):
		m.State = "missing_branch"
	case err != nil:
		m.State = "unknown"
		m.Blockers = append(m.Blockers, "the server couldn't check whether the branches merge")
	default:
		m.BaseSHA, m.HeadSHA, m.FastForward = c.BaseSHA, c.HeadSHA, c.FastForward
		switch {
		case c.UpToDate:
			m.State = "up_to_date"
		case c.Conflicts != nil:
			m.State = "conflicts"
			m.Conflicts = c.Conflicts
		default:
			m.State = "clean"
			m.Methods = append(m.Methods, pull.MethodMerge, pull.MethodSquash)
			if c.FastForward {
				m.Methods = append(m.Methods, pull.MethodFastForward)
			}
		}
	}
	m.Blockers = append(m.Blockers, l.mergeBlockers(r, level, p, d.Approvals, d.ChangesRequested, d.RequiredApprovals, m.State)...)
	m.CanMerge = len(m.Blockers) == 0
	return m
}

func (l *Local) mergeBlockers(r proto.Repository, level access.AccessLevel, p pull.Row, approvals, changes, required int, state string) []string {
	var out []string
	if l.actor.User == nil {
		out = append(out, "sign in to merge")
	} else if level < access.AdminAccess {
		out = append(out, "merging needs admin access to the repository")
	}
	if r.IsMirror() {
		out = append(out, "a mirror follows its upstream, so nothing is merged into it here")
	}
	if p.Status == pull.Draft {
		out = append(out, "it's a draft: mark it ready for review first")
	}
	switch state {
	case "missing_branch":
		out = append(out, "a branch it needs is gone")
	case "up_to_date":
		out = append(out, "the base already has everything the head has")
	case "conflicts":
		out = append(out, "the branches conflict: merge the base into the head and push, then try again")
	}
	if required > 0 {
		if approvals < required {
			out = append(out, fmt.Sprintf("it needs %d approval%s and has %d", required, plural(required), approvals))
		}
		if changes > 0 {
			out = append(out, "a reviewer asked for changes")
		}
	}
	return out
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

func pullCommentOut(c pull.Comment) PullComment {
	return PullComment{
		ID: c.ID, Author: c.Author.String, Body: c.Body, Path: c.Path, Line: c.Line, CommitSHA: c.CommitSHA,
		LineText: c.LineText, Outdated: c.Outdated, CreatedAt: c.CreatedAt.UTC(), UpdatedAt: c.UpdatedAt.UTC(),
		Edited: c.UpdatedAt.After(c.CreatedAt),
	}
}

func pullReviewOut(v pull.Review) PullReview {
	return PullReview{ID: v.ID, Reviewer: v.Reviewer.String, State: v.State, Body: v.Body, CommitSHA: v.CommitSHA, CreatedAt: v.CreatedAt.UTC()}
}

func checkPullTitle(title string) (string, error) {
	title = strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(title, "\r", " "), "\n", " "))
	switch {
	case title == "":
		return "", Invalid("give the pull request a title")
	case utf8.RuneCountInString(title) > maxIssueTitle:
		return "", Invalid("a title can be up to %d characters", maxIssueTitle)
	}
	return title, nil
}

// branchOf checks that a branch exists, and returns its commit.
func (l *Local) branchOf(ctx context.Context, r proto.Repository, branch string) (string, error) {
	branch = strings.TrimPrefix(strings.TrimSpace(branch), git.RefsHeads)
	if branch == "" {
		return "", Invalid("name a branch")
	}
	// Only names git itself would give a branch: nothing that could reach
	// outside refs/heads or be read as an option or a revision.
	if strings.HasPrefix(branch, "-") || strings.HasPrefix(branch, "/") || strings.HasSuffix(branch, "/") ||
		strings.Contains(branch, "..") || strings.Contains(branch, "//") || strings.ContainsAny(branch, " ~^:?*[\\\x7f") ||
		strings.ContainsFunc(branch, func(c rune) bool { return c < 0x20 }) {
		return "", Invalid("there's no branch named %q", branch)
	}
	sha, err := l.be.BranchSHA(ctx, r, branch)
	if errors.Is(err, backend.ErrNoBranch) {
		return "", Invalid("there's no branch named %q", branch)
	}
	return sha, err
}

// links finds the issues a request mentions, in its text and commits.
func (l *Local) links(ctx context.Context, h db.Handler, r proto.Repository, p pull.Row, key string) ([]pull.IssueLink, error) {
	head := p.HeadSHA
	if head == "" {
		head = git.RefsHeads + p.HeadBranch
	}
	msgs, _ := l.be.CommitMessages(ctx, r, git.RefsHeads+p.BaseBranch, head, 200)
	return pull.FindLinks(ctx, h, r.ID(), key, p.HeadBranch, append([]string{p.Title, p.Description}, msgs...)...)
}

// OpenPull implements PullService.
func (l *Local) OpenPull(ctx context.Context, name string, c PullCreate) (ret Pull, err error) {
	if err = l.change(); err != nil {
		return ret, err
	}
	defer func() {
		l.audited(ctx, err, "pull.open", issueTarget(ret.Repo, ret.Number), strings.TrimSpace(c.Head+" -> "+c.Base+" "+ret.Title))
	}()

	ctx = l.withUser(ctx)
	r, _, err := l.pullRepo(ctx, name, access.ReadWriteAccess)
	if err != nil {
		return Pull{}, err
	}
	if r.IsMirror() {
		return Pull{}, Invalid("a mirror follows its upstream, so it doesn't take pull requests")
	}
	head := strings.TrimPrefix(strings.TrimSpace(c.Head), git.RefsHeads)
	base := strings.TrimPrefix(strings.TrimSpace(c.Base), git.RefsHeads)
	if base == "" {
		base = l.be.DefaultBranch(ctx, r)
	}
	headSHA, err := l.branchOf(ctx, r, head)
	if err != nil {
		return Pull{}, err
	}
	if _, err := l.branchOf(ctx, r, base); err != nil {
		return Pull{}, err
	}
	if head == base {
		return Pull{}, Invalid("a branch can't be merged into itself: pick another base")
	}
	check, err := l.be.CheckMerge(ctx, r, base, head)
	if err != nil && !errors.Is(err, backend.ErrMergeConflict) {
		return Pull{}, err
	}
	if err == nil && check.UpToDate {
		return Pull{}, Invalid("%s has nothing %s doesn't, so there's nothing to merge", head, base)
	}
	h := db.FromContext(ctx)
	if open, err := pull.Active(ctx, h, r.ID(), head, base); err != nil {
		return Pull{}, err
	} else if len(open) > 0 {
		return Pull{}, Invalid("%s already asks to merge %s into %s", open[0].Identifier(), head, base)
	}
	n := pull.New{Status: pull.Open, BaseBranch: base, HeadBranch: head, HeadSHA: headSHA, CreatorID: l.actorID()}
	if c.Draft {
		n.Status = pull.Draft
	}
	title := c.Title
	if strings.TrimSpace(title) == "" {
		title = l.defaultTitle(ctx, r, base, head)
	}
	if n.Title, err = checkPullTitle(title); err != nil {
		return Pull{}, err
	}
	if n.Description, err = checkText("a description", c.Description); err != nil {
		return Pull{}, err
	}
	t, err := tracker(ctx, r)
	if err != nil {
		return Pull{}, err
	}
	var row pull.Row
	err = h.TransactionContext(ctx, func(tx *db.Tx) error {
		var err error
		if row, err = pull.Create(ctx, tx, r.ID(), n); err != nil {
			return err
		}
		if err := pull.Log(ctx, tx, row.ID, l.actorID(), pull.EventCreated, "", ""); err != nil {
			return err
		}
		links, err := l.links(ctx, tx, r, row, t.Key)
		if err != nil {
			return err
		}
		return pull.SetIssueLinks(ctx, tx, row.ID, links)
	})
	if err != nil {
		return Pull{}, err
	}
	l.be.SendPullEvent(ctx, l.actor.User, r, row, webhook.PullRequestEventOpened, nil)
	return l.pullOut(ctx, h, r, row, 0, true)
}

// DefaultPullTitle is the title a request from head would get: its commit's
// summary when it has one commit, or the branch's name in words.
func (l *Local) DefaultPullTitle(ctx context.Context, name, base, head string) string {
	r, _, err := l.pullRepo(ctx, name, access.ReadOnlyAccess)
	if err != nil {
		return ""
	}
	return l.defaultTitle(ctx, r, base, head)
}

func (l *Local) defaultTitle(ctx context.Context, r proto.Repository, base, head string) string {
	if base != "" {
		if msgs, err := l.be.CommitMessages(ctx, r, git.RefsHeads+base, git.RefsHeads+head, 2); err == nil && len(msgs) == 1 {
			summary, _, _ := strings.Cut(msgs[0], "\n")
			return summary
		}
	}
	name := head
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	name = strings.NewReplacer("-", " ", "_", " ").Replace(name)
	if name == "" {
		return head
	}
	return strings.ToUpper(name[:1]) + name[1:]
}

// pullForWrite loads a request through a gate of need.
func (l *Local) pullFor(ctx context.Context, name string, number int64, need access.AccessLevel) (proto.Repository, access.AccessLevel, pull.Row, error) {
	r, level, err := l.pullRepo(ctx, name, need)
	if err != nil {
		return nil, level, pull.Row{}, err
	}
	p, err := pull.ByNumber(ctx, db.FromContext(ctx), r.ID(), number)
	if err != nil {
		return nil, level, pull.Row{}, pullErr(err, "pull request")
	}
	return r, level, p, nil
}

// UpdatePull implements PullService.
func (l *Local) UpdatePull(ctx context.Context, name string, number int64, u PullUpdate) (ret Pull, err error) {
	if err = l.change(); err != nil {
		return ret, err
	}
	defer func() { l.audited(ctx, err, "pull.update", issueTarget(name, number), changes(u)) }()

	ctx = l.withUser(ctx)
	r, _, p, err := l.pullFor(ctx, name, number, access.ReadWriteAccess)
	if err != nil {
		return Pull{}, err
	}
	if p.Status == pull.Merged && (u.Base != nil || u.Status != nil) {
		return Pull{}, Invalid("%s is merged, so its base and status can't change", p.Identifier())
	}
	type change struct{ kind, from, to string }
	var changes []change
	action := webhook.PullRequestEventUpdated
	textChanged := false
	if u.Title != nil {
		t, err := checkPullTitle(*u.Title)
		if err != nil {
			return Pull{}, err
		}
		if t != p.Title {
			changes = append(changes, change{pull.EventTitle, p.Title, t})
			p.Title, textChanged = t, true
		}
	}
	if u.Description != nil {
		d, err := checkText("a description", *u.Description)
		if err != nil {
			return Pull{}, err
		}
		if d != p.Description {
			changes = append(changes, change{pull.EventDescription, "", ""})
			p.Description, textChanged = d, true
		}
	}
	if u.Base != nil {
		base := strings.TrimPrefix(strings.TrimSpace(*u.Base), git.RefsHeads)
		if base != p.BaseBranch {
			if _, err := l.branchOf(ctx, r, base); err != nil {
				return Pull{}, err
			}
			if base == p.HeadBranch {
				return Pull{}, Invalid("a branch can't be merged into itself: pick another base")
			}
			changes = append(changes, change{pull.EventBase, p.BaseBranch, base})
			p.BaseBranch, textChanged = base, true
		}
	}
	if u.Status != nil {
		st, ok := pull.ParseStatus(*u.Status)
		if !ok || st == pull.Merged {
			return Pull{}, Invalid("a status can be open, draft or closed; merge it to make it merged")
		}
		if st != p.Status {
			if p.Status == pull.Closed {
				sha, err := l.branchOf(ctx, r, p.HeadBranch)
				if err != nil {
					return Pull{}, Invalid("%s is gone, so it can't be reopened", p.HeadBranch)
				}
				if open, err := pull.Active(ctx, db.FromContext(ctx), r.ID(), p.HeadBranch, p.BaseBranch); err != nil {
					return Pull{}, err
				} else if len(open) > 0 {
					return Pull{}, Invalid("%s already asks to merge %s into %s", open[0].Identifier(), p.HeadBranch, p.BaseBranch)
				}
				p.HeadSHA = sha
				action = webhook.PullRequestEventReopened
			}
			if st == pull.Closed {
				action = webhook.PullRequestEventClosed
			}
			changes = append(changes, change{pull.EventStatus, p.Status, st})
			p.Status = st
		}
	}
	h := db.FromContext(ctx)
	if len(changes) == 0 {
		return l.pullOut(ctx, h, r, p, 0, true)
	}
	t, err := tracker(ctx, r)
	if err != nil {
		return Pull{}, err
	}
	err = h.TransactionContext(ctx, func(tx *db.Tx) error {
		if err := pull.Update(ctx, tx, p); err != nil {
			return err
		}
		for _, c := range changes {
			if err := pull.Log(ctx, tx, p.ID, l.actorID(), c.kind, c.from, c.to); err != nil {
				return err
			}
		}
		if textChanged {
			links, err := l.links(ctx, tx, r, p, t.Key)
			if err != nil {
				return err
			}
			return pull.SetIssueLinks(ctx, tx, p.ID, links)
		}
		return nil
	})
	if err != nil {
		return Pull{}, err
	}
	if p, err = pull.ByID(ctx, h, p.ID); err != nil {
		return Pull{}, err
	}
	l.be.SendPullEvent(ctx, l.actor.User, r, p, action, nil)
	counts, err := pull.CommentCounts(ctx, h, []int64{p.ID})
	if err != nil {
		return Pull{}, err
	}
	return l.pullOut(ctx, h, r, p, counts[p.ID], true)
}

// AddPullComment implements PullService.
func (l *Local) AddPullComment(ctx context.Context, name string, number int64, in PullCommentInput) (ret PullComment, err error) {
	if err = l.change(); err != nil {
		return ret, err
	}
	defer func() {
		l.audited(ctx, err, "pull.comment.create", issueTarget(name, number), "comment "+strconv.FormatInt(ret.ID, 10))
	}()

	ctx = l.withUser(ctx)
	if l.actor.User == nil {
		return PullComment{}, proto.ErrUnauthorized
	}
	r, _, p, err := l.pullFor(ctx, name, number, access.ReadOnlyAccess)
	if err != nil {
		return PullComment{}, err
	}
	body, err := checkText("a comment", in.Body)
	if err != nil {
		return PullComment{}, err
	}
	if strings.TrimSpace(body) == "" {
		return PullComment{}, Invalid("write something to comment")
	}
	c := pull.Comment{PullID: p.ID, AuthorID: l.actorID(), Body: body}
	if in.Path != "" || in.Line != 0 {
		if !pull.IsActive(p.Status) {
			return PullComment{}, Invalid("%s is %s, so its lines can't take new comments; comment on it instead", p.Identifier(), p.Status)
		}
		path := strings.Trim(strings.TrimSpace(in.Path), "/")
		if path == "" || in.Line < 1 {
			return PullComment{}, Invalid("a comment on a line needs the file's path and a line number from 1")
		}
		head, err := l.branchOf(ctx, r, p.HeadBranch)
		if err != nil {
			return PullComment{}, Invalid("%s is gone, so its lines can't take comments", p.HeadBranch)
		}
		text, ok := l.be.LineAt(ctx, r, head, path, in.Line)
		if !ok {
			return PullComment{}, Invalid("%s has no line %d in %s", path, in.Line, p.HeadBranch)
		}
		c.Path, c.Line, c.CommitSHA, c.LineText = path, in.Line, head, text
	}
	err = db.FromContext(ctx).TransactionContext(ctx, func(tx *db.Tx) error {
		var err error
		if c, err = pull.AddComment(ctx, tx, c); err != nil {
			return err
		}
		return pull.Touch(ctx, tx, p.ID)
	})
	if err != nil {
		return PullComment{}, err
	}
	return pullCommentOut(c), nil
}

// ownPullComment is a comment the actor may change: their own, or any for
// one of the repository's admins.
func (l *Local) ownPullComment(ctx context.Context, name string, number, id int64) (pull.Comment, error) {
	if l.actor.User == nil {
		return pull.Comment{}, proto.ErrUnauthorized
	}
	_, level, p, err := l.pullFor(ctx, name, number, access.ReadOnlyAccess)
	if err != nil {
		return pull.Comment{}, err
	}
	c, err := pull.CommentByID(ctx, db.FromContext(ctx), p.ID, id)
	if err != nil {
		return pull.Comment{}, pullErr(err, "comment")
	}
	mine := c.AuthorID.Valid && c.AuthorID.Int64 == l.actor.User.ID()
	if !mine && level < access.AdminAccess {
		return pull.Comment{}, Invalid("only its author or a repository admin can change a comment")
	}
	return c, nil
}

// UpdatePullComment implements PullService.
func (l *Local) UpdatePullComment(ctx context.Context, name string, number, id int64, body string) (ret PullComment, err error) {
	if err = l.change(); err != nil {
		return ret, err
	}
	defer func() {
		l.audited(ctx, err, "pull.comment.update", issueTarget(name, number), "comment "+strconv.FormatInt(id, 10))
	}()

	ctx = l.withUser(ctx)
	c, err := l.ownPullComment(ctx, name, number, id)
	if err != nil {
		return PullComment{}, err
	}
	body, err = checkText("a comment", body)
	if err != nil {
		return PullComment{}, err
	}
	if strings.TrimSpace(body) == "" {
		return PullComment{}, Invalid("a comment can't be empty; delete it instead")
	}
	h := db.FromContext(ctx)
	if err := pull.UpdateComment(ctx, h, c.ID, body); err != nil {
		return PullComment{}, err
	}
	c, err = pull.CommentByID(ctx, h, c.PullID, c.ID)
	if err != nil {
		return PullComment{}, err
	}
	return pullCommentOut(c), nil
}

// DeletePullComment implements PullService.
func (l *Local) DeletePullComment(ctx context.Context, name string, number, id int64) (err error) {
	if err = l.change(); err != nil {
		return err
	}
	defer func() {
		l.audited(ctx, err, "pull.comment.delete", issueTarget(name, number), "comment "+strconv.FormatInt(id, 10))
	}()

	ctx = l.withUser(ctx)
	c, err := l.ownPullComment(ctx, name, number, id)
	if err != nil {
		return err
	}
	return pull.DeleteComment(ctx, db.FromContext(ctx), c.ID)
}

// ReviewPull implements PullService.
func (l *Local) ReviewPull(ctx context.Context, name string, number int64, in PullReviewInput) (ret PullReview, err error) {
	if err = l.change(); err != nil {
		return ret, err
	}
	defer func() { l.audited(ctx, err, "pull.review", issueTarget(name, number), ret.State) }()

	ctx = l.withUser(ctx)
	r, _, p, err := l.pullFor(ctx, name, number, access.ReadWriteAccess)
	if err != nil {
		return PullReview{}, err
	}
	state, ok := pull.ParseReviewState(in.State)
	if !ok {
		return PullReview{}, Invalid("a review is approved, changes_requested or commented")
	}
	if !pull.IsActive(p.Status) {
		return PullReview{}, Invalid("%s is %s, so it can't be reviewed", p.Identifier(), p.Status)
	}
	if state != pull.Commented && p.CreatorID.Valid && p.CreatorID.Int64 == l.actor.User.ID() {
		return PullReview{}, Invalid("you opened %s, so you can't approve it or ask for changes; comment instead", p.Identifier())
	}
	body, err := checkText("a review", in.Body)
	if err != nil {
		return PullReview{}, err
	}
	if state == pull.Commented && strings.TrimSpace(body) == "" {
		return PullReview{}, Invalid("write something to comment")
	}
	head := p.HeadSHA
	if now, err := l.be.BranchSHA(ctx, r, p.HeadBranch); err == nil {
		head = now
	}
	var v pull.Review
	err = db.FromContext(ctx).TransactionContext(ctx, func(tx *db.Tx) error {
		var err error
		if v, err = pull.AddReview(ctx, tx, pull.Review{PullID: p.ID, ReviewerID: l.actorID(), State: state, Body: body, CommitSHA: head}); err != nil {
			return err
		}
		return pull.Touch(ctx, tx, p.ID)
	})
	if err != nil {
		return PullReview{}, err
	}
	l.be.SendPullEvent(ctx, l.actor.User, r, p, webhook.PullRequestEventReviewed, &v)
	return pullReviewOut(v), nil
}

// MergePull implements PullService.
func (l *Local) MergePull(ctx context.Context, name string, number int64, m PullMerge) (ret Pull, err error) {
	if err = l.change(); err != nil {
		return ret, err
	}
	defer func() {
		detail := m.Method
		if m.DeleteBranch {
			detail = strings.TrimSpace(detail + " delete-branch")
		}
		l.audited(ctx, err, "pull.merge", issueTarget(name, number), detail)
	}()

	ctx = l.withUser(ctx)
	r, level, p, err := l.pullFor(ctx, name, number, access.ReadOnlyAccess)
	if err != nil {
		return Pull{}, err
	}
	if l.actor.User == nil || level < access.AdminAccess {
		return Pull{}, proto.ErrUnauthorized
	}
	method, ok := pull.ParseMethod(m.Method)
	if !ok {
		return Pull{}, Invalid("a merge method is merge, squash or fast_forward")
	}
	if !pull.IsActive(p.Status) {
		return Pull{}, Invalid("%s is %s already", p.Identifier(), p.Status)
	}
	h := db.FromContext(ctx)
	vs, err := pull.Reviews(ctx, h, p.ID)
	if err != nil {
		return Pull{}, err
	}
	approvals, changes := l.verdicts(ctx, r, vs)
	required, err := pull.RequiredApprovals(ctx, h, r.ID())
	if err != nil {
		return Pull{}, err
	}
	if blockers := l.mergeBlockers(r, level, p, approvals, changes, required, ""); len(blockers) > 0 {
		return Pull{}, Invalid("%s can't merge yet: %s", p.Identifier(), strings.Join(blockers, "; "))
	}
	msg := strings.TrimSpace(m.Message)
	if msg == "" {
		msg = l.mergeMessage(ctx, r, p, method)
	}
	merged := p
	_, err = l.be.Merge(ctx, l.actor.User, r, backend.MergeOptions{
		Base: p.BaseBranch, Head: p.HeadBranch, Method: method, ExpectHead: strings.TrimSpace(m.ExpectHead), Message: msg,
		OnMerged: func(res backend.MergeResult) error {
			merged.Status, merged.MergeMethod, merged.MergeSHA = pull.Merged, method, res.NewBase
			merged.BaseSHA, merged.HeadSHA, merged.MergedByID = res.OldBase, res.Head, l.actorID()
			return h.TransactionContext(ctx, func(tx *db.Tx) error {
				if err := pull.Update(ctx, tx, merged); err != nil {
					return err
				}
				return pull.Log(ctx, tx, merged.ID, l.actorID(), pull.EventMerged, res.OldBase, method)
			})
		},
	})
	if err != nil {
		return Pull{}, mergeErr(err, p)
	}
	l.be.ClosePullIssues(ctx, l.actor.User, r, merged)
	if merged, err = pull.ByID(ctx, h, p.ID); err != nil {
		return Pull{}, err
	}
	l.be.SendPullEvent(ctx, l.actor.User, r, merged, webhook.PullRequestEventMerged, nil)
	if m.DeleteBranch {
		if err := l.DeleteBranch(ctx, r.Name(), p.HeadBranch); err != nil {
			log.FromContext(ctx).Warn("pulls: deleting a merged branch", "pull", p.Identifier(), "branch", p.HeadBranch, "err", err)
		} else if err := pull.Log(ctx, h, p.ID, l.actorID(), pull.EventBranchDelete, "", p.HeadBranch); err != nil {
			return Pull{}, err
		}
	}
	counts, err := pull.CommentCounts(ctx, h, []int64{p.ID})
	if err != nil {
		return Pull{}, err
	}
	return l.pullOut(ctx, h, r, merged, counts[p.ID], true)
}

// mergeErr says why a merge failed, in the caller's terms.
func mergeErr(err error, p pull.Row) error {
	var ce *backend.MergeConflictError
	switch {
	case errors.As(err, &ce):
		if len(ce.Files) > 0 {
			return Conflict("%s and %s conflict in %s: merge %s into %s and push, then try again", p.HeadBranch, p.BaseBranch, strings.Join(ce.Files, ", "), p.BaseBranch, p.HeadBranch)
		}
		return Conflict("%s and %s conflict: merge %s into %s and push, then try again", p.HeadBranch, p.BaseBranch, p.BaseBranch, p.HeadBranch)
	case errors.Is(err, backend.ErrMergeConflict):
		return Conflict("%s can't be merged: %v", p.Identifier(), err)
	case errors.Is(err, backend.ErrRefMoved):
		return Conflict("nothing was merged: %v since you looked. Look again and retry", err)
	case errors.Is(err, backend.ErrNotFastForward):
		return Conflict("%s has commits %s doesn't, so it can't be fast-forwarded: use a merge commit or squash", p.BaseBranch, p.HeadBranch)
	case errors.Is(err, backend.ErrNothingToMerge):
		return Conflict("%s already has everything %s has", p.BaseBranch, p.HeadBranch)
	case errors.Is(err, backend.ErrNoBranch):
		return Invalid("a branch it needs is gone: %v", err)
	}
	return err
}

// mergeMessage is a merge's commit message.
func (l *Local) mergeMessage(ctx context.Context, r proto.Repository, p pull.Row, method string) string {
	var b strings.Builder
	switch method {
	case pull.MethodSquash:
		fmt.Fprintf(&b, "%s (%s)", p.Title, p.Identifier())
		if p.Description != "" {
			b.WriteString("\n\n" + p.Description)
		}
		msgs, _ := l.be.CommitMessages(ctx, r, git.RefsHeads+p.BaseBranch, git.RefsHeads+p.HeadBranch, 100)
		if len(msgs) > 1 {
			b.WriteString("\n")
			for i := len(msgs) - 1; i >= 0; i-- {
				summary, _, _ := strings.Cut(msgs[i], "\n")
				b.WriteString("\n* " + summary)
			}
		}
	default:
		fmt.Fprintf(&b, "Merge %s: %s\n\nMerge branch '%s' into %s.", p.Identifier(), p.Title, p.HeadBranch, p.BaseBranch)
		if p.Description != "" {
			b.WriteString("\n\n" + p.Description)
		}
	}
	return b.String()
}

// PullSettings implements PullService.
func (l *Local) PullSettings(ctx context.Context, name string) (PullSettings, error) {
	r, _, err := l.pullRepo(ctx, name, access.ReadOnlyAccess)
	if err != nil {
		return PullSettings{}, err
	}
	n, err := pull.RequiredApprovals(ctx, db.FromContext(ctx), r.ID())
	return PullSettings{RequiredApprovals: n}, err
}

// SetPullSettings implements PullService.
func (l *Local) SetPullSettings(ctx context.Context, name string, s PullSettings) (ret PullSettings, err error) {
	if err = l.change(); err != nil {
		return ret, err
	}
	defer func() {
		l.audited(ctx, err, "pull.settings.set", name, "required_approvals "+strconv.Itoa(s.RequiredApprovals))
	}()

	r, _, err := l.pullRepo(ctx, name, access.AdminAccess)
	if err != nil {
		return PullSettings{}, err
	}
	if s.RequiredApprovals < 0 || s.RequiredApprovals > maxRequiredApprovals {
		return PullSettings{}, Invalid("required approvals can be 0 to %d", maxRequiredApprovals)
	}
	if err := pull.SetRequiredApprovals(ctx, db.FromContext(ctx), r.ID(), s.RequiredApprovals); err != nil {
		return PullSettings{}, err
	}
	return s, nil
}

// issuePulls are the requests that mention an issue, for its page.
func issuePulls(ctx context.Context, h db.Handler, issueID int64) ([]IssuePull, error) {
	rows, closes, err := pull.ForIssue(ctx, h, issueID)
	if err != nil {
		return nil, err
	}
	out := make([]IssuePull, len(rows))
	for i, p := range rows {
		out[i] = IssuePull{ID: p.Identifier(), Number: p.Number, Title: p.Title, Status: p.Status, Closes: closes[i]}
	}
	return out, nil
}

// PullCounts are how many of a repository's requests are open (drafts
// included), merged and closed, and all of them, for tabs and counts.
func (l *Local) PullCounts(ctx context.Context, name string) (map[string]int, error) {
	r, _, err := l.issueRepo(ctx, name, access.ReadOnlyAccess)
	if err != nil {
		return nil, err
	}
	c, err := pull.Counts(ctx, db.FromContext(ctx), r.ID())
	if err != nil {
		return nil, err
	}
	return map[string]int{
		"open":   c[pull.Open] + c[pull.Draft],
		"merged": c[pull.Merged],
		"closed": c[pull.Closed],
		"all":    c[pull.Open] + c[pull.Draft] + c[pull.Merged] + c[pull.Closed],
	}, nil
}
