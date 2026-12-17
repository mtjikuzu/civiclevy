package party

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestLightDraftUsesCallerTransaction(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	actor := auth.Principal{ID: "applicant", Roles: []auth.Role{auth.RoleApplicant}}
	kind := kindIndividual
	input := LightDraftInput{Kind: &kind, Profile: &profileInput{}}
	rollback := errors.New("submission refused")
	err := s.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		draft, err := s.svc.CreateLightTx(ctx, tx, actor, "light-test", input, fixedInstant)
		if err != nil {
			return err
		}
		saved, found, err := loadDraft(ctx, tx, draft.Reference, false)
		if err != nil {
			return err
		}
		if !found || saved.Purpose != purposeLight || saved.Owner != string(actor.ID) || saved.Revision != 1 || saved.Kind != kind {
			t.Fatalf("staged draft: %+v", saved)
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatalf("transaction: %v", err)
	}
	if scalarInt(t, s.store, `SELECT (SELECT count(*) FROM party_application)+(SELECT count(*) FROM party_application_version)+(SELECT count(*) FROM party_application_contributor)+(SELECT count(*) FROM history_record)`) != 0 {
		t.Fatal("light draft escaped rollback")
	}
}

func TestLightDraftRejectsUnauthorizedAndInvalidInput(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	err := s.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		actor := auth.Principal{ID: "reader", Roles: []auth.Role{auth.RoleAuditor}}
		if _, err := s.svc.CreateLightTx(ctx, tx, actor, "no-access", LightDraftInput{}, fixedInstant); !errors.Is(err, domain.ErrForbidden) {
			t.Fatalf("auditor: %v", err)
		}
		actor.Roles = []auth.Role{auth.RoleApplicant}
		_, err := s.svc.CreateLightTx(ctx, tx, actor, "invalid", LightDraftInput{}, fixedInstant)
		var validation *ValidationError
		if !errors.As(err, &validation) || len(validation.Issues) != 2 {
			t.Fatalf("missing kind and profile: %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if scalarInt(t, s.store, `SELECT count(*) FROM party_application`) != 0 {
		t.Fatal("invalid draft stored")
	}
}
