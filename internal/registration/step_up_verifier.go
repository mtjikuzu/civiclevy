package registration

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

// OneTimeStepUpVerifier verifies a step-up proof as a one-time code the owner
// received on a contact channel on file. It never accepts an arbitrary code.
type OneTimeStepUpVerifier struct {
	service *Service
}

// OneTimeCodeStepUpVerifier is an explicit name for the one-time-code verifier.
type OneTimeCodeStepUpVerifier = OneTimeStepUpVerifier

// RegistryStepUpVerifier is the registry-backed step-up verifier.
type RegistryStepUpVerifier = OneTimeStepUpVerifier

// NewOneTimeStepUpVerifier returns the registry-backed step-up verifier used
// for money operations.
func NewOneTimeStepUpVerifier(service *Service) *OneTimeStepUpVerifier {
	return &OneTimeStepUpVerifier{service: service}
}

// NewOneTimeCodeStepUpVerifier returns the one-time-code step-up verifier.
func NewOneTimeCodeStepUpVerifier(service *Service) *OneTimeStepUpVerifier {
	return NewOneTimeStepUpVerifier(service)
}

// VerifyStepUp implements StepUpVerifier. Missing or unknown codes, and owners
// without a contact channel on file, all answer step_up_required.
func (v *OneTimeStepUpVerifier) VerifyStepUp(ctx context.Context, actor domain.PrincipalID,
	proof string) (string, error) {
	trimmed := strings.TrimSpace(proof)
	if trimmed == "" || v == nil || v.service == nil || v.service.store == nil ||
		v.service.oneTimeCode == nil || actor == "" {
		return "", stepUpRequired()
	}
	recipients, err := v.service.stepUpRecipients(ctx, actor)
	if err != nil {
		return "", err
	}
	for _, recipient := range recipients {
		if err := v.service.oneTimeCode.Verify(ctx, actor, recipient, trimmed); err != nil {
			continue
		}
		sum := sha256.Sum256([]byte(string(actor) + "\x00" + trimmed))
		return "stepup-" + hex.EncodeToString(sum[:]), nil
	}
	return "", stepUpRequired()
}

func stepUpRequired() error {
	return domain.NewConflict(domain.ReasonStepUpRequired, "/step_up", "step-up authentication is required")
}

func (s *Service) stepUpRecipients(ctx context.Context, actor domain.PrincipalID) ([]string, error) {
	rows, err := s.store.Query(ctx, `SELECT v.profile
		FROM party p JOIN party_profile_version v
		  ON v.party = p.reference AND v.revision = p.revision
		WHERE p.owner = $1 ORDER BY p.created_at, p.reference`, string(actor))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	seen := make(map[string]bool)
	var recipients []string
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var profile party.Profile
		if err := party.DecodeProfile(s.store, raw, &profile); err != nil {
			return nil, err
		}
		for _, channel := range []string{channelPhone, channelEmail} {
			recipient := contactValue(profile, channel)
			if recipient == "" || seen[recipient] {
				continue
			}
			seen[recipient] = true
			recipients = append(recipients, recipient)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return recipients, nil
}
