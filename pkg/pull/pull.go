// Package pull is pull requests between a repository's branches: a request
// to merge a head branch into a base branch, with a title, a description,
// comments (general ones, and ones on lines of the diff), reviews and an
// activity log. Requests take their numbers from the repository's issue
// tracker, so ICE-13 is either an issue or a request, never both.
//
// This package is the rules and the storage. Who may do what is decided in
// package ops; the merge itself is the backend's.
package pull

import "strings"

// Statuses.
const (
	Open   = "open"
	Draft  = "draft"
	Merged = "merged"
	Closed = "closed"
)

// Statuses are every status, in the order lists show them.
var Statuses = []string{Open, Draft, Merged, Closed}

// IsActive reports whether a request with status can still change: open or
// a draft.
func IsActive(status string) bool { return status == Open || status == Draft }

// StatusLabel names a status in words.
func StatusLabel(status string) string {
	switch status {
	case Open:
		return "Open"
	case Draft:
		return "Draft"
	case Merged:
		return "Merged"
	case Closed:
		return "Closed"
	}
	return status
}

// ParseStatus reads a status, ignoring case.
func ParseStatus(s string) (string, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	for _, st := range Statuses {
		if st == s {
			return st, true
		}
	}
	return "", false
}

// Merge methods.
const (
	// MethodMerge makes a merge commit with both branches as parents.
	MethodMerge = "merge"
	// MethodSquash makes one commit on the base with all of head's
	// changes.
	MethodSquash = "squash"
	// MethodFastForward moves the base to head; it works only when the
	// base has nothing head doesn't.
	MethodFastForward = "fast_forward"
	// MethodPush is recorded when a request is found merged because its
	// head was pushed into the base by hand.
	MethodPush = "push"
)

// Methods are the merge methods a caller can ask for.
var Methods = []string{MethodMerge, MethodSquash, MethodFastForward}

// ParseMethod reads a merge method loosely: "fast-forward", "ff" and
// "fast_forward" are the same.
func ParseMethod(s string) (string, bool) {
	s = strings.NewReplacer("-", "_", " ", "_").Replace(strings.ToLower(strings.TrimSpace(s)))
	switch s {
	case "", MethodMerge, "merge_commit":
		return MethodMerge, true
	case MethodSquash:
		return MethodSquash, true
	case MethodFastForward, "ff", "fastforward":
		return MethodFastForward, true
	}
	return "", false
}

// MethodLabel names a merge method in words.
func MethodLabel(m string) string {
	switch m {
	case MethodMerge:
		return "Merge commit"
	case MethodSquash:
		return "Squash and merge"
	case MethodFastForward:
		return "Fast-forward"
	case MethodPush:
		return "Pushed"
	}
	return m
}

// Review states.
const (
	Approved         = "approved"
	ChangesRequested = "changes_requested"
	Commented        = "commented"
)

// ReviewStates are the states a review can have.
var ReviewStates = []string{Approved, ChangesRequested, Commented}

// ParseReviewState reads a review state loosely: "approve", "request
// changes" and "comment" work too.
func ParseReviewState(s string) (string, bool) {
	s = strings.NewReplacer("-", "_", " ", "_").Replace(strings.ToLower(strings.TrimSpace(s)))
	switch s {
	case Approved, "approve":
		return Approved, true
	case ChangesRequested, "request_changes", "changes":
		return ChangesRequested, true
	case Commented, "comment":
		return Commented, true
	}
	return "", false
}

// Event kinds in a request's activity.
const (
	EventCreated      = "created"
	EventTitle        = "title"
	EventDescription  = "description"
	EventBase         = "base"
	EventStatus       = "status"
	EventPushed       = "pushed"
	EventMerged       = "merged"
	EventBranchDelete = "branch_deleted"
	EventReviewed     = "reviewed"
)
