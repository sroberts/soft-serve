package web

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	gopath "path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"charm.land/log/v2"
	"github.com/charmbracelet/soft-serve/pkg/access"
	"github.com/charmbracelet/soft-serve/pkg/audit"
	"github.com/charmbracelet/soft-serve/pkg/config"
	"github.com/charmbracelet/soft-serve/pkg/issue"
	"github.com/charmbracelet/soft-serve/pkg/ops"
	"github.com/charmbracelet/soft-serve/pkg/proto"
	"github.com/charmbracelet/soft-serve/pkg/pull"
	"github.com/charmbracelet/soft-serve/pkg/utils"
	"github.com/dustin/go-humanize"
)

// The web pages. Every page is server-rendered HTML under a strict
// Content-Security-Policy; changes are plain form posts. Three scripts of
// our own add to that: copy.js shows copy buttons on every page, issues.js
// gives the issue views shortcuts, menus and the board, and behind Outpost
// frame.js links home to the portal. Every page works without them.
//
// Routes, with repository names that may contain slashes:
//
//	/                              repositories
//	/{repo}                        summary: files at the default branch, README
//	/{repo}/-/tree?ref=&path=      a directory
//	/{repo}/-/blob?ref=&path=      a file; &lines=10-25 selects lines
//	/{repo}/-/raw?ref=&path=       a file's bytes
//	/{repo}/-/find?ref=&q=         files by name
//	/{repo}/-/commits?ref=&page=   history; &q= and &author= search it
//	/{repo}/-/commit/{sha}         one commit and its diff (&view=split,
//	                               &w=1 without whitespace, &path= one file)
//	/{repo}/-/refs                 branches and tags
//	/{repo}/-/blame?ref=&path=     who last changed each line of a file
//	/{repo}/-/compare?base=&head=  what head has that base doesn't
//	/{repo}/-/search?ref=&q=       text in the files
//	/{repo}/-/archive?ref=&format= a snapshot as .tar.gz or .zip
//	/{repo}/-/commits.atom?ref=    an Atom feed of the history
//	/{repo}/-/access               your access, and collaborators (admins)
//	/{repo}/-/insights?ref=        languages, contributors and activity
//	/-/me                          your account
//	/-/new                         create or import a repository
//	/-/admin/...                   users and server settings (admins)
//
// The pages that change things are in ui_manage.go, your account's forms
// in ui_account.go, and server administration in ui_admin.go.
//	/-/static/...                  stylesheets, icons and the web app manifest

//go:embed ui_templates/*.html ui_static/*
var uiFS embed.FS

var uiTemplates = template.Must(template.New("").Funcs(template.FuncMap{
	"ago":            ago,
	"keepFlags":      keepFlags,
	"shellWord":      shellWord,
	"bytes":          func(n int64) string { return humanize.Bytes(uint64(max(n, 0))) }, //nolint:gosec
	"comma":          func(n int) string { return humanize.Comma(int64(n)) },
	"short":          func(s string) string { return s[:min(len(s), 7)] },
	"repoURL":        repoURL,
	"pathParts":      pathParts,
	"parentDir":      parentDir,
	"commitsURL":     commitsURL,
	"authorURL":      authorURL,
	"lineURL":        lineURL,
	"linesURL":       linesURL,
	"distance":       distanceText,
	"agoPtr":         agoPtr,
	"static":         staticURL,
	"body":           messageBody,
	"dataPath":       dataPath,
	"archiveURL":     archiveURL,
	"compareURL":     compareURL,
	"accessText":     accessText,
	"mark":           markMatches,
	"breakable":      breakable,
	"eventLabel":     eventLabel,
	"confirmPattern": confirmPattern,
	"isAdmin":        func(level string) bool { return level == access.AdminAccess.String() },
	"canWrite":       canWrite,
	"levels":         func() []string { return accessLevels },
	"accessLabel":    accessLabel,
	"deref":          func(b *bool) bool { return b != nil && *b },
	"hookForm":       hookFormArgs,
	"deleteRefURL":   deleteRefURL,
	"keyShort":       keyShort,
	"adminUserURL":   adminUserURL,
	"statusIcon":     statusIcon,
	"icon":           icon,
	"entryIcon":      entryIcon,
	"eventIcon":      eventIcon,
	"diffIcon":       diffIcon,
	"refIcon":        refIcon,
	"priorityIcon":   priorityIcon,
	"statusLabel":    issue.StatusLabel,
	"priorityLabel":  func(name string) string { n, _ := issue.ParsePriority(name); return issue.PriorityLabel(n) },
	"labelDot":       labelDot,
	"labelColors":    labelColors,
	"dotFor":         dotFor,
	"eventText":      eventText,
	"lower":          strings.ToLower,
	"showWho":        showWho,
	"idURL":          idURL,
	"projectURL":     func(repo string, id int64) string { return projectURL(repo, id) },
	"cycleURL":       func(repo string, n int64) string { return cycleURL(repo, n) },
	"projectStatus":  issue.ProjectStatusLabel,
	"qArgs": func(i ops.Issue, back string) qArgs {
		return qArgs{Issue: i, Back: back, Statuses: issue.Statuses, Priorities: issue.PriorityNames}
	},
	"qWide": func(i ops.Issue, back string) qArgs {
		return qArgs{Issue: i, Back: back, Statuses: issue.Statuses, Priorities: issue.PriorityNames, Wide: true}
	},
	"row": func(i ops.Issue, colors map[string]string, canWrite bool, back, viewer string, solo, global bool) rowArgs {
		return rowArgs{Issue: i, Colors: colors, CanWrite: canWrite, Back: back, Viewer: viewer, Solo: solo, Global: global}
	},
	"filterArgs": func(d *issueListData, viewer string, solo bool) filterArgs {
		return filterArgs{D: d, Viewer: viewer, Solo: solo}
	},
	"inc": func(n int) int { return n + 1 },
	"projectNameURL": func(repo, name string) string {
		return repoURL(repo, "issues/project", "", "") + "?name=" + url.QueryEscape(name)
	},
	"groupArgs": func(gs []issueGroup, colors map[string]string, canWrite bool, back, viewer string, solo bool) groupArgs {
		return groupArgs{Groups: gs, Colors: colors, CanWrite: canWrite, Back: back, Viewer: viewer, Solo: solo}
	},
	"issuesNav": func(repo, current string) issuesNavArgs { return issuesNavArgs{Repo: repo, Current: current} },
	"viewRow": func(repo, current string, scopes []issueScopeLink, newURL string) issuesNavArgs {
		return issuesNavArgs{Repo: repo, Current: current, Scopes: scopes, New: newURL}
	},
	"dateText": dateText,
	"daysLeft": daysLeft,
	"hasLabel": func(labels []string, name string) bool {
		return slices.ContainsFunc(labels, func(l string) bool { return strings.EqualFold(l, name) })
	},
	"issueURL": func(repo string, n int64, rest ...string) string { return issueURL(repo, n, rest...) },
	"commentURL": func(repo string, n, id int64, op string) string {
		return issueURL(repo, n, "comments", strconv.FormatInt(id, 10), op)
	},
	"pullURL": func(repo string, n int64, rest ...string) string { return pullURL(repo, n, rest...) },
	"pullCommentURL": func(repo string, n, id int64, op string) string {
		return pullURL(repo, n, "comments", strconv.FormatInt(id, 10), op)
	},
	"pullStatusIcon":  pullStatusIcon,
	"pullStatusLabel": pull.StatusLabel,
	"pullEventText":   pullEventText,
	"pullEventIcon":   pullEventIcon,
	"methodLabel":     pull.MethodLabel,
	"reviewLabel":     reviewLabel,
	"stateForm": func(repo string, n int64, status, label string) stateFormArgs {
		return stateFormArgs{Repo: repo, Number: n, Status: status, Label: label}
	},
	"newPullURL": func(repo, base, head string) string {
		return repoURL(repo, "pulls/new", "", "") + "?" + url.Values{"base": {base}, "head": {head}}.Encode()
	},
}).ParseFS(uiFS, "ui_templates/*.html"))

// uiHandler serves the web pages.
type uiHandler struct {
	verifier *outpostVerifier
}

// page is what every template gets.
type page struct {
	Title    string
	SiteName string
	// SignedIn is the Outpost user, when the gateway fronts us; SoftServe
	// is the Soft Serve account their access comes from, if any.
	SignedIn  string
	SoftServe string
	// Admin is set for a server admin, who gets a link to administration.
	Admin bool
	Repo  *RepoInfo
	Ref   string
	Tab   string
	// RepoHome is set on a repository's front page, the one page that
	// shows its description, clone URLs and downloads. Deeper pages lead
	// with what they show instead.
	RepoHome bool
	// Feed is an Atom feed for the page, if it has one.
	Feed string
	// Solo is set on issue views when the server has one user, so the
	// views leave out who's assigned or leads: it's always them.
	Solo bool
	// Script loads the issue views' script, which adds keyboard shortcuts,
	// menus that change things in place, and dragging on the board. Every
	// page works without it.
	Script bool
	// Notice says what the change that led here did, and Undo, if set, is
	// a one-click way to reverse it, shown beside it.
	Notice string
	Undo   *undoForm
	Data   any
	// Outpost is set when Outpost's gateway fronts us, so the pages link
	// the operator's theme: the mode it names, "light", "dark" or "auto".
	Outpost string
	// Frame is set when Outpost's gateway fronts us, so the pages load
	// frame.js, which reads /.outpost/frame.json and links home to the
	// portal. It's separate from Outpost: the gateway names a theme only
	// for a signed-in request, and the way home is wanted on every page.
	Frame bool
	// refMenu builds the branch and tag switcher; see RefMenu.
	refMenu func(current string) *RefMenu
}

func (h uiHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	post := r.Method == http.MethodPost
	if r.Method != http.MethodGet && r.Method != http.MethodHead && !post {
		// Pages are read, and forms are posted. Anything else is a path
		// no route has, as it was before the pages existed.
		renderNotFound(w, r)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/-/static/") {
		serveStatic(w, r)
		return
	}
	if r.URL.Path == "/favicon.ico" {
		// Browsers and tools ask here whatever the page links; answer
		// with the mark rather than a not-found page.
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "public, max-age=86400")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		writeBody(w, r, http.StatusOK, staticBody("favicon-32.png"))
		return
	}

	c, err := identifyCaller(r, h.verifier)
	if err != nil {
		w.Header().Set("WWW-Authenticate", `Basic realm="Soft Serve" charset="UTF-8", Token`)
		h.renderError(w, r, nil, http.StatusUnauthorized, "Those credentials aren't valid.")
		return
	}
	r = r.WithContext(audit.WithOrigin(r.Context(), audit.Origin{Interface: audit.Web, Gateway: c.outpostUser}))
	if post && proto.IsReadOnly(c.user) {
		h.renderError(w, r, nil, http.StatusForbidden, "You signed in with a read-only access token, which can't change anything. Use a token with write access.")
		return
	}
	b := newCallerBrowser(r, c, h.verifier)
	p := page{SiteName: config.FromContext(r.Context()).Name, SignedIn: c.outpostUser}
	if c.user != nil {
		p.SoftServe = c.user.Username()
		p.Admin = c.user.IsAdmin()
	}
	if !post {
		p.Notice = notices[r.URL.Query().Get("done")]
	}

	rest := strings.Trim(r.URL.Path, "/")
	switch rest {
	case "":
		if !post {
			h.index(w, r, b, p)
			return
		}
	case "-/me":
		if !post {
			h.account(w, r, b, p)
			return
		}
	case "-/new":
		h.newRepo(w, r, b, p)
		return
	case "-/admin":
		h.admin(w, r, b, p, "")
		return
	case "-/issues":
		if !post {
			h.myIssues(w, r, b, p)
			return
		}
	}
	if action, ok := strings.CutPrefix(rest, "-/admin/"); ok {
		h.admin(w, r, b, p, action)
		return
	}
	if action, ok := strings.CutPrefix(rest, "-/me/"); ok {
		h.accountAction(w, r, b, p, action)
		return
	}
	name, action, _ := strings.Cut(rest, "/-/")
	if post && !isFormAction(action) {
		renderNotFound(w, r)
		return
	}
	// Redirect only a valid repository name: anything else (a leading "\\",
	// say, which browsers read as "//") could send the visitor off-site.
	if trimmed, ok := strings.CutSuffix(name, ".git"); ok && action == "" && utils.ValidateRepo(trimmed) == nil {
		http.Redirect(w, r, repoURL(trimmed, "", "", ""), http.StatusMovedPermanently)
		return
	}
	ctx := r.Context()
	info, err := b.repo(ctx, name)
	if err != nil {
		h.fail(w, r, p, err)
		return
	}
	if counts, err := b.service().PullCounts(ctx, info.Name); err == nil {
		info.OpenPulls = counts["open"]
	}
	p.Repo = &info
	p.Title = info.Name
	q := r.URL.Query()
	p.Ref = q.Get("ref")
	if !info.Empty {
		p.refMenu = refMenuFor(ctx, b, info.Name, r.URL)
	}

	switch {
	case action == "":
		h.summary(w, r, b, p)
	case action == "tree":
		h.tree(w, r, b, p, q.Get("path"))
	case action == "blob":
		h.blob(w, r, b, p, q.Get("path"))
	case action == "raw":
		serveRaw(w, r, b, info.Name)
	case action == "find":
		h.find(w, r, b, p, q.Get("q"))
	case action == "commits":
		pg, _ := strconv.Atoi(q.Get("page"))
		h.commits(w, r, b, p, commitFilter{Path: q.Get("path"), Query: q.Get("q"), Author: q.Get("author")}, pg)
	case strings.HasPrefix(action, "commit/"):
		h.commit(w, r, b, p, strings.TrimPrefix(action, "commit/"))
	case action == "insights":
		h.insights(w, r, b, p)
	case action == "refs":
		h.refs(w, r, b, p)
	case action == "blame":
		h.blame(w, r, b, p, q.Get("path"))
	case action == "compare":
		h.compare(w, r, b, p, q.Get("base"), q.Get("head"))
	case action == "search":
		h.search(w, r, b, p, q.Get("q"))
	case action == "archive":
		serveArchive(w, r, b, info.Name)
	case action == "commits.atom":
		h.feed(w, r, b, p, q.Get("path"))
	case action == "access":
		h.access(w, r, b, p)
	case action == "access/add":
		h.collab(w, r, b, p, "add")
	case action == "access/remove":
		h.collab(w, r, b, p, "remove")
	case action == "settings":
		h.settings(w, r, b, p)
	case action == "rename":
		h.rename(w, r, b, p)
	case action == "sync":
		h.syncMirror(w, r, b, p)
	case action == "delete":
		h.deleteRepo(w, r, b, p)
	case action == "refs/delete":
		h.deleteRef(w, r, b, p)
	case action == "pulls" || strings.HasPrefix(action, "pulls/"):
		h.pulls(w, r, b, p, strings.TrimPrefix(strings.TrimPrefix(action, "pulls"), "/"))
	case action == "issues" || strings.HasPrefix(action, "issues/"):
		h.issues(w, r, b, p, strings.TrimPrefix(strings.TrimPrefix(action, "issues"), "/"))
	case action == "webhooks":
		h.webhooks(w, r, b, p, "")
	case strings.HasPrefix(action, "webhooks/"):
		h.webhooks(w, r, b, p, strings.TrimPrefix(action, "webhooks/"))
	default:
		h.fail(w, r, p, errNotFound)
	}
}

type indexData struct {
	Repos []RepoInfo
	Query string
	Total int
	// Recent is the newest work across the repositories, unless filtering.
	Recent []RecentCommit
}

func (h uiHandler) index(w http.ResponseWriter, r *http.Request, b *browser, p page) {
	repos, err := b.repos(r.Context())
	if err != nil {
		h.fail(w, r, p, err)
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	p.Title = p.SiteName
	d := indexData{Repos: filterRepos(repos, q), Query: q, Total: len(repos)}
	if q == "" {
		d.Recent = b.withRecent(r.Context(), d.Repos, homeRecent).Commits
	} else {
		b.withRecent(r.Context(), d.Repos, 1)
	}
	sortRecent(d.Repos)
	p.Data = d
	h.render(w, r, "index", p)
}

type summaryData struct {
	Tree       *Tree
	Readme     template.HTML
	ReadmePath string
}

func (h uiHandler) summary(w http.ResponseWriter, r *http.Request, b *browser, p page) {
	p.Tab = "files"
	p.RepoHome = true
	d := summaryData{}
	if !p.Repo.Empty {
		t, err := b.tree(r.Context(), p.Repo.Name, p.Ref, "", true)
		if err != nil {
			h.fail(w, r, p, err)
			return
		}
		d.Tree = &t
		p.Ref = t.Ref
		d.Readme, d.ReadmePath = h.readme(r, b, p)
	}
	p.Data = d
	h.render(w, r, "summary", p)
}

// readme renders the repository's README for the summary page, or nothing.
func (h uiHandler) readme(r *http.Request, b *browser, p page) (template.HTML, string) {
	rd, err := b.readme(r.Context(), p.Repo.Name, p.Ref)
	if err != nil {
		return "", ""
	}
	if !isMarkdown(rd.Path) {
		return template.HTML("<pre class=\"plain\">" + template.HTMLEscapeString(rd.Content) + "</pre>"), rd.Path //nolint:gosec // escaped
	}
	target := func(fp string, image bool) string {
		if image {
			return repoURL(p.Repo.Name, "raw", p.Ref, fp)
		}
		return repoURL(p.Repo.Name, "blob", p.Ref, fp)
	}
	return renderMarkdown(rd.Content, gopath.Dir(rd.Path), target), rd.Path
}

func (h uiHandler) tree(w http.ResponseWriter, r *http.Request, b *browser, p page, path string) {
	p.Tab = "files"
	t, err := b.tree(r.Context(), p.Repo.Name, p.Ref, path, true)
	if errors.Is(err, errNotDir) {
		http.Redirect(w, r, repoURL(p.Repo.Name, "blob", p.Ref, path), http.StatusFound)
		return
	}
	if err != nil {
		if statusFor(err) == http.StatusNotFound && nearestDir(w, r, b, p.Repo.Name, p.Ref, path) {
			return
		}
		h.fail(w, r, p, err)
		return
	}
	p.Ref = t.Ref
	p.Title = t.Path + " · " + p.Repo.Name
	if n := missingNotice(r, p.Ref, t.Path); n != "" {
		p.Notice = n
	}
	p.Data = summaryData{Tree: &t}
	h.render(w, r, "tree", p)
}

type blobData struct {
	Blob     Blob
	Code     template.HTML
	Lines    []codeLine
	Image    bool
	Markdown bool
	// Source shows a Markdown file's text rather than rendering it.
	Source    bool
	Sel       lineSel
	Permalink string
	// SourceURL and RenderedURL switch how a Markdown file is shown.
	SourceURL   string
	RenderedURL string
	ClearURL    string
	// Cut is set when only the first lines are shown.
	Cut *lineCut
	// LastCommit is the latest commit to touch the file, when found.
	LastCommit *CommitBrief
}

// maxPageLines is how many lines a file or blame page shows before asking:
// every line carries its own link, so a long file makes a page of many
// megabytes, which a phone takes a long time over.
const maxPageLines = 5000

// lineCut says a page shows Shown of Total lines, and where all of them are.
type lineCut struct {
	Shown, Total int
	AllURL       string
}

// cutLines keeps the first maxPageLines lines of src, unless all of them
// are asked for (all=1) or a selection reaches past them.
func cutLines(r *http.Request, src string, sel lineSel) (string, *lineCut) {
	total := strings.Count(src, "\n")
	if !strings.HasSuffix(src, "\n") {
		total++
	}
	if total <= maxPageLines || r.URL.Query().Get("all") == "1" || sel.End > maxPageLines {
		return src, nil
	}
	i, n := 0, 0
	for n < maxPageLines {
		j := strings.IndexByte(src[i:], '\n')
		i += j + 1
		n++
	}
	return src[:i], &lineCut{Shown: maxPageLines, Total: total, AllURL: withAll(r.URL)}
}

// withAll is u asking for every line.
func withAll(u *url.URL) string {
	q := u.Query()
	q.Set("all", "1")
	v := *u
	v.RawQuery = q.Encode()
	v.Fragment = ""
	return v.RequestURI()
}

func (h uiHandler) blob(w http.ResponseWriter, r *http.Request, b *browser, p page, path string) {
	p.Tab = "files"
	bl, err := b.blob(r.Context(), p.Repo.Name, p.Ref, path)
	if errors.Is(err, errIsDir) {
		http.Redirect(w, r, repoURL(p.Repo.Name, "tree", p.Ref, path), http.StatusFound)
		return
	}
	if err != nil {
		if statusFor(err) == http.StatusNotFound && nearestDir(w, r, b, p.Repo.Name, p.Ref, path) {
			return
		}
		h.fail(w, r, p, err)
		return
	}
	p.Ref = bl.Ref
	p.Title = bl.Path + " · " + p.Repo.Name
	q := r.URL.Query()
	d := blobData{Blob: bl, Sel: parseLines(q.Get("lines"))}
	if lc, err := b.fileLastCommit(r.Context(), p.Repo.Name, bl.Commit, bl.Path); err != nil {
		log.FromContext(r.Context()).Warn("web: file's latest commit", "repo", p.Repo.Name, "path", bl.Path, "err", err)
	} else {
		d.LastCommit = lc
	}
	ref := q.Get("ref") // as asked for: a permalink keeps its hash
	if ref != bl.Commit {
		d.Permalink = linesURL(p.Repo.Name, "blob", bl.Commit, bl.Path, d.Sel)
	}
	d.ClearURL = repoURL(p.Repo.Name, "blob", ref, bl.Path)
	if isMarkdown(bl.Path) && !bl.LFSMissing && !bl.Binary {
		d.Markdown = true
		d.Source = q.Get("plain") == "1" || d.Sel.Start > 0
		d.RenderedURL = repoURL(p.Repo.Name, "blob", ref, bl.Path)
		d.SourceURL = d.RenderedURL + "&plain=1"
	}
	switch {
	case bl.LFSMissing:
	case bl.Binary:
		d.Image = strings.HasPrefix(rawContentType(bl.Path, true), "image/")
	case d.Markdown && !d.Source:
		target := func(fp string, image bool) string {
			if image {
				return repoURL(p.Repo.Name, "raw", p.Ref, fp)
			}
			return repoURL(p.Repo.Name, "blob", p.Ref, fp)
		}
		d.Code = renderMarkdown(bl.Content, gopath.Dir(bl.Path), target)
	case bl.Content == "":
		// Left for the page to say the file is empty.
	default:
		var src string
		src, d.Cut = cutLines(r, bl.Content, d.Sel)
		d.Lines = codeLines(p.Repo.Name, ref, bl.Path, src, d.Sel)
	}
	p.Data = d
	h.render(w, r, "blob", p)
}

type commitsData struct {
	Page     CommitPage
	Prev     int
	Next     int
	Searched bool
	Err      string
}

func (h uiHandler) commits(w http.ResponseWriter, r *http.Request, b *browser, p page, f commitFilter, pg int) {
	p.Tab = "commits"
	cp, err := b.commits(r.Context(), p.Repo.Name, p.Ref, f, pg, defaultPerPage)
	if err != nil && statusFor(err) == http.StatusBadRequest && (f.Query != "" || f.Author != "") {
		// A search that can't run: say why beside the form.
		p.Title = "Commits · " + p.Repo.Name
		p.Data = commitsData{Page: CommitPage{Ref: p.Ref, Path: f.Path, Query: f.Query, Author: f.Author}, Err: publicMessage(err)}
		h.renderStatus(w, r, http.StatusBadRequest, "commits", p)
		return
	}
	if err != nil {
		h.fail(w, r, p, err)
		return
	}
	p.Ref = cp.Ref
	p.Feed = feedURL(p.Repo.Name, p.Ref, cp.Path)
	p.Title = "Commits · " + p.Repo.Name
	if cp.Path != "" {
		p.Title = "History of " + cp.Path + " · " + p.Repo.Name
	}
	d := commitsData{Page: cp, Searched: cp.Query != "" || cp.Author != ""}
	if cp.Page > 1 {
		d.Prev = cp.Page - 1
	}
	if int64(cp.Page*cp.PerPage) < cp.Total {
		d.Next = cp.Page + 1
	}
	p.Data = d
	h.render(w, r, "commits", p)
}

func (h uiHandler) commit(w http.ResponseWriter, r *http.Request, b *browser, p page, sha string) {
	p.Tab = "commits"
	q := r.URL.Query()
	c, err := b.commit(r.Context(), p.Repo.Name, sha, diffOpts{IgnoreWhitespace: q.Get("w") == "1", Path: q.Get("path")})
	if err != nil {
		h.fail(w, r, p, err)
		return
	}
	p.Title = c.Summary + " · " + p.Repo.Name
	p.Data = commitData{
		CommitDetail: c,
		Diff:         newDiffView(r.URL.Path, keep(q, "view", "w", "path"), c.Files, c.Patch, c.PatchTruncated),
	}
	h.render(w, r, "commit", p)
}

type commitData struct {
	CommitDetail
	Diff diffView
}

// keep is the parts of q named.
func keep(q url.Values, keys ...string) url.Values {
	out := url.Values{}
	for _, k := range keys {
		if v := q.Get(k); v != "" {
			out.Set(k, v)
		}
	}
	return out
}

func (h uiHandler) refs(w http.ResponseWriter, r *http.Request, b *browser, p page) {
	p.Tab = "refs"
	refs, err := b.refs(r.Context(), p.Repo.Name)
	if err != nil {
		h.fail(w, r, p, err)
		return
	}
	p.Title = "Branches and tags · " + p.Repo.Name
	p.Data = refsData{Refs: refs, repo: p.Repo.Name, back: backURL(p.Repo.Name, r.URL.Query().Get("back"))}
	h.render(w, r, "refs", p)
}

func (h uiHandler) fail(w http.ResponseWriter, r *http.Request, p page, err error) {
	status := statusFor(err)
	switch {
	case errors.Is(err, errEmptyRepo) && p.Repo != nil && r.Method != http.MethodPost:
		// Nothing to show yet: the repository's own page says how to push.
		http.Redirect(w, r, repoURL(p.Repo.Name, "", "", ""), http.StatusSeeOther)
		return
	case status == http.StatusInternalServerError:
		log.FromContext(r.Context()).Error("web", "path", r.URL.Path, "err", err)
	}
	var links []errorLink
	if p.Repo != nil {
		var m *missingError
		if errors.As(err, &m) && m.kind == "ref" {
			// The ref is the trouble, so the tabs and links go to the
			// default branch, and the list of refs is the way on.
			p.Ref, p.refMenu = "", nil
			links = append(links, errorLink{"Branches and tags", repoURL(p.Repo.Name, "refs", "", "")})
		}
		links = append(links, errorLink{"Files", repoURL(p.Repo.Name, "", "", "")})
	}
	h.renderErrorLinks(w, r, &p, status, pageMessage(err), links)
}

// pageMessage is what a page says about err, as a sentence.
func pageMessage(err error) string {
	var m *missingError
	switch {
	case errors.As(err, &m) && m.kind == "ref":
		return fmt.Sprintf("There's no branch, tag or commit called “%s”.", m.name)
	case errors.As(err, &m) && m.kind == "commit":
		return fmt.Sprintf("There's no commit “%s” in this repository.", m.name)
	case errors.As(err, &m):
		return fmt.Sprintf("There's no “%s” here.", m.name)
	case errors.Is(err, errEmptyRepo):
		return "This repository has no commits yet."
	}
	switch statusFor(err) {
	case http.StatusNotFound:
		return "There's nothing here, or you don't have access to it."
	case http.StatusForbidden:
		if detail, ok := strings.CutPrefix(err.Error(), errForbidden.Error()+": "); ok {
			return sentence(detail)
		}
		return "You don't have enough access to this repository to see this."
	case http.StatusBadRequest:
		return sentence(strings.TrimPrefix(err.Error(), errBadRequest.Error()+": "))
	}
	return serverTrouble
}

// errorLink is a way on from an error page.
type errorLink struct{ Text, URL string }

type errorData struct {
	Heading string
	Message string
	Status  int
	// Retry is the page to load again, when trying again may help.
	Retry string
	Links []errorLink
}

// errorHeading names a status in words.
func errorHeading(status int) string {
	switch status {
	case http.StatusNotFound:
		return "Not found"
	case http.StatusBadRequest:
		return "Can't show that"
	case http.StatusUnauthorized:
		return "Not signed in"
	case http.StatusForbidden:
		return "No access"
	case http.StatusMethodNotAllowed:
		return "Not allowed"
	case http.StatusRequestEntityTooLarge:
		return "Too large"
	}
	if status >= 500 {
		return "Something went wrong"
	}
	return http.StatusText(status)
}

func (h uiHandler) renderError(w http.ResponseWriter, r *http.Request, p *page, status int, msg string) {
	h.renderErrorLinks(w, r, p, status, msg, nil)
}

func (h uiHandler) renderErrorLinks(w http.ResponseWriter, r *http.Request, p *page, status int, msg string, links []errorLink) {
	if p == nil {
		p = &page{SiteName: config.FromContext(r.Context()).Name}
	}
	d := errorData{Heading: errorHeading(status), Message: msg, Status: status, Links: links}
	if status >= 500 && r.Method == http.MethodGet {
		d.Retry = r.URL.RequestURI()
	}
	p.Title = d.Heading
	if p.Repo != nil {
		p.Title += " · " + p.Repo.Name
	}
	p.Tab = ""
	p.Data = d
	h.renderStatus(w, r, status, "error", *p)
}

func (h uiHandler) render(w http.ResponseWriter, r *http.Request, name string, p page) {
	h.write(w, r, name, p)
}

// renderStatus renders a page with a status other than 200.
func (h uiHandler) renderStatus(w http.ResponseWriter, r *http.Request, status int, name string, p page) {
	p.Outpost = h.themeMode(r)
	p.Frame = h.verifier != nil
	var buf bytes.Buffer
	if err := uiTemplates.ExecuteTemplate(&buf, name, p); err != nil {
		log.FromContext(r.Context()).Error("web: render", "template", name, "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	setPageHeaders(w)
	writeBody(w, r, status, buf.Bytes())
}

func (h uiHandler) write(w http.ResponseWriter, r *http.Request, name string, p page) {
	p.Outpost = h.themeMode(r)
	p.Frame = h.verifier != nil
	var buf bytes.Buffer
	if err := uiTemplates.ExecuteTemplate(&buf, name, p); err != nil {
		log.FromContext(r.Context()).Error("web: render", "template", name, "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	setPageHeaders(w)
	writeBody(w, r, http.StatusOK, buf.Bytes())
}

// themeMode is the mode of the theme Outpost's gateway serves at
// /.outpost/theme.css, "light", "dark" or "auto", from the X-Outpost-Theme
// header it sets ("<name>; mode=<mode>"). It is "" when there's no theme to
// link: no gateway fronts us, or one too old to have themes. A light or
// dark theme is fixed whatever the device prefers, so the pages' own
// colours, and the code's, follow it rather than prefers-color-scheme. The
// header is only believed behind the gateway, which strips any X-Outpost-*
// a client sends.
func (h uiHandler) themeMode(r *http.Request) string {
	v := r.Header.Get(outpostThemeHeader)
	if h.verifier == nil || v == "" {
		return ""
	}
	_, params, _ := strings.Cut(v, ";")
	for _, kv := range strings.Split(params, ";") {
		if k, m, ok := strings.Cut(strings.TrimSpace(kv), "="); ok && strings.EqualFold(k, "mode") {
			if m := strings.ToLower(strings.TrimSpace(m)); m == "light" || m == "dark" {
				return m
			}
		}
	}
	return "auto"
}

// setPageHeaders locks a page down: no script at all, styles and images
// only from here (and images over https, for README badges), no framing.
func setPageHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; connect-src 'self'; style-src 'self'; img-src 'self' https: data:; manifest-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "same-origin")
	h.Set("Cache-Control", "no-cache")
}

// staticBody is a stylesheet's or icon's content, by name.
func staticBody(name string) []byte {
	switch name {
	case "style.css", "issues.js", "copy.js", "frame.js", "mark.svg", "favicon-32.png", "icon-192.png", "icon-512.png", "icon-maskable-512.png", "apple-touch-icon.png":
		b, _ := uiFS.ReadFile("ui_static/" + name)
		return b
	case "code.css":
		return highlightCSS()
	}
	return nil
}

// staticType is the media type of a static file, by name.
func staticType(name string) string {
	switch gopath.Ext(name) {
	case ".png":
		return "image/png"
	case ".svg":
		return "image/svg+xml"
	case ".webmanifest":
		return "application/manifest+json"
	case ".js":
		return "text/javascript; charset=utf-8"
	}
	return "text/css; charset=utf-8"
}

// manifestName is the web app manifest's address. Its content depends on
// the server's name, so it isn't hashed like the stylesheets.
const manifestName = "manifest.webmanifest"

// manifestBody lets the pages be installed to a phone's home screen as an
// app of their own, opening without the browser's address bar. The colours
// are the dark theme's, so the launch screen doesn't flash white at night.
func manifestBody(siteName string) []byte {
	if siteName == "" {
		siteName = "Soft Serve"
	}
	icon := func(name, sizes, purpose string) map[string]string {
		m := map[string]string{"src": "/-/static/" + name, "sizes": sizes, "type": "image/png"}
		if purpose != "" {
			m["purpose"] = purpose
		}
		return m
	}
	b, _ := json.Marshal(map[string]any{
		"id":               "/",
		"name":             siteName,
		"short_name":       siteName,
		"start_url":        "/",
		"scope":            "/",
		"display":          "standalone",
		"background_color": "#141311",
		"theme_color":      "#1c1b18",
		"icons": []map[string]string{
			icon("icon-192.png", "192x192", ""),
			icon("icon-512.png", "512x512", ""),
			icon("icon-maskable-512.png", "512x512", "maskable"),
		},
	})
	return b
}

var staticVersions sync.Map // name -> short content hash

// staticURL is a stylesheet's address, with a hash of its content, so a
// browser holding an older copy from its cache fetches the new one.
func staticURL(name string) string {
	v, ok := staticVersions.Load(name)
	if !ok {
		sum := sha256.Sum256(staticBody(name))
		v, _ = staticVersions.LoadOrStore(name, hex.EncodeToString(sum[:6]))
	}
	return "/-/static/" + name + "?v=" + v.(string)
}

func serveStatic(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/-/static/")
	if name == manifestName {
		w.Header().Set("Content-Type", staticType(name))
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		writeBody(w, r, http.StatusOK, manifestBody(config.FromContext(r.Context()).Name))
		return
	}
	body := staticBody(name)
	if body == nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", staticType(name))
	if name := strings.TrimPrefix(r.URL.Path, "/-/static/"); r.URL.RawQuery != "" && staticURL(name) == r.URL.Path+"?"+r.URL.RawQuery {
		// Pages ask for it by a hash of its content, so it never changes.
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "public, max-age=3600")
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	writeBody(w, r, http.StatusOK, body)
}

// minGzip is the smallest body worth compressing.
const minGzip = 1 << 10

// writeBody writes a page or stylesheet, gzipped when the client takes it.
// Pages of long diffs or files run to a megabyte of repetitive markup, which
// gzip shrinks about tenfold: it matters on a phone.
func writeBody(w http.ResponseWriter, r *http.Request, status int, body []byte) {
	hdr := w.Header()
	hdr.Add("Vary", "Accept-Encoding")
	if len(body) < minGzip || !acceptsGzip(r) {
		w.WriteHeader(status)
		w.Write(body) //nolint:errcheck
		return
	}
	hdr.Set("Content-Encoding", "gzip")
	hdr.Del("Content-Length")
	w.WriteHeader(status)
	zw, _ := gzip.NewWriterLevel(w, gzip.DefaultCompression)
	zw.Write(body) //nolint:errcheck
	zw.Close()     //nolint:errcheck
}

// acceptsGzip says whether a request's Accept-Encoding allows gzip.
func acceptsGzip(r *http.Request) bool {
	for _, part := range strings.Split(r.Header.Get("Accept-Encoding"), ",") {
		name, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		if !strings.EqualFold(strings.TrimSpace(name), "gzip") {
			continue
		}
		q := strings.ReplaceAll(strings.TrimSpace(params), " ", "")
		return q != "q=0" && q != "q=0.0" && q != "q=0.00" && q != "q=0.000"
	}
	return false
}

// repoURL is a page of a repository. Paths are relative to our own host,
// so no hostname is ever written into a page.
func repoURL(name, action, ref, p string) string {
	u := "/" + name
	if action != "" {
		u += "/-/" + action
	}
	q := url.Values{}
	if ref != "" {
		q.Set("ref", ref)
	}
	if p != "" {
		q.Set("path", p)
	}
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	return u
}

// messageBody is a commit message without its summary line.
func messageBody(msg string) string {
	_, rest, _ := strings.Cut(strings.TrimSpace(msg), "\n")
	return strings.TrimSpace(rest)
}

// parentDir is the directory above p, "" for the root.
func parentDir(p string) string {
	d := gopath.Dir(p)
	if d == "." || d == "/" {
		return ""
	}
	return d
}

// dataPath is the repository path a page shows, for its breadcrumbs.
func dataPath(d any) string {
	switch v := d.(type) {
	case summaryData:
		if v.Tree != nil {
			return v.Tree.Path
		}
	case blobData:
		return v.Blob.Path
	case blameData:
		return v.Blame.Path
	}
	return ""
}

type pathPart struct {
	Name string
	Path string
	// Last marks the page's own file or folder, which isn't a link.
	Last bool
}

// pathParts splits a path into breadcrumbs.
func pathParts(p string) []pathPart {
	if p == "" {
		return nil
	}
	var parts []pathPart
	acc := ""
	for _, seg := range strings.Split(p, "/") {
		acc = gopath.Join(acc, seg)
		parts = append(parts, pathPart{Name: seg, Path: acc})
	}
	parts[len(parts)-1].Last = true
	return parts
}

func ago(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return humanize.Time(t)
}

// breakable is a file name that may wrap only after a "_", "-" or "."
// inside it, so a narrow column breaks "api_account_test.go" between its
// words, never inside one or before its extension.
func breakable(name string) template.HTML {
	ext := strings.LastIndexByte(name, '.')
	var b strings.Builder
	for i, r := range name {
		b.WriteString(template.HTMLEscapeString(string(r)))
		if i > 0 && i < ext && (r == '_' || r == '-' || r == '.') {
			b.WriteString("<wbr>")
		}
	}
	return template.HTML(b.String()) //nolint:gosec // escaped
}

// flagPattern is a command-line option: one or two dashes and a name.
var flagPattern = regexp.MustCompile(`(^|\s)(--?[A-Za-z][A-Za-z0-9-]*)`)

// keepFlags is a shell command as HTML in which each option is kept on one
// line, so a narrow screen never wraps --app into "-" and "-app", which reads
// as two options. The text is unchanged, so copying it copies the command.
func keepFlags(cmd string) template.HTML {
	var b strings.Builder
	last := 0
	for _, m := range flagPattern.FindAllStringSubmatchIndex(cmd, -1) {
		b.WriteString(template.HTMLEscapeString(cmd[last:m[4]]))
		b.WriteString(`<span class="nobr">` + template.HTMLEscapeString(cmd[m[4]:m[5]]) + `</span>`)
		last = m[5]
	}
	b.WriteString(template.HTMLEscapeString(cmd[last:]))
	return template.HTML(b.String()) //nolint:gosec // every piece is escaped above
}
