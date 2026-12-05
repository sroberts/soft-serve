package ops

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/soft-serve/pkg/proto"
	"github.com/charmbracelet/soft-serve/pkg/sshutils"
	gossh "golang.org/x/crypto/ssh"
)

// Every method that changes something starts with change, which refuses a
// caller signed in with a read-only token before anything is looked up,
// and ends by recording the change in the audit log when it succeeded:
//
//	func (l *Local) DeleteRepo(ctx context.Context, name string) (err error) {
//		if err = l.change(); err != nil {
//			return err
//		}
//		defer func() { l.audited(ctx, err, "repo.delete", name, "") }()
//
// The interface the change came through is in ctx (see package audit), so
// the web pages, the REST API, MCP and SSH all record theirs without saying
// so here.

// AuditEntry is one change in the audit log.
type AuditEntry struct {
	ID   int64     `json:"id"`
	Time time.Time `json:"time"`
	// User is the Soft Serve user who made the change; empty for an
	// anonymous caller.
	User string `json:"user,omitempty"`
	// GatewayUser is the verified Outpost identity, when the change came
	// through Outpost's login gateway.
	GatewayUser string `json:"gateway_user,omitempty"`
	// Interface is web, rest, mcp, ssh, or http for git over HTTP.
	Interface string `json:"interface"`
	// Action is what was done, such as repo.create or issue.update.
	Action string `json:"action"`
	// Target is what it was done to: a repository, an issue (repo#12) or
	// a user.
	Target string `json:"target,omitempty"`
	Detail string `json:"detail,omitempty"`
}

// AuditPage is a page of the audit log, newest first.
type AuditPage struct {
	Entries []AuditEntry `json:"entries"`
	Page    int          `json:"page"`
	PerPage int          `json:"per_page"`
	Total   int64        `json:"total"`
}

// Audit log pages are perPage entries long unless asked otherwise, and
// never more than maxAuditPerPage.
const (
	auditPerPage    = 50
	maxAuditPerPage = 200
)

// AuditLog returns a page of the audit log, from 1, newest first. Only
// server admins can read it.
func (l *Local) AuditLog(ctx context.Context, page, perPage int) (AuditPage, error) {
	if err := l.admin(); err != nil {
		return AuditPage{}, err
	}
	if page < 1 {
		page = 1
	}
	if perPage < 1 {
		perPage = auditPerPage
	}
	perPage = min(perPage, maxAuditPerPage)
	es, total, err := l.be.AuditLog(ctx, perPage, (page-1)*perPage)
	if err != nil {
		return AuditPage{}, err
	}
	out := AuditPage{Entries: make([]AuditEntry, 0, len(es)), Page: page, PerPage: perPage, Total: total}
	for _, e := range es {
		out.Entries = append(out.Entries, AuditEntry{
			ID:          e.ID,
			Time:        e.CreatedAt.UTC(),
			User:        e.Username,
			GatewayUser: e.GatewayUser,
			Interface:   e.Interface,
			Action:      e.Action,
			Target:      e.Target,
			Detail:      e.Detail,
		})
	}
	return out, nil
}

// change is the gate for every change.
func (l *Local) change() error {
	if proto.IsReadOnly(l.actor.User) {
		return proto.ErrReadOnlyToken
	}
	return nil
}

// audited records a change that succeeded, when err is nil.
func (l *Local) audited(ctx context.Context, err error, action, target, detail string) {
	if err != nil {
		return
	}
	if l.actor.User == nil && l.actor.Admin {
		// An SSH admin key that belongs to no account.
		detail = strings.TrimSpace("by an admin key " + detail)
	}
	l.be.RecordChange(ctx, l.actor.User, action, target, detail)
}

// selfName is the actor's username, for changes to their own account.
func (l *Local) selfName() string {
	if l.actor.User == nil {
		return ""
	}
	return l.actor.User.Username()
}

// issueTarget names an issue in the audit log.
func issueTarget(repo string, number int64) string {
	return repo + "#" + strconv.FormatInt(number, 10)
}

// changes describes an update for the audit log: the fields that are set,
// as JSON. It is for update structs whose fields are pointers with
// omitempty, so only what changes shows.
func changes(v any) string {
	b, err := json.Marshal(v)
	if err != nil || string(b) == "{}" {
		return ""
	}
	return string(b)
}

// keyDetail names an SSH key given in authorized_keys form or as a
// fingerprint, by its fingerprint.
func keyDetail(key string) string {
	key = strings.TrimSpace(key)
	if strings.HasPrefix(key, "SHA256:") {
		return key
	}
	if pk, _, err := sshutils.ParseAuthorizedKey(key); err == nil {
		return gossh.FingerprintSHA256(pk)
	}
	return ""
}

// redactURL is a URL as the log may keep it: without credentials, query
// or fragment, which can carry secrets.
func redactURL(s string) string {
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return ""
	}
	u.User = nil
	u.RawQuery = ""
	u.Fragment = ""
	return u.String()
}

// repoCreateAction names the creation of a repository: an import when it
// copies another.
func repoCreateAction(opts CreateRepo) string {
	switch {
	case opts.Remote != "" && opts.Mirror:
		return "repo.mirror"
	case opts.Remote != "":
		return "repo.import"
	}
	return "repo.create"
}

// webhookDetail describes a webhook for the audit log, without its secret.
func webhookDetail(id int64, opts WebhookOptions) string {
	d := "id " + strconv.FormatInt(id, 10)
	if u := redactURL(opts.URL); u != "" {
		d += " " + u
	}
	shown := opts
	shown.URL = ""
	shown.Secret = ""
	if c := changes(shown); c != "" {
		d += " " + c
	}
	if opts.Secret != "" {
		d += " (secret set)"
	}
	return d
}

// tokenDetail describes an access token for the audit log, never the
// token itself.
func tokenDetail(t NewToken) string {
	scope := "read-only"
	if t.Write {
		scope = "write"
	}
	d := fmt.Sprintf("%q id %d, %s", t.Name, t.ID, scope)
	if t.ExpiresAt != nil {
		d += ", expires " + t.ExpiresAt.Format(time.DateOnly)
	}
	return d
}
