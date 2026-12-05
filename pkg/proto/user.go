package proto

import "golang.org/x/crypto/ssh"

// User is an interface representing a user.
type User interface {
	// ID returns the user's ID.
	ID() int64
	// Username returns the user's username.
	Username() string
	// IsAdmin returns whether the user is an admin.
	IsAdmin() bool
	// PublicKeys returns the user's public keys.
	PublicKeys() []ssh.PublicKey
	// Password returns the user's password hash.
	Password() string
}

// ReadOnlyUser is implemented by a User that may only read, such as one
// signed in with a read-only access token.
type ReadOnlyUser interface {
	User
	// ReadOnly reports whether the user may only read.
	ReadOnly() bool
}

// IsReadOnly reports whether u may only read: it was signed in with an
// access token that has no write scope. Its access to every repository is
// capped at read-only, and every change it asks for is refused.
func IsReadOnly(u User) bool {
	ro, ok := u.(ReadOnlyUser)
	return ok && ro.ReadOnly()
}

// UserOptions are options for creating a user.
type UserOptions struct {
	// Admin is whether the user is an admin.
	Admin bool
	// PublicKeys are the user's public keys.
	PublicKeys []ssh.PublicKey
}
