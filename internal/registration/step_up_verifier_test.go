package registration

import (
	"context"
	"errors"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestOneTimeStepUpVerifierRequiresIssuedOwnerCode(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approveIndividual(t, s)
	verifier := NewOneTimeCodeStepUpVerifier(s.svc)
	actor := domain.PrincipalID("principal-owner")

	reference, err := verifier.VerifyStepUp(t.Context(), actor, DefaultOneTimeCode)
	if err != nil || reference == "" {
		t.Fatalf("valid code = %q, %v", reference, err)
	}
	for _, tc := range []struct {
		name  string
		actor domain.PrincipalID
		proof string
	}{
		{"missing", actor, ""},
		{"blank", actor, "   "},
		{"unissued", actor, "not-a-code"},
		{"unknown owner", "principal-unknown", DefaultOneTimeCode},
	} {
		_, err := verifier.VerifyStepUp(t.Context(), tc.actor, tc.proof)
		var conflict domain.ConflictError
		if !errors.As(err, &conflict) || conflict.Conflict().Reason != domain.ReasonStepUpRequired {
			t.Errorf("%s = %v, want step_up_required", tc.name, err)
		}
	}
	var nilVerifier *OneTimeStepUpVerifier
	if _, err := nilVerifier.VerifyStepUp(t.Context(), actor, DefaultOneTimeCode); err == nil {
		t.Fatal("nil verifier accepted a code")
	}
	var nilService *Service
	if _, err := NewOneTimeStepUpVerifier(nilService).VerifyStepUp(t.Context(), actor, DefaultOneTimeCode); err == nil {
		t.Fatal("nil service verifier accepted a code")
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := verifier.VerifyStepUp(cancelled, actor, DefaultOneTimeCode); err == nil {
		t.Fatal("cancelled verifier accepted a code")
	}
}

func TestOneTimeStepUpVerifierRejectsUndecodableProfile(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := approveIndividual(t, s)
	if _, err := s.store.Exec(t.Context(),
		`UPDATE party_profile_version SET profile='{"channels":{"cipher":"%%%"}}'::jsonb WHERE party=$1`,
		approved.Party); err != nil {
		t.Fatal(err)
	}
	verifier := NewOneTimeStepUpVerifier(s.svc)
	if _, err := verifier.VerifyStepUp(t.Context(), "principal-owner", DefaultOneTimeCode); err == nil {
		t.Fatal("undecodable profile verifier accepted a code")
	}
}
