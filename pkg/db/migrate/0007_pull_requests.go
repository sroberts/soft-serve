package migrate

import (
	"context"

	"github.com/charmbracelet/soft-serve/pkg/db"
)

const (
	pullRequestsName    = "pull_requests"
	pullRequestsVersion = 7
)

// pullRequests adds pull requests between a repository's branches: the
// requests (numbered with the repository's issues, so ICE-13 is one or the
// other), their comments (general, and on lines of the diff), reviews,
// activity, the issues they mention, and each repository's merge rule.
var pullRequests = Migration{
	Name:    pullRequestsName,
	Version: pullRequestsVersion,
	Migrate: func(ctx context.Context, tx *db.Tx) error {
		return migrateUp(ctx, tx, pullRequestsVersion, pullRequestsName)
	},
	Rollback: func(ctx context.Context, tx *db.Tx) error {
		return migrateDown(ctx, tx, pullRequestsVersion, pullRequestsName)
	},
}
