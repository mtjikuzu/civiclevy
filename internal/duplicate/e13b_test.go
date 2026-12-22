package duplicate

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestE13bFinalExactConflictReopensClearedNameCase(t *testing.T) {
	t.Parallel()
	svc, st, _ := newTestService(t)
	subject := individualSubject("000000001", "Katherine Johnson")
	winner, err := svc.Reserve(t.Context(), reservationCommand("winner", 1, subject))
	if err != nil {
		t.Fatal(err)
	}
	cmd := screeningCommand("loser", 1, individualSubject("000000002", "Katherine Johnson"))
	if _, err := svc.Screen(t.Context(), cmd); err != nil {
		t.Fatal(err)
	}
	resolve := ResolveCommand{Application: cmd.Application, Revision: 1, CandidateReference: winner.Reference,
		Actor: checker("A", "reviewer"), Reason: "different documents", Resolution: ResolutionDistinct, Subject: cmd.Subject}
	if _, err := svc.Resolve(t.Context(), resolve); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Reserve(t.Context(), reservationCommand("winner", 2, cmd.Subject)); err != nil {
		t.Fatal(err)
	}
	for _, want := range []int{1, 0} {
		err := withTx(t, st, func(ctx context.Context, tx pgx.Tx) error {
			result, err := svc.ScreenExactTx(ctx, tx, cmd)
			if err != nil {
				return err
			}
			if result.NewCandidates != want || len(result.Candidates) != 1 || result.Candidates[0].Criterion != CriterionExactIdentity || result.Candidates[0].Resolution != ResolutionOpen {
				t.Fatalf("final exact review = %+v", result)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := svc.Resolve(t.Context(), resolve); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("distinct clearance error = %v", err)
	}
}

func TestE13bExactScreenRequiresMatchingPassportIssuer(t *testing.T) {
	t.Parallel()
	svc, st, _ := newTestService(t)
	if _, err := svc.Reserve(t.Context(), reservationCommand("winner", 1, passportSubject("AWAY", "AB123456", "Ada Lovelace"))); err != nil {
		t.Fatal(err)
	}
	cmd := screeningCommand("other", 1, passportSubject("HOME", "AB123456", "Ada Lovelace"))
	err := withTx(t, st, func(ctx context.Context, tx pgx.Tx) error {
		_, err := svc.ScreenExactTx(ctx, tx, cmd)
		return err
	})
	if !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("missing collision error = %v", err)
	}
	if got := scalarInt(t, st, `SELECT count(*) FROM review_candidate`); got != 0 {
		t.Fatalf("unexpected cases = %d", got)
	}
}
