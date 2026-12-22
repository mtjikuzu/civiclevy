package party

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestDelegatedDraftPreservesOwnershipAndRejectsBankInput(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	const client = "party-client"
	seedApprovedParty(t, s, client)
	actor := auth.Principal{ID: "agent", Roles: []auth.Role{auth.RoleApplicant}}
	var profile profileInput
	if err := json.Unmarshal([]byte(mustJSON(t, validIndividual())), &profile); err != nil {
		t.Fatal(err)
	}
	err := s.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		create := func(ref string, in DelegatedAmendment) (Draft, error) {
			return s.svc.CreateDelegatedAmendmentTx(ctx, tx, actor, "request", ref, in, fixedInstant)
		}
		if _, err := create("unknown", DelegatedAmendment{}); !errors.Is(err, domain.ErrForbidden) {
			t.Errorf("unknown client: %v", err)
		}
		if _, err := create(client, DelegatedAmendment{}); err == nil {
			t.Error("accepted empty draft")
		}
		in := DelegatedAmendment{Profile: &profile, PriorPartyRevision: 2}
		if _, err := create(client, in); !errors.Is(err, domain.ErrConflict) {
			t.Errorf("stale revision: %v", err)
		}
		in.PriorPartyRevision = 1
		bank := "BANK00001"
		profile.BankReference = &bank
		if _, err := create(client, in); !errors.Is(err, domain.ErrForbidden) {
			t.Errorf("bank input: %v", err)
		}
		profile.BankReference = nil
		draft, err := create(client, in)
		if err != nil {
			return err
		}
		if draft.Owner != "principal-owner" || draft.Maker != "agent" || draft.SubjectParty != client {
			t.Error("draft lost client or agent")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
