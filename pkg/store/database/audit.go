package database

import (
	"context"

	"github.com/charmbracelet/soft-serve/pkg/db"
	"github.com/charmbracelet/soft-serve/pkg/db/models"
	"github.com/charmbracelet/soft-serve/pkg/store"
)

type auditStore struct{}

var _ store.AuditStore = (*auditStore)(nil)

// CreateAuditEntry implements store.AuditStore.
func (*auditStore) CreateAuditEntry(ctx context.Context, h db.Handler, e models.AuditEntry) error {
	query := h.Rebind(`INSERT INTO audit_log (user_id, username, gateway_user, interface, action, target, detail, created_at)
	VALUES (?, ?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP)`)
	_, err := h.ExecContext(ctx, query, e.UserID, e.Username, e.GatewayUser, e.Interface, e.Action, e.Target, e.Detail)
	return err
}

// ListAuditEntries implements store.AuditStore.
func (*auditStore) ListAuditEntries(ctx context.Context, h db.Handler, limit, offset int) ([]models.AuditEntry, error) {
	query := h.Rebind(`SELECT * FROM audit_log ORDER BY id DESC LIMIT ? OFFSET ?`)
	var m []models.AuditEntry
	err := h.SelectContext(ctx, &m, query, limit, offset)
	return m, err
}

// CountAuditEntries implements store.AuditStore.
func (*auditStore) CountAuditEntries(ctx context.Context, h db.Handler) (int64, error) {
	var n int64
	err := h.GetContext(ctx, &n, `SELECT COUNT(*) FROM audit_log`)
	return n, err
}
