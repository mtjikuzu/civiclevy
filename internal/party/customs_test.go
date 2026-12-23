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
	err := s.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		profile, _, err := loadAmendmentProfile(ctx, tx, client, 1)
		if err != nil {
			return err
		}
		profile.Contact.Phone = new("+12345679")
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
			actor := auth.Principal{ID: "customs", Roles: []auth.Role{tc.role}}
			ref, err := s.svc.CreateCustomsAmendmentTx(ctx, tx, actor, "request", tc.reference, tc.revision, profile, fixedInstant)
			if !errors.Is(err, tc.want) {
				t.Fatalf("role %s revision %d: %v, want %v", tc.role, tc.revision, err, tc.want)
			}
			if tc.want != nil {
				if ref != "" {
					t.Error("refusal returned a draft")
				}
				continue
			}
			draft, found, err := s.svc.LoadDraftTx(ctx, tx, ref, false)
			if err != nil {
				return err
			}
			if !found || draft.Owner != "principal-owner" || draft.Maker != string(actor.ID) || draft.SubjectParty != client || draft.State != string(StateDraft) {
				t.Error("draft lost ownership, source attribution or pending state")
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
