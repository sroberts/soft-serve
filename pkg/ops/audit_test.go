package ops

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/soft-serve/pkg/audit"
	"github.com/charmbracelet/soft-serve/pkg/db/models"
	"github.com/charmbracelet/soft-serve/pkg/proto"
)

// readOnly signs u in with a new read-only token, as the web layer would.
func (f fixture) readOnly(t *testing.T, u proto.User) proto.User {
	t.Helper()
	tok, err := f.be.CreateAccessToken(f.ctx, u, "ro", time.Time{}, false)
	if err != nil {
		t.Fatal(err)
	}
	ro, err := f.be.UserByAccessToken(f.ctx, tok)
	if err != nil {
		t.Fatal(err)
	}
	if !proto.IsReadOnly(ro) {
		t.Fatal("a token made without write is not read-only")
	}
	return ro
}

func (f fixture) auditLog(t *testing.T) []models.AuditEntry {
	t.Helper()
	es, _, err := f.be.AuditLog(f.ctx, 1000, 0)
	if err != nil {
		t.Fatal(err)
	}
	return es
}

// Every change a read-only token asks for is refused before anything is
// looked up, even for a server admin, and nothing is recorded.
func TestReadOnlyTokenChangesNothing(t *testing.T) {
	f := newFixture(t)
	root, err := f.be.CreateUser(f.ctx, "root", proto.UserOptions{Admin: true})
	if err != nil {
		t.Fatal(err)
	}
	before := len(f.auditLog(t))

	for _, u := range []proto.User{f.owner, root} {
		svc := NewLocal(f.be, UserActor(f.readOnly(t, u)))
		ctx := f.ctx
		desc := "changed"
		calls := map[string]func() error{
			"CreateRepo":         func() error { _, err := svc.CreateRepo(ctx, CreateRepo{Name: "new"}); return err },
			"DeleteRepo":         func() error { return svc.DeleteRepo(ctx, "secret") },
			"RenameRepo":         func() error { return svc.RenameRepo(ctx, "secret", "other") },
			"UpdateRepo":         func() error { return svc.UpdateRepo(ctx, "secret", RepoUpdate{Description: &desc}) },
			"SyncMirror":         func() error { return svc.SyncMirror(ctx, "secret") },
			"DeleteBranch":       func() error { return svc.DeleteBranch(ctx, "secret", "x") },
			"DeleteTag":          func() error { return svc.DeleteTag(ctx, "secret", "x") },
			"AddCollaborator":    func() error { return svc.AddCollaborator(ctx, "secret", "stranger", "") },
			"RemoveCollaborator": func() error { return svc.RemoveCollaborator(ctx, "secret", "reader") },
			"CreateWebhook": func() error {
				_, err := svc.CreateWebhook(ctx, "secret", WebhookOptions{URL: "https://example.com/hook"})
				return err
			},
			"DeleteWebhook":     func() error { return svc.DeleteWebhook(ctx, "secret", 1) },
			"AddPublicKey":      func() error { _, err := svc.AddPublicKey(ctx, keyA); return err },
			"RemovePublicKey":   func() error { return svc.RemovePublicKey(ctx, keyA) },
			"CreateAccessToken": func() error { _, err := svc.CreateAccessToken(ctx, CreateToken{Name: "more", Write: true}); return err },
			"DeleteAccessToken": func() error { return svc.DeleteAccessToken(ctx, 1) },
			"SetUsername":       func() error { return svc.SetUsername(ctx, "renamed") },
			"CreateUser":        func() error { _, err := svc.CreateUser(ctx, CreateUser{Username: "eve"}); return err },
			"DeleteUser":        func() error { return svc.DeleteUser(ctx, "stranger") },
			"UpdateUser":        func() error { yes := true; return svc.UpdateUser(ctx, "stranger", UserUpdate{Admin: &yes}) },
			"UpdateSettings": func() error {
				lvl := "admin-access"
				_, err := svc.UpdateSettings(ctx, SettingsUpdate{AnonAccess: &lvl})
				return err
			},
			"SetIssueKey": func() error { return svc.SetIssueKey(ctx, "secret", "SEC") },
			"CreateIssue": func() error { _, err := svc.CreateIssue(ctx, "secret", IssueCreate{Title: "x"}); return err },
			"DeleteIssue": func() error { return svc.DeleteIssue(ctx, "secret", 1) },
			"CreateIssueLabel": func() error {
				_, err := svc.CreateIssueLabel(ctx, "secret", IssueLabel{Name: "bug"})
				return err
			},
			"CreateIssueProject": func() error {
				_, err := svc.CreateIssueProject(ctx, "secret", IssueProjectInput{Name: "p"})
				return err
			},
			"CreateIssueCycle":  func() error { _, err := svc.CreateIssueCycle(ctx, "secret", IssueCycleInput{}); return err },
			"OpenPull":          func() error { _, err := svc.OpenPull(ctx, "secret", PullCreate{Head: "x"}); return err },
			"UpdatePull":        func() error { _, err := svc.UpdatePull(ctx, "secret", 1, PullUpdate{Title: &desc}); return err },
			"AddPullComment":    func() error { _, err := svc.AddPullComment(ctx, "secret", 1, PullCommentInput{Body: "x"}); return err },
			"UpdatePullComment": func() error { _, err := svc.UpdatePullComment(ctx, "secret", 1, 1, "x"); return err },
			"DeletePullComment": func() error { return svc.DeletePullComment(ctx, "secret", 1, 1) },
			"ReviewPull": func() error {
				_, err := svc.ReviewPull(ctx, "secret", 1, PullReviewInput{State: "approve"})
				return err
			},
			"MergePull": func() error { _, err := svc.MergePull(ctx, "secret", 1, PullMerge{}); return err },
			"SetPullSettings": func() error {
				_, err := svc.SetPullSettings(ctx, "secret", PullSettings{RequiredApprovals: 1})
				return err
			},
		}
		for name, call := range calls {
			if err := call(); !errors.Is(err, proto.ErrReadOnlyToken) {
				t.Errorf("%s as %s with a read-only token: %v, want %v", name, u.Username(), err, proto.ErrReadOnlyToken)
			}
		}
		// Reading still works.
		if _, err := svc.Repo(ctx, "secret"); err != nil {
			t.Errorf("%s reading with a read-only token: %v", u.Username(), err)
		}
	}
	if _, err := f.be.UserByAccessToken(f.ctx, "nope"); err == nil {
		t.Fatal("a made-up token signed in")
	}
	if after := len(f.auditLog(t)); after != before {
		t.Errorf("refused changes were recorded: %d entries, had %d", after, before)
	}
	// Nothing changed underneath either.
	if _, err := f.be.Repository(f.ctx, "new"); err == nil {
		t.Error("a read-only token created a repository")
	}
}

// A read-only token caps the access its user has to every repository, so
// git over HTTP and LFS, which check the level, refuse writes too.
func TestReadOnlyTokenCapsAccess(t *testing.T) {
	f := newFixture(t)
	ro := f.readOnly(t, f.owner)
	if got := f.be.AccessLevelForUser(f.ctx, "secret", f.owner); got.String() != "admin-access" {
		t.Fatalf("owner has %s", got)
	}
	if got := f.be.AccessLevelForUser(f.ctx, "secret", ro); got.String() != "read-only" {
		t.Errorf("owner with a read-only token has %s, want read-only", got)
	}
	if got := f.be.AccessLevelForUser(f.ctx, "missing", ro); got.String() != "read-only" {
		t.Errorf("a read-only token may create %q: %s", "missing", got)
	}
}

// Changes are recorded with who made them, the interface the context
// names, what changed and to what.
func TestChangesAreAudited(t *testing.T) {
	f := newFixture(t)
	ctx := audit.WithOrigin(f.ctx, audit.Origin{Interface: audit.REST, Gateway: "ana"})
	w := f.as(f.writer)

	desc := "new words"
	if err := w.UpdateRepo(ctx, "secret", RepoUpdate{Description: &desc}); err != nil {
		t.Fatal(err)
	}
	iss, err := w.CreateIssue(audit.WithInterface(f.ctx, audit.MCP), "secret", IssueCreate{Title: "Fix it"})
	if err != nil {
		t.Fatal(err)
	}
	tok, err := f.as(f.reader).CreateAccessToken(audit.WithInterface(f.ctx, audit.Web), CreateToken{Name: "ci", Write: true})
	if err != nil {
		t.Fatal(err)
	}
	// A refused change is not one.
	wantErr(t, f.as(f.stranger).DeleteRepo(ctx, "secret"), proto.ErrRepoNotFound)
	// An SSH admin key that belongs to no account.
	lvl := "read-only"
	if _, err := NewLocal(f.be, Actor{Admin: true}).UpdateSettings(audit.WithInterface(f.ctx, audit.SSH), SettingsUpdate{AnonAccess: &lvl}); err != nil {
		t.Fatal(err)
	}

	es := f.auditLog(t)
	if len(es) != 4 {
		t.Fatalf("got %d entries, want 4: %+v", len(es), es)
	}
	// Newest first.
	settings, token, issue, repo := es[0], es[1], es[2], es[3]
	check := func(e models.AuditEntry, user, gateway, iface, action, target, detail string) {
		t.Helper()
		if e.Username != user || e.GatewayUser != gateway || e.Interface != iface || e.Action != action || e.Target != target || !strings.Contains(e.Detail, detail) {
			t.Errorf("entry %+v, want %s %s %s %s %s %q", e, user, gateway, iface, action, target, detail)
		}
		if e.CreatedAt.IsZero() {
			t.Errorf("entry %d has no time", e.ID)
		}
	}
	check(repo, "writer", "ana", "rest", "repo.update", "secret", `"description":"new words"`)
	if !repo.UserID.Valid || repo.UserID.Int64 != f.writer.ID() {
		t.Errorf("entry user id %v, want %d", repo.UserID, f.writer.ID())
	}
	check(issue, "writer", "", "mcp", "issue.create", "secret#"+strconv.FormatInt(iss.Number, 10), "Fix it")
	check(token, "reader", "", "web", "account.token.create", "reader", `"ci"`)
	if strings.Contains(token.Detail, tok.Token) {
		t.Error("the token itself is in the audit log")
	}
	check(settings, "", "", "ssh", "settings.update", "server", "admin key")
}

// An interface nobody set shows as unknown, so a missed path stands out.
func TestAuditUnknownInterface(t *testing.T) {
	f := newFixture(t)
	desc := "x"
	if err := f.as(f.owner).UpdateRepo(context.WithoutCancel(f.ctx), "secret", RepoUpdate{Description: &desc}); err != nil {
		t.Fatal(err)
	}
	if es := f.auditLog(t); len(es) != 1 || es[0].Interface != audit.Unknown {
		t.Errorf("entries %+v", es)
	}
}

// Secrets never reach the log.
func TestAuditDetailsHoldNoSecrets(t *testing.T) {
	d := webhookDetail(3, WebhookOptions{URL: "https://user:hunter2@hooks.example.com/x?key=abc#frag", Secret: "s3cret", Events: []string{"push"}})
	for _, secret := range []string{"hunter2", "abc", "s3cret", "frag", "user:"} {
		if strings.Contains(d, secret) {
			t.Errorf("webhook detail %q contains %q", d, secret)
		}
	}
	if !strings.Contains(d, "hooks.example.com/x") || !strings.Contains(d, "secret set") || !strings.Contains(d, "push") {
		t.Errorf("webhook detail %q", d)
	}
	if got := redactURL("https://tok:x-oauth@github.com/a/b.git"); got != "https://github.com/a/b.git" {
		t.Errorf("redactURL = %q", got)
	}
	if got := redactURL("/local/path"); got != "" {
		t.Errorf("redactURL of a path = %q", got)
	}
}
