package duplicate

import (
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// The registry attests to the authenticated controller's decision. Use a
// versioned domain separate from credential JOSE and PostgreSQL time precision.
func dispositionPayload(c Candidate) []any {
	return []any{"civiclevy/duplicate/v1", c.Application, c.Revision, c.CandidateReference,
		c.Criterion, c.Office, c.PackVersion, c.Resolution, c.Reviewer, c.ResolutionReason, c.ResolvedAt.UnixMicro()}
}

// SignEvidenceRequest binds the application-level request to its controller.
// No candidate identifiers are needed in the owner-visible return history.
func (s *Service) SignEvidenceRequest(application string, revision int, actor domain.PrincipalID, reason string) (string, error) {
	return s.signDisposition([]any{"civiclevy/duplicate-evidence/v1", application, revision, actor, reason})
}

func (s *Service) signDisposition(fields []any) (string, error) {
	seed, err := hex.DecodeString(s.pack.Credential.SigningSeed)
	if err != nil || len(seed) != ed25519.SeedSize {
		return "", errors.New("invalid disposition signing key")
	}
	payload, err := json.Marshal(fields)
	if err != nil {
		return "", err
	}
	signature := hex.EncodeToString(ed25519.Sign(ed25519.NewKeyFromSeed(seed), payload))
	if !s.verifySignature(payload, signature) {
		return "", errors.New("disposition signing key mismatch")
	}
	return signature, nil
}

// VerifyDisposition verifies a stored or returned resolution against the pack's trusted public key.
func (s *Service) VerifyDisposition(c Candidate) bool {
	if c.ResolvedAt == nil {
		return false
	}
	payload, err := json.Marshal(dispositionPayload(c))
	return err == nil && s.verifySignature(payload, c.ResolutionSignature)
}

func (s *Service) verifySignature(payload []byte, signature string) bool {
	key, err := hex.DecodeString(s.pack.Credential.PublicKey)
	if err != nil || len(key) != ed25519.PublicKeySize {
		return false
	}
	sig, err := hex.DecodeString(signature)
	return err == nil && ed25519.Verify(key, payload, sig)
}

// CheckDispositionsTx checks the current revision before a final decision.
// Confirming controllers cannot decide the subsequent rejection or link.
func (s *Service) CheckDispositionsTx(ctx context.Context, tx pgx.Tx, application string, revision int, actor domain.PrincipalID) error {
	candidates, err := listCandidates(ctx, tx, application, revision)
	if err != nil {
		return err
	}
	for _, c := range candidates {
		if c.Resolution == ResolutionOpen {
			continue
		}
		if !s.VerifyDisposition(c) {
			return domain.NewConflict(domain.ReasonResolutionNotAllowed, "/candidate", "a duplicate resolution is no longer valid")
		}
		if c.Resolution == ResolutionConfirmed && c.Reviewer == string(actor) {
			return domain.ErrForbidden
		}
	}
	return nil
}
