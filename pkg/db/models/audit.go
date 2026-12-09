package models

import (
	"database/sql"
	"time"
)

// AuditEntry is one change in the audit log.
type AuditEntry struct {
	ID int64 `db:"id"`
	// UserID and Username are the Soft Serve user who made the change, if
	// any; the name is copied so the entry outlives the user.
	UserID   sql.NullInt64 `db:"user_id"`
	Username string        `db:"username"`
	// GatewayUser is the verified Outpost identity, for a change that came
	// through Outpost's login gateway.
	GatewayUser string    `db:"gateway_user"`
	Interface   string    `db:"interface"`
	Action      string    `db:"action"`
	Target      string    `db:"target"`
	Detail      string    `db:"detail"`
	CreatedAt   time.Time `db:"created_at"`
}
