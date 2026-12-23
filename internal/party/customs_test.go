package party

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestE14wCustomsDraftKeepsTheOwnerAndRecordsTheService(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	const client = "party-customs"
	seedApprovedParty(t, s, client)
	for _, tc := range []struct {
		role      auth.Role
		reference string
		revision  int
		want      error
	}{
		{auth.RoleApplicant, client, 1, domain.ErrForbidden},
		{auth.RoleService, "missing", 1, domain.ErrNotFound},
		{auth.RoleService, client, 2, domain.ErrConflict},
		{auth.RoleService, client, 1, nil},
	} {
		var ref string
		err := s.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
			profile, _, err := loadAmendmentProfile(ctx, tx, client, 1)
			if err != nil {
				return err
			}
			profile.Contact.Phone = new("+12345679")
			actor := auth.Principal{ID: "customs", Roles: []auth.Role{tc.role}}
			ref, err = s.svc.CreateCustomsAmendmentTx(ctx, tx, actor, "request", CustomsAmendment{Party: tc.reference, Revision: tc.revision, Profile: profile}, fixedInstant)
			return err
		})
		if !errors.Is(err, tc.want) {
			t.Fatalf("role %s revision %d: %v, want %v", tc.role, tc.revision, err, tc.want)
		}
		if tc.want != nil && ref != "" {
			t.Error("refusal returned a draft")
		}
		if tc.want == nil {
			checkCustomsDraft(t, s, ref, client)
		}
	}
}

func checkCustomsDraft(t *testing.T, s *testServer, ref, client string) {
	t.Helper()
	draft, found, err := loadDraft(t.Context(), s.store, ref, false)
	if err != nil {
		t.Fatal(err)
	}
	if !found || draft.Owner != "principal-owner" || draft.Maker != "customs" || draft.SubjectParty != client || draft.State != string(StateDraft) {
		t.Error("draft lost ownership, source attribution or pending state")
	}
}
