package migrate

import (
	"context"

	"github.com/charmbracelet/soft-serve/pkg/db"
)

const (
	writeSafeguardsName    = "write_safeguards"
	writeSafeguardsVersion = 6
)

// writeSafeguards adds the audit log, and a scope to access tokens. New
// tokens are read-only unless created with the write scope; tokens that
// exist already keep the full access they had, so nothing that uses one
// stops working.
var writeSafeguards = Migration{
	Name:    writeSafeguardsName,
	Version: writeSafeguardsVersion,
	Migrate: func(ctx context.Context, tx *db.Tx) error {
		return migrateUp(ctx, tx, writeSafeguardsVersion, writeSafeguardsName)
	},
	Rollback: func(ctx context.Context, tx *db.Tx) error {
		return migrateDown(ctx, tx, writeSafeguardsVersion, writeSafeguardsName)
	},
}
