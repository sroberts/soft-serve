package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/soft-serve/pkg/access"
	"github.com/charmbracelet/soft-serve/pkg/config"
	"github.com/charmbracelet/soft-serve/pkg/db"
	"github.com/charmbracelet/soft-serve/pkg/ops"
	"github.com/charmbracelet/soft-serve/pkg/proto"
	"github.com/charmbracelet/soft-serve/pkg/store"
	"github.com/charmbracelet/soft-serve/pkg/webhook"
)

// addBranch commits files on a new branch off main in the bare repository
// at dir.
func addBranch(t *testing.T, dir, branch, msg string, files map[string]string) {
	t.Helper()
	work := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = work
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_NAME=B", "GIT_AUTHOR_EMAIL=b@example.com", "GIT_COMMITTER_NAME=B", "GIT_COMMITTER_EMAIL=b@example.com")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("clone", "-q", dir, ".")
	run("checkout", "-q", "-b", branch)
	for name, body := range files {
		p := filepath.Join(work, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run("add", "-A")
	run("commit", "-q", "-m", msg)
	run("push", "-q", "origin", branch)
}

// pullFixture is the view fixture with a branch to merge in group/open, a
// read-write collaborator, and Outpost identities for everyone.
type pullFixture struct {
	*viewFixture
	writer, stranger, admin string
}

func newPullFixture(t *testing.T) pullFixture {
	t.Helper()
	f := newViewFixture(t)
	addBranch(t, f.repoDir("group/open"), "fix-readme", "Fix the README\n\nFixes OPE-1.", map[string]string{"README.md": "# Open\n\nFixed.\n", "src/main.go": "package main\n\nfunc main() { println(1) }\n"})
	owner, err := f.be.User(f.ctx, "owner")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.be.CreateUser(f.ctx, "writer", proto.UserOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := f.be.AddCollaborator(proto.WithUserContext(f.ctx, owner), "group/open", "writer", access.ReadWriteAccess); err != nil {
		t.Fatal(err)
	}
	return pullFixture{
		viewFixture: f,
		admin:       f.outpost.token(t, "owner", viewHost, nil),
		writer:      f.outpost.token(t, "writer", viewHost, nil),
		stranger:    f.outpost.token(t, "stranger", viewHost, nil),
	}
}

func (f pullFixture) postAs(identity, path string, form url.Values) *httptest.ResponseRecorder {
	return f.do(req{
		method: http.MethodPost, path: path, identity: identity, body: form.Encode(),
		header: map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Sec-Fetch-Site": "same-origin"},
	})
}

func TestAPIPulls(t *testing.T) {
	f := newPullFixture(t)
	auth := f.viewFixture.owner()

	w := f.do(req{method: http.MethodPost, path: "/v1/repos/group/open/-/issues", auth: auth, body: `{"title":"README is wrong"}`})
	if w.Code != http.StatusCreated {
		t.Fatalf("issue: %d %s", w.Code, w.Body)
	}
	w = f.do(req{method: http.MethodPost, path: "/v1/repos/group/open/-/pulls", auth: auth, body: `{"head":"fix-readme"}`})
	if w.Code != http.StatusCreated {
		t.Fatalf("open: %d %s", w.Code, w.Body)
	}
	p := decodeJSON[ops.Pull](t, w.Body.Bytes())
	if p.ID != "OPE-2" || p.Base != "main" || p.Title != "Fix the README" {
		t.Errorf("opened %+v", p)
	}
	d := decodeJSON[ops.PullDetail](t, f.do(req{path: "/v1/pulls/ope-2", auth: auth}).Body.Bytes())
	if d.Mergeability == nil || !d.Mergeability.CanMerge || d.DiffBase != "main" || d.DiffHead != "fix-readme" || len(d.Issues) != 1 || !d.Issues[0].Closes {
		t.Errorf("detail %+v", d)
	}
	if w := f.do(req{path: "/v1/repos/group/open/-/pulls/2", auth: auth}); w.Code != http.StatusOK {
		t.Errorf("by number: %d", w.Code)
	}
	if w := f.do(req{path: "/v1/pulls/OPE-1", auth: auth}); w.Code != http.StatusNotFound {
		t.Errorf("an issue's number as a pull request: %d", w.Code)
	}

	w = f.do(req{method: http.MethodPost, path: "/v1/pulls/OPE-2/comments", auth: auth, body: `{"body":"Line one.","path":"README.md","line":1}`})
	if c := decodeJSON[ops.PullComment](t, w.Body.Bytes()); w.Code != http.StatusCreated || c.LineText != "# Open" {
		t.Errorf("line comment: %d %s", w.Code, w.Body)
	}
	w = f.do(req{method: http.MethodPost, path: "/v1/pulls/OPE-2/reviews", auth: auth, body: `{"state":"approved"}`})
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "you opened") {
		t.Errorf("approving your own: %d %s", w.Code, w.Body)
	}
	if w := f.do(req{method: http.MethodPatch, path: "/v1/repos/group/open/-/pull-settings", auth: auth, body: `{"required_approvals":11}`}); w.Code != http.StatusBadRequest {
		t.Errorf("too many approvals: %d", w.Code)
	}
	l := decodeJSON[ops.PullList](t, f.do(req{path: "/v1/pulls?author=me", auth: auth}).Body.Bytes())
	if l.Total != 1 || l.PullRequests[0].CommentCount != 1 {
		t.Errorf("list: %+v", l)
	}

	// A stale head is a conflict, and nothing moves.
	w = f.do(req{method: http.MethodPost, path: "/v1/pulls/OPE-2/merge", auth: auth, body: `{"expect_head":"` + strings.Repeat("0", 40) + `"}`})
	if w.Code != http.StatusConflict {
		t.Errorf("stale merge: %d %s", w.Code, w.Body)
	}
	w = f.do(req{method: http.MethodPost, path: "/v1/pulls/OPE-2/merge", auth: auth, body: `{"method":"squash","delete_branch":true}`})
	if m := decodeJSON[ops.Pull](t, w.Body.Bytes()); w.Code != http.StatusOK || m.Status != "merged" || m.MergeMethod != "squash" {
		t.Fatalf("merge: %d %s", w.Code, w.Body)
	}
	if i := decodeJSON[ops.IssueDetail](t, f.do(req{path: "/v1/issues/OPE-1", auth: auth}).Body.Bytes()); i.Status != "done" || len(i.PullRequests) != 1 {
		t.Errorf("the issue it fixes: %s %+v", i.Status, i.PullRequests)
	}
	if l := decodeJSON[ops.PullList](t, f.do(req{path: "/v1/repos/group/open/-/pulls?status=merged", auth: auth}).Body.Bytes()); l.Total != 1 {
		t.Errorf("merged list: %+v", l)
	}
	if w := f.do(req{path: "/group/open/-/refs", auth: auth}); strings.Contains(w.Body.String(), "fix-readme") {
		t.Error("the merged branch wasn't deleted")
	}
}

// Who may do what, through the API and the pages, including identities
// that don't verify.
func TestPullAccess(t *testing.T) {
	f := newPullFixture(t)
	api := func(identity, method, path, body string) int {
		return f.do(req{method: method, path: path, identity: identity, body: body}).Code
	}

	// Opening needs write access.
	if c := api("", http.MethodPost, "/v1/repos/group/open/-/pulls", `{"head":"fix-readme"}`); c != http.StatusUnauthorized {
		t.Errorf("anonymous opens: %d", c)
	}
	if c := api(f.stranger, http.MethodPost, "/v1/repos/group/open/-/pulls", `{"head":"fix-readme"}`); c != http.StatusForbidden {
		t.Errorf("a reader opens: %d", c)
	}
	if c := api(f.writer, http.MethodPost, "/v1/repos/group/open/-/pulls", `{"head":"fix-readme"}`); c != http.StatusCreated {
		t.Fatalf("a writer opens: %d", c)
	}

	// Anyone who can read sees it; signing in lets them comment.
	has(t, f.do(req{path: "/group/open/-/pulls"}), "OPE-1", "Fix the README")
	has(t, f.do(req{path: "/group/open/-/pulls/1"}), "Sign in to comment.")
	hasNot(t, f.do(req{path: "/group/open/-/pulls/1"}), `action="/group/open/-/pulls/1/merge"`, `action="/group/open/-/pulls/1/review"`)
	if w := f.postAs("", "/group/open/-/pulls/1/comment", url.Values{"body": {"hi"}}); w.Code == http.StatusSeeOther {
		t.Error("anonymous comment went through")
	}
	seeOther(t, f.postAs(f.stranger, "/group/open/-/pulls/1/comment", url.Values{"body": {"From a reader."}}), "/group/open/-/pulls/1?done=comment-added")
	if c := api(f.stranger, http.MethodPost, "/v1/pulls/OPE-1/reviews", `{"state":"approved"}`); c != http.StatusForbidden {
		t.Errorf("a reader reviews: %d", c)
	}

	// Merging needs admin access, and nobody else is offered the form.
	hasNot(t, f.do(req{path: "/group/open/-/pulls/1", identity: f.writer}), `action="/group/open/-/pulls/1/merge"`)
	has(t, f.do(req{path: "/group/open/-/pulls/1", identity: f.writer}), "merging needs admin access")
	for name, who := range map[string]string{
		"anonymous":              "",
		"a reader":               f.stranger,
		"a writer":               f.writer,
		"an identity that's bad": wrongKeyToken(t, f.outpost, "owner"),
		"an unsigned identity":   unsignedToken(t, "owner"),
	} {
		if c := api(who, http.MethodPost, "/v1/pulls/OPE-1/merge", `{}`); c == http.StatusOK {
			t.Errorf("%s merged through the API", name)
		}
		if w := f.postAs(who, "/group/open/-/pulls/1/merge", url.Values{"method": {"merge"}}); w.Code == http.StatusSeeOther {
			t.Errorf("%s merged through the page", name)
		}
	}
	// A name in a plain header is no identity at all.
	w := f.do(req{method: http.MethodPost, path: "/v1/pulls/OPE-1/merge", body: `{}`, header: map[string]string{"X-Outpost-User": "owner", "X-Forwarded-User": "owner"}})
	if w.Code != http.StatusUnauthorized {
		t.Errorf("X-Outpost-User merge: %d", w.Code)
	}
	if d := decodeJSON[ops.PullDetail](t, f.do(req{path: "/v1/pulls/OPE-1", auth: f.viewFixture.owner()}).Body.Bytes()); d.Status != "open" {
		t.Fatalf("after the refusals it's %s", d.Status)
	}

	// The owner, an admin of the repository, merges from the page.
	has(t, f.do(req{path: "/group/open/-/pulls/1", identity: f.admin}), "Ready to merge", `action="/group/open/-/pulls/1/merge"`)
	seeOther(t, f.postAs(f.admin, "/group/open/-/pulls/1/merge", url.Values{"method": {"merge"}}), "/group/open/-/pulls/1?done=pull-merged")
	has(t, f.do(req{path: "/group/open/-/pulls/1"}), "Merged", "merged it (merge commit)")

	// A private repository's requests stay out of view.
	addBranch(t, f.repoDir("secret"), "plan", "Plan", map[string]string{"plans.txt": "more\n"})
	if c := api(f.admin, http.MethodPost, "/v1/repos/secret/-/pulls", `{"head":"plan"}`); c != http.StatusCreated {
		t.Fatalf("owner opens in secret: %d", c)
	}
	for name, who := range map[string]string{"anonymous": "", "a stranger": f.stranger, "a forged identity": wrongKeyToken(t, f.outpost, "owner")} {
		if c := api(who, http.MethodGet, "/v1/pulls/SEC-1", ""); c == http.StatusOK {
			t.Errorf("%s read a private request: %d", name, c)
		}
		if w := f.do(req{path: "/secret/-/pulls/1", identity: who}); w.Code == http.StatusOK {
			t.Errorf("%s saw a private request's page", name)
		}
	}
	if l := decodeJSON[ops.PullList](t, f.do(req{path: "/v1/pulls?status=all", identity: f.stranger}).Body.Bytes()); l.Total != 1 {
		t.Errorf("a stranger's list across repositories: %+v", l)
	}
}

func TestUIPulls(t *testing.T) {
	f := newPullFixture(t)
	auth := f.viewFixture.owner()

	// Empty, then opened from the compare page's offer.
	has(t, f.do(req{path: "/group/open/-/pulls", auth: auth}), "No open pull requests.", `href="/group/open/-/pulls/new"`)
	has(t, f.do(req{path: "/group/open/-/compare?base=main&head=fix-readme", auth: auth}), "Open a pull request", "/group/open/-/pulls/new?base=main&amp;head=fix-readme")
	has(t, f.do(req{path: "/group/open/-/pulls/new?base=main&head=fix-readme", auth: auth}), `value="Fix the README"`, "1 commit and 2 changed files to merge")
	w := f.post("/group/open/-/pulls/new", auth, url.Values{"base": {"main"}, "head": {"main"}, "title": {"x"}})
	has(t, w, "A branch can&#39;t be merged into itself")
	loc := seeOther(t, f.post("/group/open/-/pulls/new", auth, url.Values{"base": {"main"}, "head": {"fix-readme"}, "title": {"Fix the README"}, "description": {"With **care**."}}), "/group/open/-/pulls/1?done=pull-opened")
	has(t, f.do(req{path: loc, auth: auth}), "Pull request opened.", "<h1>Fix the README</h1>", "<strong>care</strong>", "Ready to merge", "Fix the README</span>")
	has(t, f.do(req{path: "/group/open/-/compare?base=main&head=fix-readme", auth: auth}), "already asks to merge these")
	has(t, f.do(req{path: "/group/open", auth: auth}), `Pull requests <span class="tabcount">1`)
	has(t, f.do(req{path: "/group/open/-/pulls", auth: auth}), "OPE-1", "fix-readme", `href="/group/open/-/pulls/1"`)
	// An issue's address for a pull request's number leads to the request.
	if w := f.do(req{path: "/group/open/-/issues/1", auth: auth}); w.Code != http.StatusFound || w.Header().Get("Location") != "/group/open/-/pulls/1" {
		t.Errorf("issue address of a pull request: %d %s", w.Code, w.Header().Get("Location"))
	}

	// Changes: every head line links to a comment form beneath it.
	w = f.do(req{path: "/group/open/-/pulls/1?tab=changes", auth: auth})
	has(t, w, `class="lnc"`, "README.md", "Fixed.")
	w = f.do(req{path: "/group/open/-/pulls/1?tab=changes&file=README.md&line=3", auth: auth})
	has(t, w, `class="lineform"`, `name="line" value="3"`)
	loc = seeOther(t, f.post("/group/open/-/pulls/1/comment", auth, url.Values{"body": {"Nice *fix*."}, "path": {"README.md"}, "line": {"3"}}), "/group/open/-/pulls/1?")
	has(t, f.do(req{path: strings.Split(loc, "#")[0], auth: auth}), `class="lcomment"`, "<em>fix</em>")
	has(t, f.do(req{path: "/group/open/-/pulls/1", auth: auth}), "README.md:3", `<pre class="pquote">`)
	has(t, f.post("/group/open/-/pulls/1/comment", auth, url.Values{"body": {"x"}, "path": {"README.md"}, "line": {"99"}}), "has no line 99")

	// Edit, draft, ready, close, reopen.
	seeOther(t, f.post("/group/open/-/pulls/1/edit", auth, url.Values{"title": {"Fix the README, properly"}, "description": {"Now."}, "base": {"main"}}), "/group/open/-/pulls/1?done=pull-saved")
	has(t, f.do(req{path: "/group/open/-/pulls/1", auth: auth}), "renamed it from “Fix the README”")
	for _, st := range []string{"draft", "open", "closed", "open"} {
		seeOther(t, f.post("/group/open/-/pulls/1/state", auth, url.Values{"status": {st}}), "/group/open/-/pulls/1?done=pull-"+st)
	}
	has(t, f.do(req{path: "/group/open/-/pulls/1", auth: auth}), "made it a draft", "marked it ready for review", "closed it", "reopened it")

	// A review from the writer, then the rule, then the merge.
	seeOther(t, f.postAs(f.writer, "/group/open/-/pulls/1/review", url.Values{"state": {"changes_requested"}, "body": {"One thing."}}), "/group/open/-/pulls/1?done=review-added")
	seeOther(t, f.post("/group/open/-/pulls/settings", auth, url.Values{"required_approvals": {"1"}}), "/group/open/-/pulls?done=pull-rule-saved")
	has(t, f.do(req{path: "/group/open/-/pulls/1", auth: auth}), "it needs 1 approval and has 0", "a reviewer asked for changes", "asked for changes")
	seeOther(t, f.postAs(f.writer, "/group/open/-/pulls/1/review", url.Values{"state": {"approved"}}), "/group/open/-/pulls/1?done=review-added")
	has(t, f.do(req{path: "/group/open/-/pulls", auth: auth}), `class="papproved"`)
	seeOther(t, f.post("/group/open/-/pulls/1/merge", auth, url.Values{"method": {"fast_forward"}, "delete_branch": {"on"}}), "/group/open/-/pulls/1?done=pull-merged")
	has(t, f.do(req{path: "/group/open/-/pulls?scope=merged", auth: auth}), "OPE-1")
	has(t, f.do(req{path: "/group/open/-/pulls/1", auth: auth}), "deleted the branch fix-readme", "Fast-forward")
	// Its changes still show from the commits it merged.
	has(t, f.do(req{path: "/group/open/-/pulls/1?tab=changes", auth: auth}), "Fixed.")
}

func TestMCPPulls(t *testing.T) {
	f := newPullFixture(t)
	config.FromContext(f.ctx).HTTP.MCPWrites = true
	call := func(auth, name, args string) (bool, map[string]any, string) {
		t.Helper()
		body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + name + `","arguments":` + args + `}}`
		hr := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/mcp", strings.NewReader(body))
		hr.Host = "localhost"
		hr.Header.Set("Content-Type", "application/json")
		hr.Header.Set("Accept", "application/json, text/event-stream")
		if auth != "" {
			hr.Header.Set("Authorization", auth)
		}
		w := httptest.NewRecorder()
		f.handler.ServeHTTP(w, hr)
		var out struct {
			Result struct {
				IsError           bool             `json:"isError"`
				StructuredContent map[string]any   `json:"structuredContent"`
				Content           []map[string]any `json:"content"`
			} `json:"result"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("%s: %v %s", name, err, w.Body)
		}
		text := ""
		if len(out.Result.Content) > 0 {
			text, _ = out.Result.Content[0]["text"].(string)
		}
		return out.Result.IsError, out.Result.StructuredContent, text
	}
	ok := func(auth, name, args string) map[string]any {
		t.Helper()
		isErr, res, text := call(auth, name, args)
		if isErr {
			t.Fatalf("%s: %s", name, text)
		}
		return res
	}
	owner := f.viewFixture.owner()

	p := ok(owner, "open_pull_request", `{"repo":"group/open","head":"fix-readme","draft":true}`)
	if p["id"] != "OPE-1" || p["status"] != "draft" {
		t.Errorf("open_pull_request: %v", p)
	}
	ok(owner, "comment_on_pull_request", `{"id":"OPE-1","body":"On line 1.","path":"src/main.go","line":1}`)
	g := ok(owner, "get_pull_request", `{"repo":"group/open","number":1}`)
	if cs, _ := g["comments"].([]any); len(cs) != 1 {
		t.Errorf("get_pull_request comments: %v", g["comments"])
	}
	if m, _ := g["mergeability"].(map[string]any); m == nil || m["can_merge"] != false {
		t.Errorf("a draft's mergeability: %v", g["mergeability"])
	}
	if l := ok(owner, "list_pull_requests", `{"status":["draft"]}`); l["total"] != float64(1) {
		t.Errorf("list_pull_requests: %v", l)
	}
	if isErr, _, text := call(owner, "merge_pull_request", `{"id":"OPE-1"}`); !isErr || !strings.Contains(text, "draft") {
		t.Errorf("merging a draft: %v %q", isErr, text)
	}
	ok(owner, "update_pull_request", `{"id":"OPE-1","status":"open"}`)
	if isErr, _, text := call(owner, "review_pull_request", `{"id":"OPE-1","state":"approved"}`); !isErr || !strings.Contains(text, "you opened") {
		t.Errorf("approving your own: %v %q", isErr, text)
	}
	ok(owner, "review_pull_request", `{"id":"OPE-1","state":"commented","body":"Looks right."}`)
	m := ok(owner, "merge_pull_request", `{"id":"OPE-1","method":"merge","delete_branch":true}`)
	if m["status"] != "merged" {
		t.Errorf("merge_pull_request: %v", m)
	}
	for _, tc := range []struct{ auth, name, args, want string }{
		{"", "open_pull_request", `{"repo":"group/open","head":"main"}`, "write access"},
		{"", "comment_on_pull_request", `{"id":"OPE-1","body":"x"}`, "signed-in"},
		{owner, "get_pull_request", `{}`, "give the pull request's id"},
		{owner, "get_pull_request", `{"id":"OPE-9"}`, "not found"},
		{owner, "merge_pull_request", `{"id":"OPE-1"}`, "merged already"},
	} {
		isErr, _, text := call(tc.auth, tc.name, tc.args)
		if !isErr || !strings.Contains(text, tc.want) {
			t.Errorf("%s %s: error=%v %q, want %q", tc.name, tc.args, isErr, text, tc.want)
		}
	}
}

// Webhooks hear about requests as they're opened, reviewed and merged.
func TestPullWebhooks(t *testing.T) {
	f := newPullFixture(t)
	auth := f.viewFixture.owner()
	// Straight into the store: the API won't take an address that can't be
	// reached, and a delivery that fails is still recorded.
	r, err := f.be.Repository(f.ctx, "group/open")
	if err != nil {
		t.Fatal(err)
	}
	st, dbx := store.FromContext(f.ctx), db.FromContext(f.ctx)
	hookID, err := st.CreateWebhook(f.ctx, dbx, r.ID(), "http://127.0.0.1:1/", "", int(webhook.ContentTypeJSON), true)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateWebhookEvents(f.ctx, dbx, hookID, []int{int(webhook.EventPullRequest)}); err != nil {
		t.Fatal(err)
	}
	hook := ops.Webhook{ID: hookID}
	f.do(req{method: http.MethodPost, path: "/v1/repos/group/open/-/pulls", auth: auth, body: `{"head":"fix-readme"}`})
	f.do(req{method: http.MethodPost, path: "/v1/pulls/OPE-1/reviews", identity: f.writer, body: `{"state":"approved"}`})
	f.do(req{method: http.MethodPatch, path: "/v1/pulls/OPE-1", auth: auth, body: `{"title":"Renamed"}`})
	f.do(req{method: http.MethodPost, path: "/v1/pulls/OPE-1/merge", auth: auth, body: `{}`})
	deadline := time.Now().Add(10 * time.Second)
	var ds []ops.Delivery
	for time.Now().Before(deadline) {
		ds = decodeJSON[[]ops.Delivery](t, f.do(req{path: "/v1/repos/group/open/-/webhooks/" + itoa(hook.ID) + "/deliveries", auth: auth}).Body.Bytes())
		if len(ds) >= 4 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if len(ds) < 4 {
		t.Fatalf("deliveries: %d, want 4 (opened, reviewed, updated, merged)", len(ds))
	}
	actions := map[string]bool{}
	for _, d := range ds {
		if d.Event != "pull_request" {
			t.Errorf("event %q", d.Event)
		}
		full := decodeJSON[ops.DeliveryDetail](t, f.do(req{path: "/v1/repos/group/open/-/webhooks/" + itoa(hook.ID) + "/deliveries/" + d.ID, auth: auth}).Body.Bytes())
		var body struct {
			Action      string `json:"action"`
			PullRequest struct {
				ID string `json:"id"`
			} `json:"pull_request"`
		}
		if err := json.Unmarshal([]byte(full.RequestBody), &body); err != nil {
			t.Fatalf("body %q: %v", full.RequestBody, err)
		}
		if body.PullRequest.ID != "OPE-1" {
			t.Errorf("payload %s", full.RequestBody)
		}
		actions[body.Action] = true
	}
	for _, a := range []string{"opened", "reviewed", "updated", "merged"} {
		if !actions[a] {
			t.Errorf("no %s delivery: %v", a, actions)
		}
	}
}

// The OpenAPI document describes the pull request routes.
func TestOpenAPIPulls(t *testing.T) {
	var doc struct {
		Paths map[string]map[string]any `json:"paths"`
	}
	if err := json.Unmarshal(openAPIDoc, &doc); err != nil {
		t.Fatal(err)
	}
	for path, methods := range map[string][]string{
		"/v1/pulls":                               {"get"},
		"/v1/pulls/{id}":                          {"get", "patch"},
		"/v1/pulls/{id}/comments":                 {"post"},
		"/v1/pulls/{id}/comments/{comment}":       {"patch", "delete"},
		"/v1/pulls/{id}/reviews":                  {"post"},
		"/v1/pulls/{id}/merge":                    {"post"},
		"/v1/repos/{repo}/-/pulls":                {"get", "post"},
		"/v1/repos/{repo}/-/pulls/{number}":       {"get", "patch"},
		"/v1/repos/{repo}/-/pulls/{number}/merge": {"post"},
		"/v1/repos/{repo}/-/pull-settings":        {"get", "patch"},
	} {
		for _, m := range methods {
			if doc.Paths[path][m] == nil {
				t.Errorf("openapi.json has no %s %s", m, path)
			}
		}
	}
}
