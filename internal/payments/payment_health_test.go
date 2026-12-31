package payments

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

const (
	healthTestNow       = "2026-12-15T12:00:00Z"
	healthTestReference = "req-health"
	healthTestSource    = "urn:civiclevy:payments"
	healthTestMessage   = "refund_cancelled"
)

type healthBacklogLine struct {
	lineID   int64
	loadedAt time.Time
}

type healthBacklogFake struct {
	lines map[string]healthBacklogLine
	seen  map[string]int64
	err   error
}

func (f *healthBacklogFake) OldestLoadedLineAfter(_ context.Context,
	account string, after int64,
) (time.Time, bool, error) {
	if f.seen == nil {
		f.seen = make(map[string]int64)
	}
	f.seen[account] = after
	if f.err != nil {
		return time.Time{}, false, f.err
	}
	line, ok := f.lines[account]
	if !ok || line.lineID <= after {
		return time.Time{}, false, nil
	}
	return line.loadedAt, true, nil
}

type healthFixture struct {
	store *Store
	pack  *countrypack.Pack
	clock clock.Clock
	lines *healthBacklogFake
	http  http.Handler
}

func newHealthFixture(t *testing.T, lines *healthBacklogFake) healthFixture {
	t.Helper()
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	st := openHistoryStore(t)
	c := clock.NewFixedClock(now)
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	if lines == nil {
		lines = &healthBacklogFake{}
	}
	return healthFixture{
		store: st, pack: pack, clock: c, lines: lines,
		http: NewPaymentHealthHandler(st, pack, c, lines),
	}
}

func healthActor(role auth.Role) auth.Principal {
	return auth.Principal{ID: "health-reader", Roles: []auth.Role{role}, Office: "A"}
}

func healthRequest(ctx context.Context, t *testing.T, handler http.Handler,
	method, target string, role auth.Role, status int,
) *httptest.ResponseRecorder {
	t.Helper()
	ctx = api.WithRequestID(ctx, healthTestReference)
	if role != "" {
		ctx = auth.WithPrincipal(ctx, healthActor(role))
	}
	req := httptest.NewRequestWithContext(ctx, method, target, nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != status {
		t.Fatalf("%s %s = %d %s, want %d", method, target, rec.Code, rec.Body, status)
	}
	if status >= 400 && rec.Header().Get("Content-Type") != api.ProblemMediaType {
		t.Fatalf("%s %s problem content type = %q", method, target, rec.Header().Get("Content-Type"))
	}
	return rec
}

func decodePaymentHealth(t *testing.T, rec *httptest.ResponseRecorder) PaymentHealth {
	t.Helper()
	if rec.Header().Get("Cache-Control") != "no-store" ||
		!strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("health headers = Cache-Control %q Content-Type %q",
			rec.Header().Get("Cache-Control"), rec.Header().Get("Content-Type"))
	}
	var health PaymentHealth
	if err := json.Unmarshal(rec.Body.Bytes(), &health); err != nil {
		t.Fatalf("decode health: %v; body=%s", err, rec.Body)
	}
	return health
}

func TestPaymentHealthCountsRefusedReferenceLookupsByReason(t *testing.T) {
	t.Parallel()
	f := newHealthFixture(t, nil)
	now := f.clock.Now().UTC()
	f.pack.PublicLookup.PerClientPerMinute = 4
	f.pack.PublicLookup.OverallPerMinute = 10
	referenceHandler := NewPaymentReferenceHandler(f.store, f.pack, f.clock,
		&paymentReferenceTestRegistry{})
	expired := paymentReferenceFor(t, f.pack, 70)
	closed := paymentReferenceFor(t, f.pack, 71)
	unknown := paymentReferenceFor(t, f.pack, 72)
	insertPaymentReferenceOrder(t, f.store, storedPaymentOrder{
		Reference: expired, Kind: PaymentOrderKindLiability, State: PaymentOrderStateIssued,
		Currency: f.pack.Currency, AmountMinor: prefAmountMinor, DueDate: prefDueDate,
		CreatedAt: now, UpdatedAt: now, ValidFrom: "2026-12-01", ValidUntil: "2026-12-14",
	})
	insertPaymentReferenceOrder(t, f.store, storedPaymentOrder{
		Reference: closed, Kind: PaymentOrderKindLiability, State: PaymentOrderStatePaid,
		Currency: f.pack.Currency, AmountMinor: prefAmountMinor, DueDate: prefDueDate,
		CreatedAt: now, UpdatedAt: now,
	})
	lookupPaths := []string{
		paymentReferenceURLPrefix + wrongCheckDigit(expired),
		paymentReferenceURLPrefix + expired,
		paymentReferenceURLPrefix + closed,
		paymentReferenceURLPrefix + unknown,
		paymentReferenceURLPrefix + unknown,
	}
	wantStatuses := []int{
		http.StatusUnprocessableEntity, http.StatusConflict, http.StatusConflict,
		http.StatusNotFound, http.StatusTooManyRequests,
	}
	for i, path := range lookupPaths {
		rec := paymentReferenceRequest(t, referenceHandler, http.MethodGet, path)
		if rec.Code != wantStatuses[i] {
			t.Fatalf("lookup %d = %d %s, want %d", i, rec.Code, rec.Body, wantStatuses[i])
		}
	}
	oldWriter := audit.NewWriter(clock.NewFixedClock(now.Add(-2 * time.Hour)))
	if err := oldWriter.RecordReadDenied(t.Context(), f.store, audit.Event{
		Actor: paymentReferenceAnonymousActor, Office: paymentReferencePublicOffice,
		Channel: audit.ChannelNone, Purpose: paymentReferenceLookupPurpose,
		Target: paymentReferenceLookupTargetKind, TargetKind: paymentReferenceLookupTargetKind,
		Reason: reasonPaymentReferenceInvalid,
	}); err != nil {
		t.Fatal(err)
	}
	rec := healthRequest(t.Context(), t, f.http, http.MethodGet, PaymentHealthPath,
		RolePaymentsOfficer, http.StatusOK)
	health := decodePaymentHealth(t, rec)
	want := map[string]int64{
		reasonPaymentReferenceInvalid:                1,
		string(domain.CodeNotFound):                  1,
		string(domain.ReasonPaymentReferenceExpired): 1,
		string(domain.ReasonOrderClosed):             1,
		paymentReferenceReasonLimited:                1,
	}
	if len(health.ReferenceLookupsRefusedLastHour) != len(want) {
		t.Fatalf("refused lookups = %+v, want %+v", health.ReferenceLookupsRefusedLastHour, want)
	}
	for reason, count := range want {
		if health.ReferenceLookupsRefusedLastHour[reason] != count {
			t.Errorf("refused lookup %s = %d, want %d", reason,
				health.ReferenceLookupsRefusedLastHour[reason], count)
		}
	}
}

func TestPaymentHealthReportsOldestUnprocessedBankLineLag(t *testing.T) {
	t.Parallel()
	f := newHealthFixture(t, &healthBacklogFake{})
	now := f.clock.Now().UTC()
	account := f.pack.Accounting.BankAccounts[0].Code
	insertHealthProcessedBankLine(t, f.store, account, 7)
	f.lines.lines = map[string]healthBacklogLine{
		account: {lineID: 8, loadedAt: now.Add(-time.Hour)},
	}
	rec := healthRequest(t.Context(), t, f.http, http.MethodGet, PaymentHealthPath,
		RolePaymentsOfficer, http.StatusOK)
	health := decodePaymentHealth(t, rec)
	if health.OldestUnprocessedBankLineAgeSeconds != 3600 {
		t.Fatalf("bank line lag = %d, want 3600", health.OldestUnprocessedBankLineAgeSeconds)
	}
	if f.lines.seen[account] != 7 {
		t.Fatalf("processed cursor for %s = %d, want 7", account, f.lines.seen[account])
	}
	f.lines.err = errors.New("bank backlog unavailable")
	healthRequest(t.Context(), t, f.http, http.MethodGet, PaymentHealthPath,
		RolePaymentsOfficer, http.StatusInternalServerError)
}

func insertHealthProcessedBankLine(t *testing.T, st *Store, account string, ledgerLineID int64) {
	t.Helper()
	var runID int64
	err := st.QueryRow(t.Context(), `INSERT INTO payments.job_run
		(kind, cutoff, state, processed, failed, checkpoint, started_at, finished_at)
		VALUES ('bank_line_matching', $1, 'finished', 1, 0, '7', $1, $1)
		RETURNING id`, time.Date(2026, 12, 15, 11, 0, 0, 0, time.UTC)).Scan(&runID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.Exec(t.Context(), `INSERT INTO payments.bank_line
		(bank_account, ledger_line_id, entry_reference, value_on, amount_minor, outcome,
		 payment_reference, pack_version, job_run_id, recorded_at, report_kind,
		 reference_text, creditor_reference)
		VALUES ($1, $2, 'HEALTH-ENTRY', '2026-12-15'::date, -100, 'ignored',
		 NULL, 'example-2026-01', $3, $4, 'statement', '', '')`,
		account, ledgerLineID, runID, time.Date(2026, 12, 15, 11, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
}

func TestPaymentHealthCountsUndeliveredOutboxAndUnansweredInstructions(t *testing.T) {
	t.Parallel()
	f := newHealthFixture(t, nil)
	now := f.clock.Now().UTC()
	first := insertHealthInstruction(t, f.store, "HEALTH-I-1", InstructionStateSent, now.Add(-time.Hour))
	insertHealthInstruction(t, f.store, "HEALTH-I-2", InstructionStateSent, now.Add(-2*time.Hour))
	insertHealthInstruction(t, f.store, "HEALTH-I-3", InstructionStateSent, now.Add(-40*24*time.Hour))
	if first.ID == 0 {
		t.Fatal("inserted instruction has no id")
	}
	eventOne := insertHealthOutbox(t, f.store, "health-event-1")
	eventTwo := insertHealthOutbox(t, f.store, "health-event-2")
	eventThree := insertHealthOutbox(t, f.store, "health-event-3")
	insertHealthOutbox(t, f.store, "health-event-4")
	insertHealthDelivery(t, f.store, eventOne, "destination-a", "pending", now)
	insertHealthDelivery(t, f.store, eventOne, "destination-b", "dead_lettered", now)
	insertHealthDelivery(t, f.store, eventTwo, "destination-a", "claimed", now)
	insertHealthDelivery(t, f.store, eventThree, "destination-a", "acknowledged", now)
	rec := healthRequest(t.Context(), t, f.http, http.MethodGet, PaymentHealthPath,
		RolePaymentsOfficer, http.StatusOK)
	health := decodePaymentHealth(t, rec)
	if health.UndeliveredOutboxMessages != 3 {
		t.Fatalf("undelivered outbox messages = %d, want 3", health.UndeliveredOutboxMessages)
	}
	if health.UnansweredInstructions != 3 {
		t.Fatalf("unanswered instructions = %d, want 3", health.UnansweredInstructions)
	}
}

func insertHealthInstruction(t *testing.T, st *Store, reference, state string,
	sentAt time.Time,
) Instruction {
	t.Helper()
	var answeredAt, refusedAt, reason any
	if state == InstructionStateAnswered {
		answeredAt = sentAt.Add(time.Minute)
	}
	if state == InstructionStateRefused {
		refusedAt = sentAt.Add(time.Minute)
		reason = "journal_lock_active"
	}
	var row instructionRecord
	err := st.QueryRow(t.Context(), `INSERT INTO payments.instruction
		(source, message, reference, content_sha256, state, sent_at, answered_at, refused_at, reason, revision)
		VALUES ($1, $2, $3, repeat('a', 64), $4, $5, $6, $7, $8, 1)
		RETURNING `+instructionColumns,
		healthTestSource, healthTestMessage, reference, state, sentAt, answeredAt, refusedAt, reason,
	).Scan(&row.ID, &row.Source, &row.Message, &row.Reference, &row.ContentSHA256,
		&row.State, &row.SentAt, &row.AnsweredAt, &row.RefusedAt, &row.Reason,
		&row.AlertedAt, &row.AlertRunID, &row.Parked, &row.Revision)
	if err != nil {
		t.Fatal(err)
	}
	return row.view()
}

func insertHealthOutbox(t *testing.T, st *Store, eventID string) int64 {
	t.Helper()
	var id int64
	err := st.QueryRow(t.Context(), `INSERT INTO payments.outbox
		(event_id, specversion, event_type, source, subject, revision, sequence,
		 event_time, data, envelope)
		VALUES ($1, '1.0', 'io.civiclevy.payments.refund_cancelled', $2, $1, 0,
		 nextval('payments.outbox_sequence_seq'), $3, '{}'::jsonb, '{}'::jsonb)
		RETURNING id`, eventID, healthTestSource,
		time.Date(2026, 12, 15, 11, 0, 0, 0, time.UTC)).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func insertHealthDelivery(t *testing.T, st *Store, outboxID int64,
	destination, state string, now time.Time,
) {
	t.Helper()
	var eventID, subject string
	var sequence int
	err := st.QueryRow(t.Context(), `SELECT event_id, subject, sequence
		FROM payments.outbox WHERE id=$1`, outboxID).Scan(&eventID, &subject, &sequence)
	if err != nil {
		t.Fatal(err)
	}
	var nextAttempt, leaseExpires, acknowledged, deadLettered any
	attempts := 0
	leaseOwner, leaseToken := "", ""
	switch state {
	case "pending":
		nextAttempt = now
	case "claimed":
		attempts = 1
		leaseOwner, leaseToken, leaseExpires = "worker", "token", now.Add(time.Minute)
	case "acknowledged":
		attempts = 1
		acknowledged = now
	case "dead_lettered":
		attempts = 1
		deadLettered = now
	default:
		t.Fatalf("unknown delivery state %q", state)
	}
	_, err = st.Exec(t.Context(), `INSERT INTO payments.event_delivery
		(destination, event_id, subject, revision, sequence, outbox_id, state,
		 attempts, next_attempt_at, lease_owner, lease_token, lease_expires_at,
		 last_error, acknowledged_at, dead_lettered_at, created_at, updated_at)
		VALUES ($1, $2, $3, 0, $4, $5, $6, $7, $8, $9, $10, $11, '', $12, $13, $14, $14)`,
		destination, eventID, subject, sequence, outboxID, state, attempts,
		nextAttempt, leaseOwner, leaseToken, leaseExpires, acknowledged, deadLettered, now)
	if err != nil {
		t.Fatal(err)
	}
}

func TestPaymentHealthReportsInstructionRejectionShare(t *testing.T) {
	t.Parallel()
	f := newHealthFixture(t, nil)
	now := f.clock.Now().UTC()
	insertHealthInstruction(t, f.store, "HEALTH-R-1", InstructionStateRefused, now.Add(-time.Hour))
	insertHealthInstruction(t, f.store, "HEALTH-R-2", InstructionStateAnswered, now.Add(-2*time.Hour))
	insertHealthInstruction(t, f.store, "HEALTH-R-3", InstructionStateAnswered, now.Add(-3*time.Hour))
	insertHealthInstruction(t, f.store, "HEALTH-R-4", InstructionStateAnswered, now.Add(-4*time.Hour))
	insertHealthInstruction(t, f.store, "HEALTH-R-OLD", InstructionStateRefused, now.Add(-40*24*time.Hour))
	rec := healthRequest(t.Context(), t, f.http, http.MethodGet, PaymentHealthPath,
		RolePaymentsOfficer, http.StatusOK)
	health := decodePaymentHealth(t, rec)
	if health.PayoutInstructionRejectionShare != "0.25" {
		t.Fatalf("rejection share = %q, want 0.25", health.PayoutInstructionRejectionShare)
	}
}

func TestPaymentHealthLogsChangesBetweenReads(t *testing.T) {
	t.Parallel()
	f := newHealthFixture(t, &healthBacklogFake{})
	var output bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&output, nil))
	ctx := api.WithLogger(t.Context(), logger)
	svc := NewPaymentHealthService(PaymentHealthDeps{
		Store: f.store, Pack: f.pack, Clock: f.clock, Lines: f.lines,
	})
	actor := healthActor(RolePaymentsOfficer)
	if _, err := svc.Read(ctx, actor, healthTestReference); err != nil {
		t.Fatal(err)
	}
	if output.Len() != 0 {
		t.Fatalf("first health read logged %s", output.String())
	}
	now := f.clock.Now().UTC()
	writer := audit.NewWriter(f.clock)
	if err := writer.RecordReadDenied(ctx, f.store, audit.Event{
		Actor: paymentReferenceAnonymousActor, Office: paymentReferencePublicOffice,
		Channel: audit.ChannelNone, Purpose: paymentReferenceLookupPurpose,
		Target: paymentReferenceLookupTargetKind, TargetKind: paymentReferenceLookupTargetKind,
		Reason: reasonPaymentReferenceInvalid,
	}); err != nil {
		t.Fatal(err)
	}
	account := f.pack.Accounting.BankAccounts[0].Code
	f.lines.lines = map[string]healthBacklogLine{
		account: {lineID: 1, loadedAt: now.Add(-30 * time.Second)},
	}
	insertHealthInstruction(t, f.store, "HEALTH-L-1", InstructionStateSent, now.Add(-time.Minute))
	eventID := insertHealthOutbox(t, f.store, "health-log-event")
	insertHealthDelivery(t, f.store, eventID, "destination-a", "pending", now)
	if _, err := svc.Read(ctx, actor, healthTestReference); err != nil {
		t.Fatal(err)
	}
	lines := nonEmptyLines(output.String())
	if len(lines) != 5 {
		t.Fatalf("changed health read logged %d lines: %s", len(lines), output.String())
	}
	output.Reset()
	if _, err := svc.Read(ctx, actor, healthTestReference); err != nil {
		t.Fatal(err)
	}
	if output.Len() != 0 {
		t.Fatalf("unchanged health read logged %s", output.String())
	}
}

func TestPaymentHealthRejectsUnauthorizedAndMissingDependencies(t *testing.T) {
	t.Parallel()
	f := newHealthFixture(t, nil)
	healthRequest(t.Context(), t, f.http, http.MethodGet, PaymentHealthPath, "", http.StatusUnauthorized)
	forbidden := healthRequest(t.Context(), t, f.http, http.MethodGet, PaymentHealthPath,
		auth.RoleApplicant, http.StatusForbidden)
	if !strings.Contains(forbidden.Body.String(), string(domain.ReasonRoleMissing)) {
		t.Fatalf("forbidden body = %s", forbidden.Body.String())
	}
	post := healthRequest(t.Context(), t, f.http, http.MethodPost, PaymentHealthPath,
		RolePaymentsOfficer, http.StatusMethodNotAllowed)
	if post.Header().Get("Allow") != http.MethodGet {
		t.Fatalf("Allow = %q", post.Header().Get("Allow"))
	}
	healthRequest(t.Context(), t, f.http, http.MethodGet, "/unrelated", RolePaymentsOfficer,
		http.StatusNotFound)
	unavailable := NewPaymentHealthHandler(nil, f.pack, f.clock, f.lines)
	healthRequest(t.Context(), t, unavailable, http.MethodGet, PaymentHealthPath,
		RolePaymentsOfficer, http.StatusServiceUnavailable)
	var denied, success int
	err := f.store.QueryRow(t.Context(), `SELECT
		count(*) FILTER (WHERE outcome='denied'),
		count(*) FILTER (WHERE outcome='success')
		FROM core.audit_record WHERE target_kind=$1`,
		paymentHealthTargetKind).Scan(&denied, &success)
	if err != nil || denied != 1 || success != 0 {
		t.Fatalf("health audit denied=%d success=%d err=%v", denied, success, err)
	}
}
