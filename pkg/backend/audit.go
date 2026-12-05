package backend

import (
	"context"
	"database/sql"

	"github.com/charmbracelet/soft-serve/pkg/audit"
	"github.com/charmbracelet/soft-serve/pkg/db"
	"github.com/charmbracelet/soft-serve/pkg/db/models"
	"github.com/charmbracelet/soft-serve/pkg/proto"
)

// maxAuditDetail bounds an entry's detail, so a long value someone typed
// can't bloat the log.
const maxAuditDetail = 500

// RecordChange adds an entry to the audit log: user (nil for an anonymous
// caller) did action to target, through the interface ctx's audit.Origin
// names. Actions are dotted, noun first: "repo.create", "issue.update".
// Targets name what changed: a repository, "repo#12" for an issue, a
// username. Detail is optional and is cut short when long.
//
// The change has already happened, so a failure to record it is logged
// rather than returned.
func (d *Backend) RecordChange(ctx context.Context, user proto.User, action, target, detail string) {
	d.RecordChangeFrom(ctx, audit.FromContext(ctx), user, action, target, detail)
}

// RecordChangeFrom is RecordChange with the origin given rather than read
// from ctx, for git hooks, which get theirs from the environment.
func (d *Backend) RecordChangeFrom(ctx context.Context, o audit.Origin, user proto.User, action, target, detail string) {
	if r := []rune(detail); len(r) > maxAuditDetail {
		detail = string(r[:maxAuditDetail]) + "…"
	}
	e := models.AuditEntry{
		GatewayUser: o.Gateway,
		Interface:   o.Interface,
		Action:      action,
		Target:      target,
		Detail:      detail,
	}
	if user != nil {
		e.UserID = sql.NullInt64{Int64: user.ID(), Valid: true}
		e.Username = user.Username()
	}
	// The change may have been made inside a request that is ending, so
	// the entry is written even if ctx is canceled.
	if err := d.store.CreateAuditEntry(context.WithoutCancel(ctx), d.db, e); err != nil {
		d.logger.Error("failed to record change in the audit log", "action", action, "target", target, "err", db.WrapError(err))
	}
}

// AuditLog returns up to limit entries of the audit log, newest first,
// after skipping offset, and how many entries there are in all.
func (d *Backend) AuditLog(ctx context.Context, limit, offset int) ([]models.AuditEntry, int64, error) {
	total, err := d.store.CountAuditEntries(ctx, d.db)
	if err != nil {
		return nil, 0, db.WrapError(err)
	}
	es, err := d.store.ListAuditEntries(ctx, d.db, limit, offset)
	if err != nil {
		return nil, 0, db.WrapError(err)
	}
	return es, total, nil
}
