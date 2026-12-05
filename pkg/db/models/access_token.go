package models

import (
	"database/sql"
	"time"
)

// AccessToken represents an access token.
type AccessToken struct {
	ID        int64        `db:"id"`
	Name      string       `db:"name"`
	UserID    int64        `db:"user_id"`
	Token     string       `db:"token"`
	ExpiresAt sql.NullTime `db:"expires_at"`
	// Scope is "read" for a read-only token, "write" for one that can
	// also change things.
	Scope     string    `db:"scope"`
	CreatedAt time.Time `db:"created_at"`
	UpdatedAt time.Time `db:"updated_at"`
}
