// Package taxpayer assigns permanent taxpayer identification numbers inside a
// transaction, preserving prior assignments and appending history atomically.
// It exposes a service other slices call; it deliberately has no HTTP handler.
package taxpayer

import (
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// StatusActive is the status of a taxpayer created by full completion.
const StatusActive = "active"

// HistoryActionTINAssigned is the history action recorded with an assignment.
const HistoryActionTINAssigned = "tin_assigned"

// ErrExhausted reports that no usable serial remains in the configured range.
var ErrExhausted = domain.NewError(domain.CodeConflict, "permanent TIN range exhausted")

// Record is one permanent taxpayer registration with its unique TIN.
type Record struct {
	Reference    string     `json:"reference"`
	Party        string     `json:"party"`
	TIN          domain.TIN `json:"tin"`
	RegisteredOn string     `json:"registered_on"`
	Status       string     `json:"status"`
	CreatedAt    time.Time  `json:"created_at"`
}

// Command identifies the subject and the actor context for an allocation.
type Command struct {
	Party     string
	Actor     domain.PrincipalID
	Office    string
	RequestID string
}

func (c Command) validate() error {
	if strings.TrimSpace(c.Party) == "" {
		return domain.ErrInvalid
	}
	return nil
}
