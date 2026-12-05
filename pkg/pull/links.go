package pull

import (
	"context"
	"errors"

	"github.com/charmbracelet/soft-serve/pkg/db"
	"github.com/charmbracelet/soft-serve/pkg/issue"
)

// FindLinks finds the issues of the repository with tracker key that a
// request mentions: in its title, description and commit messages (texts),
// and in its head branch's name. A mention after a closing word ("Fixes
// ICE-12") closes the issue when the request is merged. Issues in other
// repositories are left out, as are numbers that aren't issues.
func FindLinks(ctx context.Context, h db.Handler, repoID int64, key, branch string, texts ...string) ([]IssueLink, error) {
	closes := map[int64]bool{}
	var order []int64
	add := func(ref issue.Ref) error {
		if ref.Key != key {
			return nil
		}
		row, err := issue.ByNumber(ctx, h, repoID, ref.Number)
		if errors.Is(err, issue.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if _, seen := closes[row.ID]; !seen {
			order = append(order, row.ID)
		}
		closes[row.ID] = closes[row.ID] || ref.Closes
		return nil
	}
	for _, t := range texts {
		for _, ref := range issue.ParseMessage(t) {
			if err := add(ref); err != nil {
				return nil, err
			}
		}
	}
	for _, ref := range issue.ParseBranch(branch) {
		if err := add(ref); err != nil {
			return nil, err
		}
	}
	out := make([]IssueLink, len(order))
	for i, id := range order {
		out[i] = IssueLink{IssueID: id, Closes: closes[id]}
	}
	return out, nil
}
