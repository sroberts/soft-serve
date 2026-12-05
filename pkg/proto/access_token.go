package proto

import "time"

// AccessToken represents an access token.
type AccessToken struct {
	ID        int64
	Name      string
	UserID    int64
	TokenHash string
	ExpiresAt time.Time
	CreatedAt time.Time
	// Write is whether the token may change things; without it, the
	// token can only read.
	Write bool
}

// The scopes an access token can have.
const (
	// TokenScopeRead is a token that can only read.
	TokenScopeRead = "read"
	// TokenScopeWrite is a token that can do anything its user can.
	TokenScopeWrite = "write"
)
