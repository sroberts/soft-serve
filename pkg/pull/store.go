package pull

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/soft-serve/pkg/db"
	"github.com/charmbracelet/soft-serve/pkg/issue"
	"github.com/jmoiron/sqlx"
)

// ErrNotFound is a request, comment or review that isn't there.
var ErrNotFound = errors.New("not found")

func wrap(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	return db.WrapError(err)
}

// Row is a request as stored, with the names its IDs stand for.
type Row struct {
	ID          int64         `db:"id"`
	RepoID      int64         `db:"repo_id"`
	Number      int64         `db:"number"`
	Title       string        `db:"title"`
	Description string        `db:"description"`
	Status      string        `db:"status"`
	BaseBranch  string        `db:"base_branch"`
	HeadBranch  string        `db:"head_branch"`
	HeadSHA     string        `db:"head_sha"`
	BaseSHA     string        `db:"base_sha"`
	MergeSHA    string        `db:"merge_sha"`
	MergeMethod string        `db:"merge_method"`
	CreatorID   sql.NullInt64 `db:"creator_id"`
	MergedByID  sql.NullInt64 `db:"merged_by_id"`
	CreatedAt   time.Time     `db:"created_at"`
	UpdatedAt   time.Time     `db:"updated_at"`
	MergedAt    sql.NullTime  `db:"merged_at"`
	ClosedAt    sql.NullTime  `db:"closed_at"`

	RepoName string         `db:"repo_name"`
	Key      string         `db:"key"`
	Creator  sql.NullString `db:"creator"`
	MergedBy sql.NullString `db:"merged_by"`
}

// Identifier is the request's identifier, such as ICE-13.
func (r Row) Identifier() string { return issue.FormatID(r.Key, r.Number) }

const selectPull = `SELECT p.id, p.repo_id, p.number, p.title, p.description, p.status, p.base_branch, p.head_branch,
	p.head_sha, p.base_sha, p.merge_sha, p.merge_method, p.creator_id, p.merged_by_id,
	p.created_at, p.updated_at, p.merged_at, p.closed_at,
	r.name AS repo_name, t.key AS key, c.username AS creator, m.username AS merged_by
FROM pull_requests p
JOIN repos r ON r.id = p.repo_id
JOIN issue_trackers t ON t.repo_id = p.repo_id
LEFT JOIN users c ON c.id = p.creator_id
LEFT JOIN users m ON m.id = p.merged_by_id`

// New is a request to create.
type New struct {
	Title       string
	Description string
	Status      string
	BaseBranch  string
	HeadBranch  string
	HeadSHA     string
	CreatorID   sql.NullInt64
}

// Create adds a request with the repository's next number, and returns it.
// The repository's issue tracker must exist.
func Create(ctx context.Context, h db.Handler, repoID int64, n New) (Row, error) {
	num, err := issue.NextNumber(ctx, h, repoID)
	if err != nil {
		return Row{}, err
	}
	var id int64
	if err := h.GetContext(ctx, &id, h.Rebind(`INSERT INTO pull_requests (repo_id, number, title, description, status, base_branch, head_branch, head_sha, creator_id)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`),
		repoID, num, n.Title, n.Description, n.Status, n.BaseBranch, n.HeadBranch, n.HeadSHA, n.CreatorID); err != nil {
		return Row{}, wrap(err)
	}
	return ByID(ctx, h, id)
}

// ByID returns a request.
func ByID(ctx context.Context, h db.Handler, id int64) (Row, error) {
	var r Row
	err := h.GetContext(ctx, &r, h.Rebind(selectPull+` WHERE p.id = ?`), id)
	return r, wrap(err)
}

// ByNumber returns a repository's request by its number.
func ByNumber(ctx context.Context, h db.Handler, repoID, number int64) (Row, error) {
	var r Row
	err := h.GetContext(ctx, &r, h.Rebind(selectPull+` WHERE p.repo_id = ? AND p.number = ?`), repoID, number)
	return r, wrap(err)
}

// Active returns a repository's open and draft requests from head, into
// base when base isn't empty.
func Active(ctx context.Context, h db.Handler, repoID int64, head, base string) ([]Row, error) {
	q := selectPull + ` WHERE p.repo_id = ? AND p.status IN (?, ?) AND p.head_branch = ?`
	args := []any{repoID, Open, Draft, head}
	if base != "" {
		q += ` AND p.base_branch = ?`
		args = append(args, base)
	}
	var rs []Row
	err := h.SelectContext(ctx, &rs, h.Rebind(q+` ORDER BY p.number`), args...)
	return rs, wrap(err)
}

// ActiveInto returns a repository's open and draft requests into base.
func ActiveInto(ctx context.Context, h db.Handler, repoID int64, base string) ([]Row, error) {
	var rs []Row
	err := h.SelectContext(ctx, &rs, h.Rebind(selectPull+` WHERE p.repo_id = ? AND p.status IN (?, ?) AND p.base_branch = ? ORDER BY p.number`),
		repoID, Open, Draft, base)
	return rs, wrap(err)
}

// Update writes a request's fields as r has them, and keeps merged_at and
// closed_at in step with the status.
func Update(ctx context.Context, h db.Handler, r Row) error {
	_, err := h.ExecContext(ctx, h.Rebind(`UPDATE pull_requests SET title = ?, description = ?, status = ?, base_branch = ?,
		head_sha = ?, base_sha = ?, merge_sha = ?, merge_method = ?, merged_by_id = ?, updated_at = CURRENT_TIMESTAMP,
		merged_at = CASE WHEN ? = 'merged' THEN COALESCE(merged_at, CURRENT_TIMESTAMP) ELSE NULL END,
		closed_at = CASE WHEN ? = 'closed' THEN COALESCE(closed_at, CURRENT_TIMESTAMP) ELSE NULL END
		WHERE id = ?`),
		r.Title, r.Description, r.Status, r.BaseBranch, r.HeadSHA, r.BaseSHA, r.MergeSHA, r.MergeMethod, r.MergedByID,
		r.Status, r.Status, r.ID)
	return wrap(err)
}

// Touch marks a request as changed now, for changes stored elsewhere.
func Touch(ctx context.Context, h db.Handler, id int64) error {
	_, err := h.ExecContext(ctx, h.Rebind(`UPDATE pull_requests SET updated_at = CURRENT_TIMESTAMP WHERE id = ?`), id)
	return wrap(err)
}

// Filter narrows a list of requests. RepoIDs is required.
type Filter struct {
	RepoIDs []int64
	// Statuses are the statuses to include; open and draft without them.
	Statuses []string
	// Base and Head, if set, are the branches to include.
	Base, Head string
	// AuthorID, if set, is the author to include.
	AuthorID *int64
	// Query matches the title, the description or the identifier.
	Query  string
	Limit  int
	Offset int
}

// List returns the requests f selects, newest first, and how many there
// are in all.
func List(ctx context.Context, h db.Handler, f Filter) ([]Row, int, error) {
	if len(f.RepoIDs) == 0 {
		return nil, 0, nil
	}
	where := []string{"p.repo_id IN (?)"}
	args := []any{f.RepoIDs}
	statuses := f.Statuses
	if len(statuses) == 0 {
		statuses = []string{Open, Draft}
	}
	where = append(where, "p.status IN (?)")
	args = append(args, statuses)
	if f.Base != "" {
		where = append(where, "p.base_branch = ?")
		args = append(args, f.Base)
	}
	if f.Head != "" {
		where = append(where, "p.head_branch = ?")
		args = append(args, f.Head)
	}
	if f.AuthorID != nil {
		where = append(where, "p.creator_id = ?")
		args = append(args, *f.AuthorID)
	}
	if q := strings.TrimSpace(f.Query); q != "" {
		like := "%" + escapeLike(strings.ToLower(q)) + "%"
		cond := `(LOWER(p.title) LIKE ? ESCAPE '\' OR LOWER(p.description) LIKE ? ESCAPE '\' OR LOWER(p.head_branch) LIKE ? ESCAPE '\'`
		args = append(args, like, like, like)
		if key, num, ok := issue.ParseID(q); ok {
			cond += " OR (t.key = ? AND p.number = ?)"
			args = append(args, key, num)
		}
		where = append(where, cond+")")
	}
	cond := " WHERE " + strings.Join(where, " AND ")

	countQ, countArgs, err := sqlx.In(`SELECT COUNT(*) FROM pull_requests p JOIN issue_trackers t ON t.repo_id = p.repo_id`+cond, args...)
	if err != nil {
		return nil, 0, err
	}
	var total int
	if err := h.GetContext(ctx, &total, h.Rebind(countQ), countArgs...); err != nil {
		return nil, 0, wrap(err)
	}
	limit := f.Limit
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	q, qargs, err := sqlx.In(selectPull+cond+fmt.Sprintf(" ORDER BY p.updated_at DESC, p.id DESC LIMIT %d OFFSET %d", limit, max(f.Offset, 0)), args...)
	if err != nil {
		return nil, 0, err
	}
	var rs []Row
	if err := h.SelectContext(ctx, &rs, h.Rebind(q), qargs...); err != nil {
		return nil, 0, wrap(err)
	}
	return rs, total, nil
}

// Counts returns how many of a repository's requests have each status.
func Counts(ctx context.Context, h db.Handler, repoID int64) (map[string]int, error) {
	var rows []struct {
		Status string `db:"status"`
		N      int    `db:"n"`
	}
	if err := h.SelectContext(ctx, &rows, h.Rebind(`SELECT status, COUNT(*) AS n FROM pull_requests WHERE repo_id = ? GROUP BY status`), repoID); err != nil {
		return nil, wrap(err)
	}
	out := map[string]int{}
	for _, r := range rows {
		out[r.Status] = r.N
	}
	return out, nil
}

func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// --- Comments ---

// Comment is a comment on a request: a general one, or with Path and Line
// set, one on a line of the diff, as the line read (LineText) at the
// commit it was made on. Outdated is set once a later push changes that
// line.
type Comment struct {
	ID        int64          `db:"id"`
	PullID    int64          `db:"pull_id"`
	AuthorID  sql.NullInt64  `db:"author_id"`
	Author    sql.NullString `db:"author"`
	Body      string         `db:"body"`
	Path      string         `db:"path"`
	Line      int            `db:"line"`
	CommitSHA string         `db:"commit_sha"`
	LineText  string         `db:"line_text"`
	Outdated  bool           `db:"outdated"`
	CreatedAt time.Time      `db:"created_at"`
	UpdatedAt time.Time      `db:"updated_at"`
}

const selectComment = `SELECT c.id, c.pull_id, c.author_id, u.username AS author, c.body, c.path, c.line, c.commit_sha,
	c.line_text, c.outdated, c.created_at, c.updated_at
FROM pull_comments c LEFT JOIN users u ON u.id = c.author_id`

// Comments returns a request's comments, oldest first.
func Comments(ctx context.Context, h db.Handler, pullID int64) ([]Comment, error) {
	var cs []Comment
	err := h.SelectContext(ctx, &cs, h.Rebind(selectComment+` WHERE c.pull_id = ? ORDER BY c.created_at, c.id`), pullID)
	return cs, wrap(err)
}

// CommentByID returns one of a request's comments.
func CommentByID(ctx context.Context, h db.Handler, pullID, id int64) (Comment, error) {
	var c Comment
	err := h.GetContext(ctx, &c, h.Rebind(selectComment+` WHERE c.pull_id = ? AND c.id = ?`), pullID, id)
	return c, wrap(err)
}

// AddComment adds a comment and returns it.
func AddComment(ctx context.Context, h db.Handler, c Comment) (Comment, error) {
	var id int64
	if err := h.GetContext(ctx, &id, h.Rebind(`INSERT INTO pull_comments (pull_id, author_id, body, path, line, commit_sha, line_text)
		VALUES (?, ?, ?, ?, ?, ?, ?) RETURNING id`),
		c.PullID, c.AuthorID, c.Body, c.Path, c.Line, c.CommitSHA, c.LineText); err != nil {
		return Comment{}, wrap(err)
	}
	return CommentByID(ctx, h, c.PullID, id)
}

// UpdateComment changes a comment's text.
func UpdateComment(ctx context.Context, h db.Handler, id int64, body string) error {
	_, err := h.ExecContext(ctx, h.Rebind(`UPDATE pull_comments SET body = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ?`), body, id)
	return wrap(err)
}

// SetOutdated marks a line comment outdated.
func SetOutdated(ctx context.Context, h db.Handler, id int64) error {
	_, err := h.ExecContext(ctx, h.Rebind(`UPDATE pull_comments SET outdated = ? WHERE id = ?`), true, id)
	return wrap(err)
}

// DeleteComment removes a comment.
func DeleteComment(ctx context.Context, h db.Handler, id int64) error {
	_, err := h.ExecContext(ctx, h.Rebind(`DELETE FROM pull_comments WHERE id = ?`), id)
	return wrap(err)
}

// CommentCounts returns how many comments each request has.
func CommentCounts(ctx context.Context, h db.Handler, pullIDs []int64) (map[int64]int, error) {
	out := map[int64]int{}
	if len(pullIDs) == 0 {
		return out, nil
	}
	q, args, err := sqlx.In(`SELECT pull_id, COUNT(*) AS n FROM pull_comments WHERE pull_id IN (?) GROUP BY pull_id`, pullIDs)
	if err != nil {
		return nil, err
	}
	var rows []struct {
		PullID int64 `db:"pull_id"`
		N      int   `db:"n"`
	}
	if err := h.SelectContext(ctx, &rows, h.Rebind(q), args...); err != nil {
		return nil, wrap(err)
	}
	for _, r := range rows {
		out[r.PullID] = r.N
	}
	return out, nil
}

// --- Reviews ---

// Review is someone's verdict on a request at a commit.
type Review struct {
	ID         int64          `db:"id"`
	PullID     int64          `db:"pull_id"`
	ReviewerID sql.NullInt64  `db:"reviewer_id"`
	Reviewer   sql.NullString `db:"reviewer"`
	State      string         `db:"state"`
	Body       string         `db:"body"`
	CommitSHA  string         `db:"commit_sha"`
	CreatedAt  time.Time      `db:"created_at"`
}

const selectReview = `SELECT v.id, v.pull_id, v.reviewer_id, u.username AS reviewer, v.state, v.body, v.commit_sha, v.created_at
FROM pull_reviews v LEFT JOIN users u ON u.id = v.reviewer_id`

// AddReview records a review and returns it.
func AddReview(ctx context.Context, h db.Handler, v Review) (Review, error) {
	var id int64
	if err := h.GetContext(ctx, &id, h.Rebind(`INSERT INTO pull_reviews (pull_id, reviewer_id, state, body, commit_sha) VALUES (?, ?, ?, ?, ?) RETURNING id`),
		v.PullID, v.ReviewerID, v.State, v.Body, v.CommitSHA); err != nil {
		return Review{}, wrap(err)
	}
	var out Review
	err := h.GetContext(ctx, &out, h.Rebind(selectReview+` WHERE v.id = ?`), id)
	return out, wrap(err)
}

// Reviews returns a request's reviews, oldest first.
func Reviews(ctx context.Context, h db.Handler, pullID int64) ([]Review, error) {
	var vs []Review
	err := h.SelectContext(ctx, &vs, h.Rebind(selectReview+` WHERE v.pull_id = ? ORDER BY v.created_at, v.id`), pullID)
	return vs, wrap(err)
}

// Verdicts is each reviewer's latest approval or request for changes, by
// reviewer ID. Plain comments don't change a verdict.
func Verdicts(vs []Review) map[int64]Review {
	out := map[int64]Review{}
	for _, v := range vs {
		if !v.ReviewerID.Valid || v.State == Commented {
			continue
		}
		out[v.ReviewerID.Int64] = v
	}
	return out
}

// --- Activity ---

// Event is an entry in a request's activity log.
type Event struct {
	ID        int64          `db:"id"`
	PullID    int64          `db:"pull_id"`
	ActorID   sql.NullInt64  `db:"actor_id"`
	Actor     sql.NullString `db:"actor"`
	Kind      string         `db:"kind"`
	From      string         `db:"from_value"`
	To        string         `db:"to_value"`
	CreatedAt time.Time      `db:"created_at"`
}

// Log records a change to a request.
func Log(ctx context.Context, h db.Handler, pullID int64, actorID sql.NullInt64, kind, from, to string) error {
	_, err := h.ExecContext(ctx, h.Rebind(`INSERT INTO pull_events (pull_id, actor_id, kind, from_value, to_value) VALUES (?, ?, ?, ?, ?)`),
		pullID, actorID, kind, from, to)
	return wrap(err)
}

// Events returns a request's activity, oldest first.
func Events(ctx context.Context, h db.Handler, pullID int64) ([]Event, error) {
	var es []Event
	err := h.SelectContext(ctx, &es, h.Rebind(`SELECT e.id, e.pull_id, e.actor_id, u.username AS actor, e.kind, e.from_value, e.to_value, e.created_at
		FROM pull_events e LEFT JOIN users u ON u.id = e.actor_id WHERE e.pull_id = ? ORDER BY e.created_at, e.id`), pullID)
	return es, wrap(err)
}

// --- Issues ---

// IssueLink is an issue a request mentions; Closes is set when it says it
// fixes, closes or resolves it.
type IssueLink struct {
	IssueID int64 `db:"issue_id"`
	Closes  bool  `db:"closes"`
}

// LinkedIssue is an issue a request mentions, with what lists show of it.
type LinkedIssue struct {
	IssueLink
	RepoName string `db:"repo_name"`
	Key      string `db:"key"`
	Number   int64  `db:"number"`
	Title    string `db:"title"`
	Status   string `db:"status"`
}

// SetIssueLinks replaces the issues a request mentions.
func SetIssueLinks(ctx context.Context, h db.Handler, pullID int64, links []IssueLink) error {
	if _, err := h.ExecContext(ctx, h.Rebind(`DELETE FROM pull_issues WHERE pull_id = ?`), pullID); err != nil {
		return wrap(err)
	}
	for _, l := range links {
		if _, err := h.ExecContext(ctx, h.Rebind(`INSERT INTO pull_issues (pull_id, issue_id, closes) VALUES (?, ?, ?)`), pullID, l.IssueID, l.Closes); err != nil {
			return wrap(err)
		}
	}
	return nil
}

// Issues returns the issues a request mentions, by number.
func Issues(ctx context.Context, h db.Handler, pullID int64) ([]LinkedIssue, error) {
	var ls []LinkedIssue
	err := h.SelectContext(ctx, &ls, h.Rebind(`SELECT pi.issue_id, pi.closes, r.name AS repo_name, t.key AS key, i.number, i.title, i.status
		FROM pull_issues pi JOIN issues i ON i.id = pi.issue_id JOIN repos r ON r.id = i.repo_id JOIN issue_trackers t ON t.repo_id = i.repo_id
		WHERE pi.pull_id = ? ORDER BY i.number`), pullID)
	return ls, wrap(err)
}

// ForIssue returns the requests that mention an issue, newest first, and
// whether each closes it.
func ForIssue(ctx context.Context, h db.Handler, issueID int64) ([]Row, []bool, error) {
	var rs []struct {
		Row
		Closes bool `db:"closes"`
	}
	q := strings.Replace(selectPull, "SELECT ", "SELECT pi.closes AS closes, ", 1) +
		` JOIN pull_issues pi ON pi.pull_id = p.id WHERE pi.issue_id = ? ORDER BY p.number DESC`
	if err := h.SelectContext(ctx, &rs, h.Rebind(q), issueID); err != nil {
		return nil, nil, wrap(err)
	}
	rows := make([]Row, len(rs))
	closes := make([]bool, len(rs))
	for i, r := range rs {
		rows[i], closes[i] = r.Row, r.Closes
	}
	return rows, closes, nil
}

// --- Settings ---

// RequiredApprovals is how many approvals a repository's requests need
// before they can be merged; 0 means none.
func RequiredApprovals(ctx context.Context, h db.Handler, repoID int64) (int, error) {
	var n []int
	if err := h.SelectContext(ctx, &n, h.Rebind(`SELECT required_approvals FROM pull_settings WHERE repo_id = ?`), repoID); err != nil {
		return 0, wrap(err)
	}
	if len(n) == 0 {
		return 0, nil
	}
	return n[0], nil
}

// SetRequiredApprovals changes how many approvals a repository's requests
// need.
func SetRequiredApprovals(ctx context.Context, h db.Handler, repoID int64, n int) error {
	_, err := h.ExecContext(ctx, h.Rebind(`INSERT INTO pull_settings (repo_id, required_approvals) VALUES (?, ?)
		ON CONFLICT (repo_id) DO UPDATE SET required_approvals = excluded.required_approvals, updated_at = CURRENT_TIMESTAMP`), repoID, n)
	return wrap(err)
}
