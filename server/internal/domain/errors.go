package domain

import (
	"errors"
	"fmt"
)

var (
	ErrUnauthorized   = errors.New("unauthorized")
	ErrForbidden      = errors.New("forbidden")
	ErrConflict       = errors.New("conflict")
	ErrStale          = errors.New("stale")
	ErrIncomplete     = errors.New("incomplete")
	ErrBudget         = errors.New("budget exceeded")
	ErrUnavailable    = errors.New("unavailable")
	ErrJournalMissing = fmt.Errorf("%w: journal head missing", ErrUnavailable)
	ErrPolicyMissing  = fmt.Errorf("%w: project policy missing", ErrForbidden)
	ErrDeleted        = errors.New("deleted")
	ErrInvalidInput   = errors.New("invalid input")
	// ErrUnknownOutcome reports a write whose request may have committed but
	// whose receipt was lost or invalid. Callers reconcile; they never retry blind.
	ErrUnknownOutcome = errors.New("unknown outcome")
	// ErrProjectRequired refuses a request that omits project_id when the
	// calling credential is authorized for several projects, or none, so no
	// project can be inferred. It is an ErrInvalidInput.
	ErrProjectRequired = fmt.Errorf("%w: project_id is required", ErrInvalidInput)
)

// DefaultProject returns project when it is set. When it is empty, it returns
// the credential's only authorized project, so a credential granted exactly one
// project need not name it. It never widens access: the result is one of the
// granted projects, and callers authorize it exactly as if it had been named.
// Several projects, or none, refuse with ErrProjectRequired.
func DefaultProject(project string, authorized []string) (string, error) {
	if project != "" {
		return project, nil
	}
	if len(authorized) != 1 || ValidateIDs(authorized[0]) != nil {
		return "", ErrProjectRequired
	}
	return authorized[0], nil
}
