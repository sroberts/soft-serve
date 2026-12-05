package web

import (
	"html/template"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/soft-serve/pkg/access"
	"github.com/charmbracelet/soft-serve/pkg/ops"
	"github.com/charmbracelet/soft-serve/pkg/pull"
)

// Pull request pages: a repository's list, one request (its conversation,
// and its changes with comments on lines), and the forms that change them.
// Everything goes through ops.PullService, as the API and MCP do.
//
//	/{repo}/-/pulls                          the list (scope, search)
//	/{repo}/-/pulls/new?head=&base=          open one (GET form, POST open)
//	/{repo}/-/pulls/N                        a request; ?tab=changes for its diff
//	/{repo}/-/pulls/N/edit                   title, description and base
//	/{repo}/-/pulls/N/comment                add a comment, or a line comment (POST)
//	/{repo}/-/pulls/N/review                 approve, ask for changes, or comment (POST)
//	/{repo}/-/pulls/N/merge                  merge it (POST)
//	/{repo}/-/pulls/N/state                  close, reopen, draft or ready (POST)
//	/{repo}/-/pulls/N/comments/ID/edit       change a comment
//	/{repo}/-/pulls/N/comments/ID/delete     delete a comment (confirm)
//	/{repo}/-/pulls/settings                 the merge rule (admins)

// pullScopes are the list's tabs: which statuses each shows.
var pullScopes = []struct {
	Name, Label string
	Statuses    []string
}{
	{"open", "Open", nil},
	{"merged", "Merged", []string{pull.Merged}},
	{"closed", "Closed", []string{pull.Closed}},
	{"all", "All", []string{"all"}},
}

const pullPageSize = 50

func pullURL(repo string, number int64, rest ...string) string {
	return repoURL(repo, "pulls/"+strconv.FormatInt(number, 10)+strings.Join(append([]string{""}, rest...), "/"), "", "")
}

func pullsURL(repo string, q url.Values) string {
	u := repoURL(repo, "pulls", "", "")
	if enc := q.Encode(); enc != "" {
		u += "?" + enc
	}
	return u
}

// pulls routes the pages under /{repo}/-/pulls.
func (h uiHandler) pulls(w http.ResponseWriter, r *http.Request, b *browser, p page, rest string) {
	p.Tab = "pulls"
	parts := strings.Split(rest, "/")
	switch {
	case rest == "":
		if r.Method == http.MethodPost {
			renderNotFound(w, r)
			return
		}
		h.pullList(w, r, b, p)
	case rest == "new":
		h.pullNew(w, r, b, p)
	case rest == "settings":
		h.pullSettings(w, r, b, p)
	default:
		n, err := strconv.ParseInt(parts[0], 10, 64)
		if err != nil || n < 1 {
			h.fail(w, r, p, errNotFound)
			return
		}
		switch {
		case len(parts) == 1:
			if r.Method == http.MethodPost {
				renderNotFound(w, r)
				return
			}
			h.pullPage(w, r, b, p, n)
		case len(parts) == 2 && parts[1] == "edit":
			h.pullEdit(w, r, b, p, n)
		case len(parts) == 2 && (parts[1] == "comment" || parts[1] == "review" || parts[1] == "merge" || parts[1] == "state"):
			if r.Method != http.MethodPost {
				http.Redirect(w, r, pullURL(p.Repo.Name, n), http.StatusSeeOther)
				return
			}
			h.pullAction(w, r, b, p, n, parts[1])
		case len(parts) == 4 && parts[1] == "comments" && (parts[3] == "edit" || parts[3] == "delete"):
			id, err := strconv.ParseInt(parts[2], 10, 64)
			if err != nil {
				h.fail(w, r, p, errNotFound)
				return
			}
			h.pullCommentChange(w, r, b, p, n, id, parts[3])
		default:
			h.fail(w, r, p, errNotFound)
		}
	}
}

// --- The list ---

type pullListData struct {
	Scopes   []issueScopeLink
	Scope    string
	Query    string
	Pulls    []ops.Pull
	Total    int
	PrevURL  string
	NextURL  string
	Filtered bool
	ClearURL string
	CanWrite bool
	IsAdmin  bool
	Key      string
	// Counts are the open, merged and closed totals, for the tabs.
	Counts map[string]int
}

func (h uiHandler) pullList(w http.ResponseWriter, r *http.Request, b *browser, p page) {
	svc := b.service()
	repo := p.Repo.Name
	in := r.URL.Query()
	level := access.ParseAccessLevel(p.Repo.Access)
	d := &pullListData{
		Scope: in.Get("scope"), Query: strings.TrimSpace(in.Get("q")),
		CanWrite: b.user != nil && level >= access.ReadWriteAccess,
		IsAdmin:  b.user != nil && level >= access.AdminAccess,
	}
	q := ops.PullQuery{Repo: repo, Query: d.Query, Limit: pullPageSize}
	q.Offset, _ = strconv.Atoi(in.Get("offset"))
	q.Offset = max(q.Offset, 0)
	found := false
	for _, s := range pullScopes {
		if s.Name == d.Scope {
			q.Status, found = s.Statuses, true
		}
	}
	if !found {
		d.Scope = "open"
	}
	l, err := svc.ListPulls(r.Context(), q)
	if err != nil {
		h.opsFail(w, r, b, p, err)
		return
	}
	d.Pulls, d.Total = l.PullRequests, l.Total
	d.Counts, _ = svc.PullCounts(r.Context(), repo)
	if t, err := svc.IssueTracker(r.Context(), repo); err == nil {
		d.Key = t.Key
	}
	for _, s := range pullScopes {
		v := url.Values{}
		if s.Name != "open" {
			v.Set("scope", s.Name)
		}
		if d.Query != "" {
			v.Set("q", d.Query)
		}
		d.Scopes = append(d.Scopes, issueScopeLink{Name: s.Name, Label: s.Label, URL: pullsURL(repo, v), Current: s.Name == d.Scope})
	}
	keepQ := func(edit func(url.Values)) string {
		v := keep(in, "scope", "q")
		edit(v)
		return pullsURL(repo, v)
	}
	if q.Offset > 0 {
		d.PrevURL = keepQ(func(v url.Values) {
			if o := q.Offset - pullPageSize; o > 0 {
				v.Set("offset", strconv.Itoa(o))
			}
		})
	}
	if q.Offset+len(l.PullRequests) < l.Total {
		d.NextURL = keepQ(func(v url.Values) { v.Set("offset", strconv.Itoa(q.Offset+pullPageSize)) })
	}
	d.Filtered = d.Query != ""
	d.ClearURL = keepQ(func(v url.Values) { v.Del("q") })
	p.Title = "Pull requests · " + repo
	p.Data = d
	h.render(w, r, "pulls", p)
}

// --- Opening one ---

type pullNewData struct {
	Base, Head         string
	Title, Description string
	Draft              bool
	Branches           []string
	Compare            *Compare
	CompareErr         string
	Err                string
}

func (h uiHandler) pullNew(w http.ResponseWriter, r *http.Request, b *browser, p page) {
	svc := b.service()
	p.Title = "New pull request · " + p.Repo.Name
	level := access.ParseAccessLevel(p.Repo.Access)
	if b.user == nil || level < access.ReadWriteAccess {
		h.opsFail(w, r, b, p, errForbiddenFor(b))
		return
	}
	refs, err := b.listRefs(r.Context(), p.Repo.Name, false)
	if err != nil {
		h.fail(w, r, p, err)
		return
	}
	in := r.URL.Query()
	d := &pullNewData{Base: in.Get("base"), Head: in.Get("head")}
	for _, br := range refs.Branches {
		d.Branches = append(d.Branches, br.Name)
	}
	if r.Method == http.MethodPost {
		f, ferr := readForm(w, r)
		if ferr == nil {
			d.Base, d.Head = f.Get("base"), f.Get("head")
			d.Title, d.Description, d.Draft = f.Get("title"), f.Get("description"), checked(f, "draft")
			var opened ops.Pull
			if opened, err = svc.OpenPull(r.Context(), p.Repo.Name, ops.PullCreate{
				Base: d.Base, Head: d.Head, Title: d.Title, Description: d.Description, Draft: d.Draft,
			}); err == nil {
				http.Redirect(w, r, withDone(pullURL(p.Repo.Name, opened.Number), "pull-opened"), http.StatusSeeOther)
				return
			}
		} else {
			err = ferr
		}
	}
	if d.Base == "" {
		d.Base = refs.DefaultBranch
	}
	if d.Head != "" && d.Head != d.Base {
		if c, cerr := b.compare(r.Context(), p.Repo.Name, d.Base, d.Head, diffOpts{}); cerr == nil {
			d.Compare = &c
		} else {
			d.CompareErr = pageMessage(cerr)
		}
		if d.Title == "" && r.Method != http.MethodPost {
			d.Title = svc.DefaultPullTitle(r.Context(), p.Repo.Name, d.Base, d.Head)
		}
	}
	p.Data = d
	if r.Method == http.MethodPost {
		h.renderForm(w, r, b, p, "pullnew", err, func(m string) { d.Err = m })
		return
	}
	h.render(w, r, "pullnew", p)
}

// --- One request ---

type pullItem struct {
	At      time.Time
	Event   *ops.PullEvent
	Comment *ops.PullComment
	Review  *ops.PullReview
	Body    template.HTML
	CanEdit bool
}

// pullLine is one line of a request's diff, with the comments on it.
type pullLine struct {
	diffLine
	Comments []pullLineComment
	// CommentURL opens a comment form under the line; Form is set on the
	// line it's open under.
	CommentURL string
	Form       bool
	ID         string
}

type pullLineComment struct {
	Comment ops.PullComment
	Body    template.HTML
	CanEdit bool
}

type pullFile struct {
	fileDiff
	Rows []pullLine
}

type pullData struct {
	Pull        ops.PullDetail
	Description template.HTML
	Timeline    []pullItem
	// Tab is "conversation" or "changes".
	Tab                   string
	ConversationURL       string
	ChangesURL            string
	CanWrite, CanComment  bool
	CanReview, IsAuthor   bool
	Compare               *Compare
	CompareErr            string
	Diff                  diffView
	Files                 []pullFile
	Methods               []string
	Method                string
	Verdicts              []ops.PullReview
	LinePath              string
	LineNo                int
	CommentErr, ReviewErr string
	MergeErr, StateErr    string
	LineErr               string
	CommentDraft          string
	ReviewDraft           string
	Back                  string
	// Outdated counts line comments a later push left behind.
	Outdated int
	// FormPlaced is set when a line's comment form is in the diff.
	FormPlaced bool
}

// pullDetail loads a request for its page.
func (h uiHandler) pullDetail(r *http.Request, b *browser, p page, n int64) (*pullData, error) {
	svc := b.service()
	pd, err := svc.Pull(r.Context(), p.Repo.Name, n)
	if err != nil {
		return nil, err
	}
	level := access.ParseAccessLevel(p.Repo.Access)
	q := r.URL.Query()
	d := &pullData{
		Pull:        pd,
		Description: markdownFor(p.Repo.Name, pd.Description),
		Tab:         "conversation",
		CanWrite:    b.user != nil && level >= access.ReadWriteAccess,
		CanComment:  b.user != nil,
		IsAuthor:    b.user != nil && pd.Author == b.user.Username(),
		Back:        pullURL(p.Repo.Name, n),
	}
	d.CanReview = d.CanWrite && pull.IsActive(pd.Status)
	if q.Get("tab") == "changes" {
		d.Tab = "changes"
	}
	d.ConversationURL = pullURL(p.Repo.Name, n)
	d.ChangesURL = pullURL(p.Repo.Name, n) + "?tab=changes"
	if m := pd.Mergeability; m != nil {
		d.Methods = m.Methods
		if len(d.Methods) > 0 {
			d.Method = d.Methods[0]
		}
	}

	// The latest verdict of each reviewer.
	latest := map[string]int{}
	for _, v := range pd.Reviews {
		if v.State == pull.Commented {
			continue
		}
		if i, ok := latest[v.Reviewer]; ok {
			d.Verdicts[i] = v
			continue
		}
		latest[v.Reviewer] = len(d.Verdicts)
		d.Verdicts = append(d.Verdicts, v)
	}

	for i := range pd.Activity {
		e := &pd.Activity[i]
		if e.Kind == pull.EventCreated {
			continue
		}
		d.Timeline = append(d.Timeline, pullItem{At: e.CreatedAt, Event: e})
	}
	for i := range pd.Comments {
		c := &pd.Comments[i]
		mine := b.user != nil && c.Author == b.user.Username()
		if c.Outdated {
			d.Outdated++
		}
		d.Timeline = append(d.Timeline, pullItem{
			At: c.CreatedAt, Comment: c, Body: markdownFor(p.Repo.Name, c.Body),
			CanEdit: b.user != nil && (mine || level >= access.AdminAccess),
		})
	}
	for i := range pd.Reviews {
		v := &pd.Reviews[i]
		d.Timeline = append(d.Timeline, pullItem{At: v.CreatedAt, Review: v, Body: markdownFor(p.Repo.Name, v.Body)})
	}
	sort.SliceStable(d.Timeline, func(i, j int) bool { return d.Timeline[i].At.Before(d.Timeline[j].At) })

	opts := diffOpts{IgnoreWhitespace: q.Get("w") == "1", Path: q.Get("path")}
	if d.Tab != "changes" {
		opts = diffOpts{}
	}
	c, err := b.compare(r.Context(), p.Repo.Name, pd.DiffBase, pd.DiffHead, opts)
	if err != nil {
		if statusFor(err) == http.StatusInternalServerError {
			return nil, err
		}
		d.CompareErr = pageMessage(err)
		return d, nil
	}
	d.Compare = &c
	if d.Tab == "changes" {
		d.LinePath = q.Get("file")
		d.LineNo, _ = strconv.Atoi(q.Get("line"))
		d.Diff = newDiffView(pullURL(p.Repo.Name, n), keep(q, "tab", "w", "path"), c.Files, c.Patch, c.PatchTruncated)
		d.Files = pullFiles(d, p.Repo.Name, n, keep(q, "w", "path"), b, level)
	}
	return d, nil
}

// pullFiles lays out a request's diff with its comments on their lines,
// and a link on each line of the head to comment on it.
func pullFiles(d *pullData, repo string, n int64, q url.Values, b *browser, level access.AccessLevel) []pullFile {
	type key struct {
		path string
		line int
	}
	byLine := map[key][]pullLineComment{}
	for _, c := range d.Pull.Comments {
		if c.Path == "" || c.Outdated {
			continue
		}
		mine := b.user != nil && c.Author == b.user.Username()
		byLine[key{c.Path, c.Line}] = append(byLine[key{c.Path, c.Line}], pullLineComment{
			Comment: c, Body: markdownFor(repo, c.Body),
			CanEdit: b.user != nil && (mine || level >= access.AdminAccess),
		})
	}
	commentable := d.CanComment && pull.IsActive(d.Pull.Status) && !d.Pull.HeadMissing
	out := make([]pullFile, 0, len(d.Diff.Files))
	for _, f := range d.Diff.Files {
		pf := pullFile{fileDiff: f}
		for _, l := range f.Lines {
			pl := pullLine{diffLine: l}
			if l.New > 0 && (l.Kind == "add" || l.Kind == "ctx") {
				pl.ID = f.ID + "-L" + strconv.Itoa(l.New)
				pl.Comments = byLine[key{f.Path, l.New}]
				if commentable && f.Status != "deleted" {
					v := url.Values{}
					for k, vs := range q {
						v[k] = vs
					}
					v.Set("tab", "changes")
					v.Set("file", f.Path)
					v.Set("line", strconv.Itoa(l.New))
					pl.CommentURL = pullURL(repo, n) + "?" + v.Encode() + "#" + pl.ID
					pl.Form = d.LinePath == f.Path && d.LineNo == l.New
					d.FormPlaced = d.FormPlaced || pl.Form
				}
			}
			pf.Rows = append(pf.Rows, pl)
		}
		out = append(out, pf)
	}
	return out
}

// pullPage shows a request.
func (h uiHandler) pullPage(w http.ResponseWriter, r *http.Request, b *browser, p page, n int64) {
	d, err := h.pullDetail(r, b, p, n)
	if err != nil {
		h.opsFail(w, r, b, p, err)
		return
	}
	p.Title = d.Pull.ID + " " + d.Pull.Title
	p.Data = d
	h.render(w, r, "pull", p)
}

// pullAction carries out one of a request's forms: a comment, a review, a
// merge or a change of state.
func (h uiHandler) pullAction(w http.ResponseWriter, r *http.Request, b *browser, p page, n int64, action string) {
	svc := b.service()
	ctx := r.Context()
	f, err := readForm(w, r)
	back := pullURL(p.Repo.Name, n)
	var body string
	if err == nil {
		body = f.Get("body")
		switch action {
		case "comment":
			line, _ := strconv.Atoi(f.Get("line"))
			var c ops.PullComment
			if c, err = svc.AddPullComment(ctx, p.Repo.Name, n, ops.PullCommentInput{Body: body, Path: f.Get("path"), Line: line}); err == nil {
				dest := withDone(back, "comment-added") + "#comment-" + strconv.FormatInt(c.ID, 10)
				if c.Path != "" {
					v := keep(f, "w")
					if pf := f.Get("path_filter"); pf != "" {
						v.Set("path", pf)
					}
					v.Set("tab", "changes")
					v.Set("done", "comment-added")
					dest = back + "?" + v.Encode() + "#comment-" + strconv.FormatInt(c.ID, 10)
				}
				http.Redirect(w, r, dest, http.StatusSeeOther)
				return
			}
		case "review":
			var v ops.PullReview
			if v, err = svc.ReviewPull(ctx, p.Repo.Name, n, ops.PullReviewInput{State: f.Get("state"), Body: body}); err == nil {
				http.Redirect(w, r, withDone(back, "review-added")+"#review-"+strconv.FormatInt(v.ID, 10), http.StatusSeeOther)
				return
			}
		case "merge":
			if _, err = svc.MergePull(ctx, p.Repo.Name, n, ops.PullMerge{
				Method: f.Get("method"), DeleteBranch: checked(f, "delete_branch"), ExpectHead: f.Get("expect_head"),
			}); err == nil {
				http.Redirect(w, r, withDone(back, "pull-merged"), http.StatusSeeOther)
				return
			}
		case "state":
			st := f.Get("status")
			if _, err = svc.UpdatePull(ctx, p.Repo.Name, n, ops.PullUpdate{Status: &st}); err == nil {
				http.Redirect(w, r, withDone(back, "pull-"+st), http.StatusSeeOther)
				return
			}
		}
	}
	if action == "comment" && f.Get("path") != "" {
		// Back to the line the comment was for, with the form open.
		v := url.Values{"tab": {"changes"}, "file": {f.Get("path")}, "line": {f.Get("line")}}
		if pf := f.Get("path_filter"); pf != "" {
			v.Set("path", pf)
		}
		if f.Get("w") == "1" {
			v.Set("w", "1")
		}
		r.URL.RawQuery = v.Encode()
	}
	d, derr := h.pullDetail(r, b, p, n)
	if derr != nil {
		h.opsFail(w, r, b, p, derr)
		return
	}
	p.Title = d.Pull.ID + " " + d.Pull.Title
	p.Data = d
	h.renderForm(w, r, b, p, "pull", err, func(m string) {
		switch action {
		case "comment":
			if f.Get("path") != "" {
				d.LineErr, d.CommentDraft = m, body
				return
			}
			d.CommentErr, d.CommentDraft = m, body
		case "review":
			d.ReviewErr, d.ReviewDraft = m, body
		case "merge":
			d.MergeErr = m
		case "state":
			d.StateErr = m
		}
	})
}

// --- Editing ---

type pullEditData struct {
	ID, Title, Description, Base string
	Number                       int64
	Branches                     []string
	Err                          string
}

func (h uiHandler) pullEdit(w http.ResponseWriter, r *http.Request, b *browser, p page, n int64) {
	svc := b.service()
	pd, err := svc.Pull(r.Context(), p.Repo.Name, n)
	if err != nil {
		h.opsFail(w, r, b, p, err)
		return
	}
	p.Title = "Edit " + pd.ID
	d := &pullEditData{ID: pd.ID, Number: n, Title: pd.Title, Description: pd.Description, Base: pd.Base}
	if refs, err := b.listRefs(r.Context(), p.Repo.Name, false); err == nil {
		for _, br := range refs.Branches {
			if br.Name != pd.Head {
				d.Branches = append(d.Branches, br.Name)
			}
		}
	}
	p.Data = d
	if r.Method != http.MethodPost {
		if b.user == nil || access.ParseAccessLevel(p.Repo.Access) < access.ReadWriteAccess {
			h.opsFail(w, r, b, p, errForbiddenFor(b))
			return
		}
		h.render(w, r, "pulledit", p)
		return
	}
	f, err := readForm(w, r)
	if err == nil {
		d.Title, d.Description = f.Get("title"), f.Get("description")
		u := ops.PullUpdate{Title: &d.Title, Description: &d.Description}
		if f.Has("base") && pd.Status != pull.Merged {
			d.Base = f.Get("base")
			u.Base = &d.Base
		}
		if _, err = svc.UpdatePull(r.Context(), p.Repo.Name, n, u); err == nil {
			http.Redirect(w, r, withDone(pullURL(p.Repo.Name, n), "pull-saved"), http.StatusSeeOther)
			return
		}
	}
	h.renderForm(w, r, b, p, "pulledit", err, func(m string) { d.Err = m })
}

type pullCommentEditData struct {
	ID      string
	Number  int64
	Comment ops.PullComment
	Body    string
	Back    string
	Err     string
}

func (h uiHandler) pullCommentChange(w http.ResponseWriter, r *http.Request, b *browser, p page, n, id int64, op string) {
	svc := b.service()
	pd, err := svc.Pull(r.Context(), p.Repo.Name, n)
	if err != nil {
		h.opsFail(w, r, b, p, err)
		return
	}
	var c *ops.PullComment
	for k := range pd.Comments {
		if pd.Comments[k].ID == id {
			c = &pd.Comments[k]
		}
	}
	if c == nil {
		h.fail(w, r, p, errNotFound)
		return
	}
	anchor := "#comment-" + strconv.FormatInt(id, 10)
	back := pullURL(p.Repo.Name, n)
	if c.Path != "" && !c.Outdated {
		back += "?tab=changes"
	}
	if op == "delete" {
		if r.Method == http.MethodPost {
			if _, err := readForm(w, r); err != nil {
				h.opsFail(w, r, b, p, err)
				return
			}
			if err := svc.DeletePullComment(r.Context(), p.Repo.Name, n, id); err != nil {
				h.opsFail(w, r, b, p, err)
				return
			}
			http.Redirect(w, r, withDone(back, "comment-deleted"), http.StatusSeeOther)
			return
		}
		p.Title = "Delete comment · " + pd.ID
		p.Data = confirmData{
			Heading: "Delete this comment?",
			What:    excerpt(c.Body, 80),
			Message: "It's removed from " + pd.ID + " for good.",
			Action:  pullURL(p.Repo.Name, n, "comments", strconv.FormatInt(id, 10), "delete"),
			Button:  "Delete comment",
			Cancel:  back + anchor,
		}
		h.render(w, r, "confirm", p)
		return
	}
	d := &pullCommentEditData{ID: pd.ID, Number: n, Comment: *c, Body: c.Body, Back: back + anchor}
	p.Title = "Edit comment · " + pd.ID
	p.Data = d
	if r.Method != http.MethodPost {
		h.render(w, r, "pullcommentedit", p)
		return
	}
	f, err := readForm(w, r)
	if err == nil {
		d.Body = f.Get("body")
		if _, err = svc.UpdatePullComment(r.Context(), p.Repo.Name, n, id, d.Body); err == nil {
			http.Redirect(w, r, withDone(back, "comment-saved")+anchor, http.StatusSeeOther)
			return
		}
	}
	h.renderForm(w, r, b, p, "pullcommentedit", err, func(m string) { d.Err = m })
}

// --- The merge rule ---

type pullSettingsData struct {
	RequiredApprovals int
	Err               string
}

func (h uiHandler) pullSettings(w http.ResponseWriter, r *http.Request, b *browser, p page) {
	svc := b.service()
	p.Title = "Merge rule · " + p.Repo.Name
	s, err := svc.PullSettings(r.Context(), p.Repo.Name)
	if err != nil {
		h.opsFail(w, r, b, p, err)
		return
	}
	d := &pullSettingsData{RequiredApprovals: s.RequiredApprovals}
	p.Data = d
	if r.Method != http.MethodPost {
		if b.user == nil || access.ParseAccessLevel(p.Repo.Access) < access.AdminAccess {
			h.opsFail(w, r, b, p, errForbiddenFor(b))
			return
		}
		h.render(w, r, "pullsettings", p)
		return
	}
	f, err := readForm(w, r)
	if err == nil {
		n, perr := strconv.Atoi(strings.TrimSpace(f.Get("required_approvals")))
		if perr != nil {
			err = ops.Invalid("required approvals is a number, such as 1")
		} else {
			d.RequiredApprovals = n
			if _, err = svc.SetPullSettings(r.Context(), p.Repo.Name, ops.PullSettings{RequiredApprovals: n}); err == nil {
				http.Redirect(w, r, withDone(repoURL(p.Repo.Name, "pulls", "", ""), "pull-rule-saved"), http.StatusSeeOther)
				return
			}
		}
	}
	h.renderForm(w, r, b, p, "pullsettings", err, func(m string) { d.Err = m })
}

// --- For templates ---

// stateFormArgs is a button that moves a request to another status.
type stateFormArgs struct {
	Repo          string
	Number        int64
	Status, Label string
}

// pullStatusIcon draws a request's status.
func pullStatusIcon(status string) template.HTML {
	name := map[string]string{pull.Open: "pull", pull.Draft: "draft", pull.Merged: "merge", pull.Closed: "close"}[status]
	if name == "" {
		name = "pull"
	}
	return template.HTML(`<span class="prstat prs-` + template.HTMLEscapeString(status) + `">` + string(icon(name)) + `</span>`) //nolint:gosec // fixed markup
}

// pullEventText says what a change in a request's activity did, after the
// actor's name.
func pullEventText(e ops.PullEvent) string {
	switch e.Kind {
	case pull.EventTitle:
		return "renamed it from “" + e.From + "”"
	case pull.EventDescription:
		return "changed the description"
	case pull.EventBase:
		return "changed the base from " + e.From + " to " + e.To
	case pull.EventStatus:
		switch {
		case e.To == pull.Closed:
			return "closed it"
		case e.From == pull.Closed:
			return "reopened it"
		case e.To == pull.Draft:
			return "made it a draft"
		case e.To == pull.Open:
			return "marked it ready for review"
		}
		return "set the status to " + pull.StatusLabel(e.To)
	case pull.EventPushed:
		return "pushed new commits"
	case pull.EventMerged:
		if e.To == pull.MethodPush {
			return "merged it by pushing to the base"
		}
		return "merged it (" + strings.ToLower(pull.MethodLabel(e.To)) + ")"
	case pull.EventBranchDelete:
		return "deleted the branch " + e.To
	}
	return e.Kind
}

func pullEventIcon(e ops.PullEvent) template.HTML {
	switch e.Kind {
	case pull.EventTitle, pull.EventDescription:
		return icon("pencil")
	case pull.EventBase:
		return icon("branch")
	case pull.EventStatus:
		return pullStatusIcon(e.To)
	case pull.EventPushed:
		return icon("commit")
	case pull.EventMerged:
		return icon("merge")
	case pull.EventBranchDelete:
		return icon("branch")
	}
	return icon("opened")
}

func reviewLabel(state string) string {
	switch state {
	case pull.Approved:
		return "approved"
	case pull.ChangesRequested:
		return "asked for changes"
	}
	return "reviewed"
}
