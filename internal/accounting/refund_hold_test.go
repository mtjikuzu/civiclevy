package accounting

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const refundFlag = "refund_verify_hold"

func reserveAssessment(t *testing.T, f assessmentFixture, creditID int64, purpose string, minor int64) ReservationResult {
	t.Helper()
	s := CreditReservations{Clock: f.Clock, Actor: testPayments}
	var result ReservationResult
	err := f.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		result, err = s.Reserve(ctx, tx, creditID, purpose, "CLAIM", minor)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestRefundVerificationBlocksOnlyRefundReservation(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	const grant = 60_000_00
	payload := f.Handoff("VERIFY", -grant)
	payload[refundFlag] = true
	f.post(t, payload)
	var id int64
	var ref string
	err := f.store.QueryRow(t.Context(), `SELECT c.id,c.credit_reference FROM credit c
		JOIN credit_balance b ON b.credit_id=c.id JOIN accounting.hold h ON h.credit_id=c.id
		WHERE b.available_minor=$1 AND h.kind='refund_verify' AND h.state='active' AND h.revision=1`, grant).Scan(&id, &ref)
	if err != nil {
		t.Fatal(err)
	}
	if got := reserveAssessment(t, f, id, reservationPurpose, grant); got.Refusal != "refund_hold_active" || got.ID != 0 {
		t.Fatalf("refund reservation on %s = %+v", ref, got)
	}
	checkRefundRelease(t, f, ref)
	payload[handoffReferenceField] = "REDELIVERY"
	f.post(t, payload)
	if got := reserveAssessment(t, f, id, reservationPurpose, grant); got.State != reservationActive {
		t.Fatalf("refund reservation after release = %+v", got)
	}
	payload[handoffReferenceField] = "CHANGED-FLAG"
	payload[refundFlag] = false
	if _, err := f.apply(t, payload); !errors.Is(err, ErrBusinessReferenceConflict) {
		t.Fatalf("changed verification flag = %v", err)
	}
}

func noApplied(context.Context, pgx.Tx, time.Time, InstructionApplied) error { return nil }

func checkRefundRelease(t *testing.T, f assessmentFixture, ref string) {
	t.Helper()
	ctx := t.Context()
	var applied []InstructionApplied
	holds := Holds{Store: f.store, Pack: f.Pack, Clock: f.Clock,
		PublishApplied: func(_ context.Context, _ pgx.Tx, _ time.Time, r InstructionApplied) error {
			applied = append(applied, r)
			return nil
		}}
	if err := (Holds{}).ReleaseRefund(ctx, "release", ref); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("unconfigured release = %v", err)
	}
	if err := (Holds{Store: f.store, Pack: f.Pack, Clock: f.Clock}).ReleaseRefund(ctx, "release", ref); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("release without publisher = %v", err)
	}
	if err := holds.ReleaseRefund(ctx, "", ref); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("missing event id = %v", err)
	}
	if _, err := holds.Lift(ctx, HoldLift{Source: handoffSource, Reference: ref}); !errors.Is(err, ErrSourceNotAuthorised) {
		t.Fatalf("generic lift = %v", err)
	}
	if err := holds.ReleaseRefund(ctx, "unknown", "CR-UNKNOWN"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("unknown credit = %v", err)
	}
	if err := holds.ReleaseRefund(ctx, "release", ref); err != nil {
		t.Fatal(err)
	}
	holds.Clock = clock.NewFixedClock(f.Clock.Now().Add(time.Hour))
	if err := holds.ReleaseRefund(ctx, "retry", ref); err != nil {
		t.Fatal(err)
	}
	if len(applied) != 1 || applied[0].Message != "refund_hold_released" ||
		applied[0].Reference != ref || applied[0].Subject != ref ||
		applied[0].Schema() != domain.VersionOne(SchemaInstructionApplied) {
		t.Fatalf("applied = %+v", applied)
	}
	var ok bool
	err := f.store.QueryRow(ctx, `SELECT h.state='lifted' AND h.revision=2 AND h.effective_to=$2
		AND NOT EXISTS (SELECT FROM credit_reservation)
		AND EXISTS (SELECT FROM core.audit_record WHERE reason='refund_hold_active' AND request_id='CLAIM')
		AND (SELECT count(*) FROM core.history_record WHERE target_kind='hold' AND target=$1)=2
		AND EXISTS (SELECT FROM core.history_record WHERE target=$1 AND action='hold_lifted'
			AND actor=$3 AND correlation_reference='release')
		AND NOT EXISTS (SELECT FROM recalculation WHERE cause IN ('hold_placed','hold_lifted'))
		FROM accounting.hold h WHERE h.hold_reference=$1`, ref, f.Clock.Now(), testPayments).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("release state and history = %v, %v", ok, err)
	}
}

func TestRefundVerificationAllowsAllocationToOwnDebt(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	debt := f.Handoff("DEBT", 10_000_00)
	debt[refundFlag] = true
	f.post(t, debt)
	payload := f.Handoff("HELD", -60_000_00)
	payload[refundFlag] = true
	payload["period_start"], payload["period_end"] = "2026-02-01", "2026-03-01"
	f.post(t, payload)
	var id int64
	var ok bool
	err := f.store.QueryRow(t.Context(), `SELECT b.credit_id, b.spent_minor=1000000 AND b.available_minor=5000000
		AND EXISTS (SELECT FROM accounting.hold WHERE kind='refund_verify' AND state='active')
		FROM credit_balance b`).Scan(&id, &ok)
	if err != nil || !ok {
		t.Fatalf("allocation from held credit = %v, %v", ok, err)
	}
	if got := reserveAssessment(t, f, id, reallocationKind, 100); got.State != reservationActive {
		t.Fatalf("non-refund reservation = %+v", got)
	}
	f.post(t, f.Handoff("FREE", -100))
	var other int64
	if err := f.store.QueryRow(t.Context(), "SELECT id FROM credit WHERE id<>$1", id).Scan(&other); err != nil {
		t.Fatal(err)
	}
	if got := reserveAssessment(t, f, other, reservationPurpose, 100); got.State != reservationActive {
		t.Fatalf("refund on another credit = %+v", got)
	}
}
