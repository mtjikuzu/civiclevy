package payments

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/payments/risk"
)

const enrichmentTestNowUnix = 1798632000

func enrichmentTestNow() time.Time {
	return time.Unix(enrichmentTestNowUnix, 0).UTC()
}

func TestNormalizeEnrichmentAnswer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		raw  string
		want string
	}{
		{"match", EnrichmentAnswerMatch},
		{" Mismatch ", EnrichmentAnswerMismatch},
		{EnrichmentAnswerMismatch, EnrichmentAnswerMismatch},
	} {
		got, err := normalizeEnrichmentAnswer(tc.raw)
		if err != nil || got != tc.want {
			t.Fatalf("normalizeEnrichmentAnswer(%q) = %q, %v", tc.raw, got, err)
		}
	}
	for _, raw := range []string{"", " ", "approve", "unknown"} {
		if _, err := normalizeEnrichmentAnswer(raw); err == nil {
			t.Fatalf("normalizeEnrichmentAnswer(%q) succeeded", raw)
		}
	}
}

func TestEnrichmentAnswerValidationIssue(t *testing.T) {
	t.Parallel()
	_, err := normalizeEnrichmentAnswer("")
	validation, ok := errors.AsType[*payoutValidationError](err)
	if !ok || len(validation.Issues) != 1 {
		t.Fatalf("validation error = %v", err)
	}
	issue := validation.Issues[0]
	if issue.Pointer != "/answer" || issue.Reason != enrichmentReasonUnknown || issue.Detail == "" {
		t.Fatalf("issue = %+v", issue)
	}
}

func TestEnrichmentAnswerResult(t *testing.T) {
	t.Parallel()
	now := enrichmentTestNow()
	deadline := now.Add(time.Hour)
	cases := []struct {
		name   string
		before storedEnrichmentRequest
		answer string
		now    time.Time
		apply  bool
		closed bool
	}{
		{"sent before deadline", storedEnrichmentRequest{State: EnrichmentStateSent, DeadlineAt: deadline},
			EnrichmentAnswerMismatch, now, true, false},
		{"sent on deadline", storedEnrichmentRequest{State: EnrichmentStateSent, DeadlineAt: deadline},
			EnrichmentAnswerMatch, deadline, false, true},
		{"answered same answer", storedEnrichmentRequest{State: EnrichmentStateAnswered, Answer: EnrichmentAnswerMatch,
			DeadlineAt: deadline}, EnrichmentAnswerMatch, now, false, false},
		{"answered other answer", storedEnrichmentRequest{State: EnrichmentStateAnswered, Answer: EnrichmentAnswerMatch,
			DeadlineAt: deadline}, EnrichmentAnswerMismatch, now, false, true},
		{"expired", storedEnrichmentRequest{State: EnrichmentStateExpired, DeadlineAt: deadline},
			EnrichmentAnswerMatch, now, false, true},
		{"unknown state", storedEnrichmentRequest{State: "other", DeadlineAt: deadline},
			EnrichmentAnswerMatch, now, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			apply, err := enrichmentAnswerResult(tc.before, tc.answer, tc.now)
			if apply != tc.apply {
				t.Fatalf("apply = %t, want %t (%v)", apply, tc.apply, err)
			}
			if tc.closed {
				if conflictReason(err) != domain.ReasonInvalidState {
					t.Fatalf("conflict = %v, want invalid_state", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestEnrichmentLane(t *testing.T) {
	t.Parallel()
	cases := []struct {
		answer, timeoutAction, want string
	}{
		{EnrichmentAnswerMatch, "", risk.LaneGreen},
		{EnrichmentAnswerMismatch, "", risk.LaneAmber},
		{"", EnrichmentTimeoutRelease, risk.LaneGreen},
		{"", EnrichmentTimeoutHold, risk.LaneAmber},
		{"", "", risk.LaneAmber},
	}
	for _, tc := range cases {
		if got := enrichmentLane(tc.answer, tc.timeoutAction); got != tc.want {
			t.Errorf("enrichmentLane(%q, %q) = %q, want %q",
				tc.answer, tc.timeoutAction, got, tc.want)
		}
	}
}

func TestLocalEnrichmentRecordsChecksAndFailure(t *testing.T) {
	t.Parallel()
	local := NewLocalEnrichment()
	check := EnrichmentCheck{Reference: "ENR-1", ClaimReference: "RFC-1", TaxType: "vat", Amount: "10.00"}
	if err := local.Send(t.Context(), check); err != nil {
		t.Fatal(err)
	}
	sent := local.Sent()
	if len(sent) != 1 || sent[0] != check {
		t.Fatalf("sent = %+v, want %+v", sent, check)
	}
	sent[0].Reference = "changed"
	if local.Sent()[0].Reference != "ENR-1" {
		t.Fatal("Sent returned the provider's stored slice")
	}
	boom := errors.New("provider down")
	local.SetFailure(boom)
	if err := local.Send(t.Context(), check); !errors.Is(err, boom) || len(local.Sent()) != 2 {
		t.Fatalf("failing send = %v, calls = %d", err, len(local.Sent()))
	}
	local.SetFailure(nil)
	if err := local.Send(t.Context(), check); err != nil || len(local.Sent()) != 3 {
		t.Fatalf("recovered send = %v, calls = %d", err, len(local.Sent()))
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := local.Send(canceled, check); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled send = %v", err)
	}
	var missing *LocalEnrichment
	if err := missing.Send(t.Context(), check); err == nil {
		t.Fatal("nil provider send succeeded")
	}
	missing.SetFailure(boom)
	if missing.Sent() != nil {
		t.Fatal("nil provider recorded checks")
	}
}

func TestEnrichmentRequestViewAndMetadata(t *testing.T) {
	t.Parallel()
	now := enrichmentTestNow()
	stored := storedEnrichmentRequest{
		ID: 7, Reference: "ENR-1", ClaimReference: "RFC-1", TaxType: "vat",
		State: EnrichmentStateAnswered, Answer: EnrichmentAnswerMismatch,
		TimeoutAction: EnrichmentTimeoutHold, RequestedAt: now,
		DeadlineAt: now.Add(time.Hour), ResolvedAt: &now, Revision: 2,
	}
	view := stored.view()
	if view.Reference != "ENR-1" || view.ClaimReference != "RFC-1" ||
		view.Answer != EnrichmentAnswerMismatch || view.ResolvedAt == nil ||
		!view.ResolvedAt.Equal(now) || view.Revision != 2 {
		t.Fatalf("view = %+v", view)
	}
	stored.ResolvedAt = nil
	if stored.view().ResolvedAt != nil {
		t.Fatal("unresolved request reported resolved_at")
	}
	fields, metadata := enrichmentRiskMetadata(enrichmentOutcome{
		reference: "ENR-1", answer: EnrichmentAnswerMismatch,
	})
	if len(fields) != 2 || metadata[enrichmentReferenceField] != "ENR-1" ||
		metadata[enrichmentAnswerField] != EnrichmentAnswerMismatch {
		t.Fatalf("answer metadata = %v, %v", fields, metadata)
	}
	fields, metadata = enrichmentRiskMetadata(enrichmentOutcome{
		reference: "ENR-1", timeoutAction: EnrichmentTimeoutHold,
	})
	if len(fields) != 2 || metadata[enrichmentTimeoutField] != EnrichmentTimeoutHold {
		t.Fatalf("timeout metadata = %v, %v", fields, metadata)
	}
}

func configuredEnrichmentTestPack() *countrypack.Pack {
	return &countrypack.Pack{Payments: countrypack.PaymentsPolicy{
		Refunds: countrypack.RefundsPolicy{Enrichment: countrypack.EnrichmentPolicy{
			TaxTypes: []string{"vat"}, AnswerHours: 1, OnTimeout: countrypack.EnrichmentTimeoutHold,
		}},
	}}
}

func TestEnrichmentServiceGuardsAndUnavailableDependencies(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	now := enrichmentTestNow()
	configured := configuredEnrichmentTestPack()
	if err := (refundClaims{}).enrichmentReady(); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("enrichmentReady = %v, want unavailable", err)
	}
	applicant := auth.Principal{ID: "applicant", Roles: []auth.Role{auth.RoleApplicant}}
	if err := (refundClaims{}).requireEnrichmentService(applicant); err == nil {
		t.Fatal("applicant passed the enrichment service check")
	}
	if err := (refundClaims{}).requireEnrichmentService(enrichmentServiceActor()); err != nil {
		t.Fatalf("service actor refused: %v", err)
	}
	claim := RefundClaim{Reference: "RFC-1", TaxType: "vat"}
	if err := (refundClaims{}).startEnrichment(ctx, nil, claim, "", now); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("missing pack startEnrichment = %v, want unavailable", err)
	}
	if err := (refundClaims{pack: configured}).startEnrichment(ctx, nil, claim, "", now); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("missing provider startEnrichment = %v, want unavailable", err)
	}
	if err := (refundClaims{pack: configured, enrichment: NewLocalEnrichment()}).startEnrichment(
		ctx, nil, claim, "", now); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("missing writer startEnrichment = %v, want unavailable", err)
	}
	if err := (refundClaims{}).writeEnrichmentHistory(ctx, nil, enrichmentHistoryChange{}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("history without writer = %v, want unavailable", err)
	}
	if _, err := (refundClaims{}).expireEnrichment(ctx, nil, JobRun{}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("expire without pack = %v, want unavailable", err)
	}
	if _, err := (refundClaims{}).answerEnrichment(ctx, enrichmentServiceActor(), "ENR-1",
		EnrichmentAnswerRequest{Answer: EnrichmentAnswerMatch}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("answer without dependencies = %v, want unavailable", err)
	}
}

type enrichmentErrorRow struct{ err error }

func (r enrichmentErrorRow) Scan(...any) error { return r.err }

type enrichmentScoreRow struct{ lane string }

func (r enrichmentScoreRow) Scan(dest ...any) error {
	*dest[0].(*string) = "RFC-1"
	*dest[1].(*int) = 20
	*dest[2].(*string) = r.lane
	*dest[3].(*[]byte) = []byte("[]")
	*dest[4].(*string) = "2026-12-15"
	*dest[5].(*string) = "EXAMPLE-1"
	return nil
}

type enrichmentFakeTx struct {
	pgx.Tx
	row     pgx.Row
	tag     pgconn.CommandTag
	execErr error
}

func (t enrichmentFakeTx) QueryRow(context.Context, string, ...any) pgx.Row { return t.row }

func (t enrichmentFakeTx) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return t.tag, t.execErr
}

func TestEnrichmentStoreErrorBranches(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	now := enrichmentTestNow()
	boom := errors.New("boom")
	if _, err := scanEnrichmentRequest(enrichmentErrorRow{boom}); !errors.Is(err, boom) {
		t.Fatalf("scan error = %v", err)
	}
	if _, err := insertEnrichmentRequest(ctx, enrichmentFakeTx{row: enrichmentErrorRow{boom}},
		storedEnrichmentRequest{}); !errors.Is(err, boom) {
		t.Fatalf("insert error = %v", err)
	}
	if err := updateEnrichmentRequest(ctx, enrichmentFakeTx{},
		storedEnrichmentRequest{Reference: "ENR-1", Revision: 1}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("update conflict = %v", err)
	}
	if _, found, err := lockNextDueEnrichment(ctx, enrichmentFakeTx{row: enrichmentErrorRow{boom}},
		now, 0); !errors.Is(err, boom) || found {
		t.Fatalf("lock next error = %t, %v", found, err)
	}
	if err := updateRefundRiskLane(ctx, enrichmentFakeTx{}, "RFC-1", risk.LaneAmber); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing risk score update = %v", err)
	}
}

func TestEnrichmentServiceErrorBranches(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	now := enrichmentTestNow()
	boom := errors.New("boom")
	writer := audit.NewWriter(clock.NewFixedClock(now))
	if err := (refundClaims{}).refuseEnrichment(ctx, auth.Principal{}, "ENR-1", boom); !errors.Is(err, boom) {
		t.Fatalf("refuse enrichment = %v", err)
	}
	ready := refundClaims{db: &Store{}, pack: &countrypack.Pack{},
		clock: clock.NewFixedClock(now), writer: writer}
	applicant := auth.Principal{ID: "applicant", Roles: []auth.Role{auth.RoleApplicant}}
	if _, err := ready.answerEnrichment(ctx, applicant, "ENR-1",
		EnrichmentAnswerRequest{Answer: EnrichmentAnswerMatch}); err == nil {
		t.Fatal("applicant reached enrichment lookup")
	}
	claims := refundClaims{pack: configuredEnrichmentTestPack(), writer: writer, enrichment: NewLocalEnrichment()}
	if err := claims.startEnrichment(ctx, enrichmentFakeTx{row: enrichmentErrorRow{boom}},
		RefundClaim{Reference: "RFC-1", TaxType: "vat"}, "", now); !errors.Is(err, boom) {
		t.Fatalf("insert failure startEnrichment = %v", err)
	}
	if _, err := (refundClaims{pack: &countrypack.Pack{}}).expireEnrichment(ctx, nil,
		JobRun{Checkpoint: "bad"}); err == nil {
		t.Fatal("bad enrichment checkpoint succeeded")
	}
	if err := (refundClaims{}).applyEnrichmentToClaim(ctx, enrichmentFakeTx{row: enrichmentErrorRow{boom}},
		storedEnrichmentRequest{ClaimReference: "RFC-1"}, "", now, enrichmentOutcome{}); !errors.Is(err, boom) {
		t.Fatalf("claim lock failure = %v", err)
	}
	if err := (refundClaims{}).applyEnrichmentLane(ctx, enrichmentFakeTx{row: enrichmentErrorRow{boom}},
		RefundClaim{Reference: "RFC-1"}, risk.LaneGreen, "", now, enrichmentOutcome{}); !errors.Is(err, boom) {
		t.Fatalf("risk score load failure = %v", err)
	}
	scoreTx := enrichmentFakeTx{row: enrichmentScoreRow{lane: risk.LaneGreen}}
	moneyPack := &countrypack.Pack{Currency: "example", FractionalDigits: 2}
	if err := (refundClaims{pack: moneyPack}).applyEnrichmentLane(ctx, scoreTx,
		RefundClaim{Reference: "RFC-1", Amount: "10.00"}, risk.LaneAmber, "", now,
		enrichmentOutcome{}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("risk lane update failure = %v", err)
	}
	if err := (refundClaims{pack: moneyPack}).applyEnrichmentLane(ctx, scoreTx,
		RefundClaim{Reference: "RFC-1"}, risk.LaneGreen, "", now,
		enrichmentOutcome{}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("claim amount failure = %v", err)
	}
	badRisk := &countrypack.Pack{Currency: "example", FractionalDigits: 2,
		Payments: countrypack.PaymentsPolicy{Risk: countrypack.PaymentsRiskPolicy{StructuringBand: "bad"}}}
	if err := (refundClaims{pack: badRisk}).applyEnrichmentLane(ctx, scoreTx,
		RefundClaim{Reference: "RFC-1", Amount: "10.00"}, risk.LaneGreen, "", now,
		enrichmentOutcome{}); err == nil {
		t.Fatal("invalid risk pack succeeded")
	}
	if err := (refundClaims{}).expireEnrichmentRequest(ctx, enrichmentFakeTx{execErr: boom},
		storedEnrichmentRequest{Reference: "ENR-1", Revision: 1}, JobRun{ID: 1}, now); !errors.Is(err, boom) {
		t.Fatalf("expire update failure = %v", err)
	}
	if err := (refundClaims{}).expireEnrichmentRequest(ctx,
		enrichmentFakeTx{tag: pgconn.NewCommandTag("UPDATE 1")},
		storedEnrichmentRequest{Reference: "ENR-1", Revision: 1}, JobRun{ID: 1}, now); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("expire history failure = %v", err)
	}
}

func TestEnrichmentCheckpoint(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		raw  string
		want int64
	}{
		{"", 0}, {"0", 0}, {"12", 12},
	} {
		got, err := enrichmentCheckpoint(tc.raw)
		if err != nil || got != tc.want {
			t.Fatalf("enrichmentCheckpoint(%q) = %d, %v", tc.raw, got, err)
		}
	}
	for _, raw := range []string{"-1", "abc", " 1", "1.5"} {
		if _, err := enrichmentCheckpoint(raw); err == nil {
			t.Fatalf("enrichmentCheckpoint(%q) succeeded", raw)
		}
	}
}
