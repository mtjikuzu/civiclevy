package credential

import "github.com/mtjikuzu/civiclevy/internal/domain"

const (
	statusPending = "pending"
	statusExpired = "expired"
)

// Credential lifecycle actions published through Registry history.
const (
	ActionIssued  = "credential_issued"
	ActionExpired = "credential_expired"
	ActionRevoked = "credential_revoked"
)

var errTransition = domain.NewConflict(domain.ReasonIssuedDocumentTransition, "/credential", "invalid credential state transition")

// A replacement issues a new serial. A revoked serial has no outgoing edge.
// A lapsed document may still be explicitly revoked on account closure.
func (c Credential) transition(next string) (string, error) {
	permitted := map[string]map[string]string{
		statusPending: {StatusValid: ActionIssued},
		StatusValid:   {StatusInvalid: ActionRevoked, statusExpired: ActionExpired},
		statusExpired: {StatusInvalid: ActionRevoked},
	}
	action, ok := permitted[c.Status][next]
	if !ok {
		return "", errTransition
	}
	return action, nil
}
