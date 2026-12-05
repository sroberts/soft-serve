package store

import (
	"context"

	"github.com/charmbracelet/soft-serve/pkg/db"
	"github.com/charmbracelet/soft-serve/pkg/db/models"
)

// AuditStore keeps the audit log.
type AuditStore interface {
	// CreateAuditEntry adds an entry; its ID and CreatedAt are ignored.
	CreateAuditEntry(ctx context.Context, h db.Handler, e models.AuditEntry) error
	// ListAuditEntries returns up to limit entries, newest first, skipping
	// the newest offset.
	ListAuditEntries(ctx context.Context, h db.Handler, limit, offset int) ([]models.AuditEntry, error)
	// CountAuditEntries returns how many entries there are.
	CountAuditEntries(ctx context.Context, h db.Handler) (int64, error)
}
