package migrate

import (
	"context"
	"testing"

	"github.com/charmbracelet/soft-serve/pkg/config"
	"github.com/charmbracelet/soft-serve/pkg/db/internal/test"
)

func TestMigrate(t *testing.T) {
	// XXX: we need a config.Config in the context for the migrations to run
	// properly. Some migrations depend on the config being present.
	ctx := config.WithContext(context.TODO(), config.DefaultConfig())
	dbx, err := test.OpenSqlite(ctx, t)
	if err != nil {
		t.Fatal(err)
	}
	if err := Migrate(ctx, dbx); err != nil {
		t.Errorf("Migrate() => %v, want nil error", err)
	}
}

// Tokens issued before scopes existed keep the full access they had; new
// ones are read-only unless they ask for more. Rolling back drops the scope
// and the audit log again.
func TestWriteSafeguardsMigration(t *testing.T) {
	ctx := config.WithContext(context.TODO(), config.DefaultConfig())
	dbx, err := test.OpenSqlite(ctx, t)
	if err != nil {
		t.Fatal(err)
	}
	if err := Migrate(ctx, dbx); err != nil {
		t.Fatal(err)
	}
	// Roll back every migration after this one, then this one.
	for range len(migrations) - writeSafeguardsVersion + 1 {
		if err := Rollback(ctx, dbx); err != nil {
			t.Fatalf("rollback: %v", err)
		}
	}
	var n int
	if err := dbx.GetContext(ctx, &n, "SELECT COUNT(*) FROM sqlite_master WHERE name = 'audit_log'"); err != nil || n != 0 {
		t.Fatalf("audit_log after rollback: %d, %v", n, err)
	}

	// A token from before the migration.
	if _, err := dbx.ExecContext(ctx, `INSERT INTO access_tokens (token, name, user_id, updated_at) VALUES ('old', 'old', 1, CURRENT_TIMESTAMP)`); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(ctx, dbx); err != nil {
		t.Fatal(err)
	}
	if _, err := dbx.ExecContext(ctx, `INSERT INTO access_tokens (token, name, user_id, updated_at) VALUES ('new', 'new', 1, CURRENT_TIMESTAMP)`); err != nil {
		t.Fatal(err)
	}
	for token, want := range map[string]string{"old": "write", "new": "read"} {
		var scope string
		if err := dbx.GetContext(ctx, &scope, "SELECT scope FROM access_tokens WHERE token = ?", token); err != nil {
			t.Fatal(err)
		}
		if scope != want {
			t.Errorf("token %s has scope %q, want %q", token, scope, want)
		}
	}
}
