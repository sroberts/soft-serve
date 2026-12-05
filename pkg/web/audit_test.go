package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/soft-serve/pkg/access"
	"github.com/charmbracelet/soft-serve/pkg/config"
	"github.com/charmbracelet/soft-serve/pkg/db/models"
	"github.com/charmbracelet/soft-serve/pkg/ops"
	"github.com/charmbracelet/soft-serve/pkg/proto"
	"github.com/golang-jwt/jwt/v5"
)

// token makes an access token for the named user, with write access or not.
func (f *viewFixture) token(t *testing.T, username string, write bool) string {
	t.Helper()
	u, err := f.be.User(f.ctx, username)
	if err != nil {
		t.Fatal(err)
	}
	tok, err := f.be.CreateAccessToken(f.ctx, u, "t", time.Time{}, write)
	if err != nil {
		t.Fatal(err)
	}
	return "Token " + tok
}

func (f *viewFixture) auditLog(t *testing.T) []models.AuditEntry {
	t.Helper()
	es, _, err := f.be.AuditLog(f.ctx, 1000, 0)
	if err != nil {
		t.Fatal(err)
	}
	return es
}

// mcpCall sends one JSON-RPC request to /mcp and decodes the answer.
func (f *viewFixture) mcpCall(t *testing.T, body string, hdr map[string]string) map[string]any {
	t.Helper()
	hr := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/mcp", strings.NewReader(body))
	hr.Host = viewHost
	hr.Header.Set("Content-Type", "application/json")
	hr.Header.Set("Accept", "application/json, text/event-stream")
	for k, v := range hdr {
		hr.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, hr)
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("mcp: %d %s", w.Code, w.Body)
	}
	return out
}

// mcpTools lists the tools the caller gets.
func (f *viewFixture) mcpTools(t *testing.T, hdr map[string]string) map[string]bool {
	t.Helper()
	out := f.mcpCall(t, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, hdr)
	tools, _ := out["result"].(map[string]any)["tools"].([]any)
	names := map[string]bool{}
	for _, tl := range tools {
		names[tl.(map[string]any)["name"].(string)] = true
	}
	return names
}

// mcpTool calls a tool and reports whether it failed.
func (f *viewFixture) mcpTool(t *testing.T, name, args string, hdr map[string]string) (bool, string) {
	t.Helper()
	out := f.mcpCall(t, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"`+name+`","arguments":`+args+`}}`, hdr)
	if e, ok := out["error"].(map[string]any); ok {
		msg, _ := e["message"].(string)
		return true, msg
	}
	res, _ := out["result"].(map[string]any)
	isErr, _ := res["isError"].(bool)
	text := ""
	if cs, _ := res["content"].([]any); len(cs) > 0 {
		text, _ = cs[0].(map[string]any)["text"].(string)
	}
	return isErr, text
}

// With the default config, MCP offers no tool that changes anything, to
// anyone; turned on, a read-only token still gets none.
func TestMCPWritesOffByDefault(t *testing.T) {
	f := newViewFixture(t)
	if config.FromContext(f.ctx).HTTP.MCPWrites {
		t.Fatal("MCP writes are on by default")
	}
	owner := map[string]string{"Authorization": f.owner()}
	callers := map[string]map[string]string{
		"anonymous": nil,
		"owner":     owner,
		"gateway":   {outpostIdentityHeader: f.outpost.token(t, "owner", viewHost, nil)},
	}
	for who, hdr := range callers {
		tools := f.mcpTools(t, hdr)
		if !tools["list_issues"] {
			t.Errorf("%s: no read tools: %v", who, tools)
		}
		for _, name := range slices.Concat(issueWriteToolNames, pullWriteToolNames) {
			if tools[name] {
				t.Errorf("%s gets %s with the default config", who, name)
			}
		}
	}
	// An unlisted tool can't be called either.
	if isErr, _ := f.mcpTool(t, "create_issue", `{"repo":"group/open","title":"x"}`, owner); !isErr {
		t.Error("create_issue worked with writes off")
	}

	config.FromContext(f.ctx).HTTP.MCPWrites = true
	if tools := f.mcpTools(t, owner); !tools["create_issue"] || !tools["delete_issue"] || !tools["merge_pull_request"] {
		t.Errorf("writes on, owner gets %v", tools)
	}
	ro := map[string]string{"Authorization": f.token(t, "owner", false)}
	tools := f.mcpTools(t, ro)
	for _, name := range slices.Concat(issueWriteToolNames, pullWriteToolNames) {
		if tools[name] {
			t.Errorf("a read-only token gets %s", name)
		}
	}
	if isErr, _ := f.mcpTool(t, "create_issue", `{"repo":"group/open","title":"x"}`, ro); !isErr {
		t.Error("create_issue worked with a read-only token")
	}
	if es := f.auditLog(t); len(es) != 0 {
		t.Errorf("nothing changed, but the log has %+v", es)
	}
}

// A read-only token gets 403 for every change, wherever it asks, and
// nothing changes or is recorded.
func TestReadOnlyTokenForbidsWrites(t *testing.T) {
	f := newViewFixture(t)
	config.FromContext(f.ctx).HTTP.MCPWrites = true
	ro := f.token(t, "owner", false)

	// Reading works.
	if w := f.do(req{path: "/v1/repos/group/open", auth: ro}); w.Code != http.StatusOK {
		t.Fatalf("read with a read-only token: %d %s", w.Code, w.Body)
	}
	if w := f.do(req{path: "/group/open.git/info/refs?service=git-upload-pack", auth: ro}); w.Code != http.StatusOK {
		t.Fatalf("fetch with a read-only token: %d", w.Code)
	}

	for _, r := range []req{
		{method: http.MethodPatch, path: "/v1/repos/group/open", body: `{"description":"x"}`},
		{method: http.MethodPost, path: "/v1/repos", body: `{"name":"new"}`},
		{method: http.MethodDelete, path: "/v1/repos/group/open"},
		{method: http.MethodPost, path: "/v1/repos/group/open/-/issues", body: `{"title":"x"}`},
		{method: http.MethodPost, path: "/v1/me/tokens", body: `{"name":"more","write":true}`},
		{method: http.MethodPut, path: "/v1/repos/group/open"},
		// Push access, push-to-create and LFS uploads.
		{path: "/group/open.git/info/refs?service=git-receive-pack"},
		{method: http.MethodPost, path: "/group/open.git/git-receive-pack"},
		{path: "/brand-new.git/info/refs?service=git-receive-pack"},
	} {
		r.auth = ro
		w := f.do(r)
		if w.Code != http.StatusForbidden {
			t.Errorf("%s %s with a read-only token: %d %s, want 403", r.method, r.path, w.Code, w.Body)
		}
		if strings.HasPrefix(r.path, "/v1/") && !strings.Contains(w.Body.String(), "read-only") {
			t.Errorf("%s %s: %s doesn't say why", r.method, r.path, w.Body)
		}
	}
	// The web pages' forms.
	for _, path := range []string{"/group/open/-/settings", "/-/me/tokens", "/-/new"} {
		if w := f.post(path, ro, url.Values{"name": {"x"}, "description": {"x"}, "expires": {"never"}, "access": {"write"}}); w.Code != http.StatusForbidden {
			t.Errorf("POST %s with a read-only token: %d, want 403", path, w.Code)
		}
	}
	// MCP's write tools, even when they are on.
	if isErr, _ := f.mcpTool(t, "create_issue", `{"repo":"group/open","title":"x"}`, map[string]string{"Authorization": ro}); !isErr {
		t.Error("MCP create_issue worked with a read-only token")
	}

	if _, err := f.be.Repository(f.ctx, "new"); err == nil {
		t.Error("a read-only token created a repository")
	}
	if _, err := f.be.Repository(f.ctx, "brand-new"); err == nil {
		t.Error("a read-only token created a repository by push")
	}
	if es := f.auditLog(t); len(es) != 0 {
		t.Errorf("refused changes were recorded: %+v", es)
	}

	// The same calls with write access work.
	rw := f.token(t, "owner", true)
	if w := f.do(req{method: http.MethodPatch, path: "/v1/repos/group/open", body: `{"description":"x"}`, auth: rw}); w.Code != http.StatusNoContent {
		t.Errorf("write with a write token: %d %s", w.Code, w.Body)
	}
	if w := f.do(req{path: "/group/open.git/info/refs?service=git-receive-pack", auth: rw}); w.Code != http.StatusOK {
		t.Errorf("push access with a write token: %d", w.Code)
	}
}

// Every interface records its changes as its own, with who made them.
func TestAuditRecordsInterface(t *testing.T) {
	f := newViewFixture(t)
	config.FromContext(f.ctx).HTTP.MCPWrites = true
	owner := f.owner()

	if w := f.do(req{method: http.MethodPatch, path: "/v1/repos/group/open", body: `{"description":"by rest"}`, auth: owner}); w.Code != http.StatusNoContent {
		t.Fatalf("rest: %d %s", w.Code, w.Body)
	}
	if w := f.post("/-/me/tokens", owner, url.Values{"name": {"laptop"}, "expires": {"never"}, "access": {"write"}}); w.Code != http.StatusOK {
		t.Fatalf("web: %d %s", w.Code, w.Body)
	}
	if isErr, text := f.mcpTool(t, "create_issue", `{"repo":"group/open","title":"by mcp"}`, map[string]string{"Authorization": owner}); isErr {
		t.Fatalf("mcp: %s", text)
	}
	// Push-to-create over git's HTTP transport.
	if w := f.do(req{path: "/pushed.git/info/refs?service=git-receive-pack", auth: owner}); w.Code != http.StatusOK {
		t.Fatalf("push-to-create: %d", w.Code)
	}

	es := f.auditLog(t)
	if len(es) != 4 {
		t.Fatalf("got %d entries, want 4: %+v", len(es), es)
	}
	want := []struct{ iface, action, target, detail string }{
		{"http", "repo.create", "pushed", "by push"},
		{"mcp", "issue.create", "group/open#1", "by mcp"},
		{"web", "account.token.create", "owner", "write"},
		{"rest", "repo.update", "group/open", "by rest"},
	}
	for i, w := range want {
		e := es[i]
		if e.Interface != w.iface || e.Action != w.action || e.Target != w.target || !strings.Contains(e.Detail, w.detail) || e.Username != "owner" || e.GatewayUser != "" {
			t.Errorf("entry %d: %+v, want %+v by owner", i, e, w)
		}
	}
}

// Through Outpost's gateway, the verified identity is recorded; a forged
// or bare identity header is not, and gets no more than anonymous access.
func TestAuditGatewayIdentity(t *testing.T) {
	f := newViewFixture(t)
	config.FromContext(f.ctx).HTTP.MCPWrites = true
	// Anonymous callers may change settings here, so a caller who isn't
	// recognised still makes a change, recorded as anonymous.
	if err := f.be.SetAnonAccess(f.ctx, access.AdminAccess); err != nil {
		t.Fatal(err)
	}
	change := func(title string, r req) {
		t.Helper()
		r.method, r.path, r.body = http.MethodPatch, "/v1/repos/group/open", `{"description":"`+title+`"}`
		if w := f.do(r); w.Code != http.StatusNoContent {
			t.Fatalf("%s: %d %s", title, w.Code, w.Body)
		}
	}
	forged := f.outpost.token(t, "owner", viewHost, func(c *jwt.MapClaims) { (*c)["svc"] = "something-else" })
	expired := f.outpost.token(t, "owner", viewHost, func(c *jwt.MapClaims) { (*c)["exp"] = time.Now().Add(-time.Hour).Unix() })

	change("owner via gateway", req{identity: f.outpost.token(t, "owner", viewHost, nil)})
	change("ghost via gateway", req{identity: f.outpost.token(t, "ghost", viewHost, nil)})
	change("anonymous", req{})
	change("forged", req{identity: forged})
	change("expired", req{identity: expired})
	change("bare header", req{header: map[string]string{"X-Outpost-User": "owner"}})
	// A token in Authorization wins over the identity, and is who's recorded.
	change("token behind gateway", req{auth: f.owner(), identity: f.outpost.token(t, "stranger", viewHost, nil)})
	if isErr, text := f.mcpTool(t, "create_issue", `{"repo":"group/open","title":"mcp via gateway"}`,
		map[string]string{outpostIdentityHeader: f.outpost.token(t, "owner", viewHost, nil)}); isErr {
		t.Fatalf("mcp via gateway: %s", text)
	}

	byTitle := map[string]models.AuditEntry{}
	for _, e := range f.auditLog(t) {
		title := e.Detail
		if d, ok := strings.CutPrefix(title, `{"description":"`); ok {
			title = strings.TrimSuffix(d, `"}`)
		}
		byTitle[title] = e
	}
	for title, want := range map[string][3]string{
		"owner via gateway":    {"owner", "owner", "rest"},
		"ghost via gateway":    {"", "ghost", "rest"},
		"anonymous":            {"", "", "rest"},
		"forged":               {"", "", "rest"},
		"expired":              {"", "", "rest"},
		"bare header":          {"", "", "rest"},
		"token behind gateway": {"owner", "", "rest"},
		"mcp via gateway":      {"owner", "owner", "mcp"},
	} {
		e, ok := byTitle[title]
		if !ok {
			t.Errorf("%s: not recorded", title)
			continue
		}
		if e.Username != want[0] || e.GatewayUser != want[1] || e.Interface != want[2] {
			t.Errorf("%s: recorded as user %q, gateway %q, via %s; want %q, %q, %s", title, e.Username, e.GatewayUser, e.Interface, want[0], want[1], want[2])
		}
		if want[0] == "" && e.UserID.Valid {
			t.Errorf("%s: has a user id", title)
		}
	}
}

// The audit log is for server admins, on the API and the pages.
func TestAuditLogAccess(t *testing.T) {
	f := newViewFixture(t)
	if _, err := f.be.CreateUser(f.ctx, "root", proto.UserOptions{Admin: true}); err != nil {
		t.Fatal(err)
	}
	admin := f.token(t, "root", true)
	for i := range 3 {
		desc := strings.Repeat("x", i+1)
		if w := f.do(req{method: http.MethodPatch, path: "/v1/repos/group/open", body: `{"description":"` + desc + `"}`, auth: f.owner()}); w.Code != http.StatusNoContent {
			t.Fatalf("change %d: %d", i, w.Code)
		}
	}

	for who, c := range map[string]struct {
		auth, identity string
		want           int
	}{
		"anonymous":          {"", "", http.StatusUnauthorized},
		"a user":             {f.owner(), "", http.StatusForbidden},
		"a user via gateway": {"", f.outpost.token(t, "owner", viewHost, nil), http.StatusForbidden},
		"a forged admin":     {"", f.outpost.token(t, "root", viewHost, func(c *jwt.MapClaims) { (*c)["iss"] = "elsewhere" }), http.StatusUnauthorized},
	} {
		if w := f.do(req{path: "/v1/audit", auth: c.auth, identity: c.identity}); w.Code != c.want || strings.Contains(w.Body.String(), "repo.update") {
			t.Errorf("%s reading /v1/audit: %d %s, want %d", who, w.Code, w.Body, c.want)
		}
	}

	w := f.do(req{path: "/v1/audit?per_page=2&page=2", auth: admin})
	if w.Code != http.StatusOK {
		t.Fatalf("admin: %d %s", w.Code, w.Body)
	}
	p := decodeJSON[ops.AuditPage](t, w.Body.Bytes())
	if p.Total != 3 || p.Page != 2 || p.PerPage != 2 || len(p.Entries) != 1 {
		t.Fatalf("page 2: %+v", p)
	}
	if e := p.Entries[0]; e.Action != "repo.update" || e.User != "owner" || e.Interface != "rest" || !strings.Contains(e.Detail, `"x"`) {
		t.Errorf("oldest entry: %+v", e)
	}
	// Admins read it with a read-only token too; it changes nothing.
	if w := f.do(req{path: "/v1/audit", auth: f.token(t, "root", false)}); w.Code != http.StatusOK {
		t.Errorf("admin with a read-only token: %d", w.Code)
	}
	if w := f.do(req{method: http.MethodPost, path: "/v1/audit", auth: admin}); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST /v1/audit: %d", w.Code)
	}

	// The page.
	w = f.do(req{path: "/-/admin/audit", auth: admin})
	wantStatus(t, w, http.StatusOK, "admin audit page")
	has(t, w, "Audit log", "repo.update", "<code>group/open</code>", "REST API", `aria-current="page">Audit log`)
	w = f.do(req{path: "/-/admin/audit?page=2", auth: admin})
	wantStatus(t, w, http.StatusOK, "admin audit page 2")
	if w := f.do(req{path: "/-/admin/audit", auth: f.owner()}); w.Code == http.StatusOK || strings.Contains(w.Body.String(), "repo.update") {
		t.Errorf("a non-admin read the audit page: %d", w.Code)
	}
	if w := f.do(req{path: "/-/admin/audit"}); w.Code == http.StatusOK {
		t.Errorf("anonymous read the audit page: %d", w.Code)
	}
}
