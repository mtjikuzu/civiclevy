package registration

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/party"
)

const evidencePointer = "/evidence"

// Require a clean attachment from this application revision for every proof.
// An invalid slot also blocks submission even if the caller omits the reference.
func (s *Service) checkAttachments(ctx context.Context, tx pgx.Tx, app Application, refs []string, digests map[string]string) error {
	verified, err := s.verifiedAttachments(ctx, tx, app)
	if err != nil {
		return err
	}
	for _, ref := range refs {
		if verified[ref] == "" || digests != nil && verified[ref] != digests[ref] {
			return unverifiedAttachment()
		}
	}
	return nil
}

func (s *Service) verifiedAttachments(ctx context.Context, tx pgx.Tx, app Application) (map[string]string, error) {
	items, err := party.ReadEvidence(ctx, tx, app.Reference, app.Revision, s.protectedKey, s.pack.Evidence, s.clock.Now())
	if err != nil {
		return nil, err
	}
	verified := make(map[string]string, len(items))
	for _, item := range items {
		if !item.Verified {
			return nil, unverifiedAttachment()
		}
		verified[item.Reference] = item.SHA256
	}
	return verified, nil
}

func unverifiedAttachment() error {
	return validationError(issueList{unverifiedIssue()})
}

func unverifiedIssue() party.FieldIssue {
	return party.FieldIssue{Pointer: evidencePointer, Reason: "unverified_evidence", Detail: "Provide a current, clean attachment matching each evidence reference."}
}
