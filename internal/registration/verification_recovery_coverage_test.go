package registration

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type errDBTX struct {
	err error
}

func (d errDBTX) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, d.err
}

func (d errDBTX) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, d.err
}

func (d errDBTX) QueryRow(context.Context, string, ...any) pgx.Row {
	return failingScanner(d)
}

type rowsDBTX struct {
	rows pgx.Rows
}

func (d rowsDBTX) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}

func (d rowsDBTX) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return d.rows, nil
}

func (d rowsDBTX) QueryRow(context.Context, string, ...any) pgx.Row {
	return failingScanner{err: errors.New("unexpected QueryRow")}
}

type failingRows struct {
	remaining int
	scanErr   error
	err       error
}

func (r *failingRows) Close()                                       {}
func (r *failingRows) Err() error                                   { return r.err }
func (r *failingRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (r *failingRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r *failingRows) RawValues() [][]byte                          { return nil }
func (r *failingRows) Conn() *pgx.Conn                              { return nil }
func (r *failingRows) TypeMap() *pgtype.Map                         { return nil }

func (r *failingRows) Next() bool {
	if r.remaining <= 0 {
		return false
	}
	r.remaining--
	return true
}

func (r *failingRows) Scan(...any) error {
	if r.scanErr != nil {
		return r.scanErr
	}
	return errors.New("unexpected Scan")
}

func (r *failingRows) Values() ([]any, error) { return nil, nil }

func TestR11cStoreErrorPaths(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	boom := errors.New("boom")
	errDB := errDBTX{err: boom}
	if _, err := insertPendingCheckAttempt(ctx, errDB, pendingCheckInsert{}); err == nil {
		t.Fatal("insertPendingCheckAttempt with failing DB = nil error")
	}
	if _, _, err := loadCheckAttempt(ctx, errDB, CheckResultDelivery{}, false); err == nil {
		t.Fatal("loadCheckAttempt with failing DB = nil error")
	}
	if _, _, err := loadLatestCheckForProvider(ctx, errDB, "app", 1, civil); err == nil {
		t.Fatal("loadLatestCheckForProvider with failing DB = nil error")
	}
	if _, err := loadLatestChecks(ctx, errDB, "app", 1); err == nil {
		t.Fatal("loadLatestChecks with failing DB = nil error")
	}
	if _, err := loadDueCheckAttempts(ctx, errDB, "app", 1, fixedInstant); err == nil {
		t.Fatal("loadDueCheckAttempts with failing DB = nil error")
	}
	if _, err := loadRecordedVerificationOutcomes(ctx, errDB, "app", 1); err == nil {
		t.Fatal("loadRecordedVerificationOutcomes with failing DB = nil error")
	}
	if _, err := clearRetrySchedule(ctx, errDB, 1, fixedInstant); err == nil {
		t.Fatal("clearRetrySchedule with failing DB = nil error")
	}
	if err := clearStaleSchedule(ctx, errDB, 1, fixedInstant); err == nil {
		t.Fatal("clearStaleSchedule with failing DB = nil error")
	}

	if _, err := loadLatestChecks(ctx, rowsDBTX{rows: &failingRows{remaining: 1, scanErr: boom}}, "app", 1); err == nil {
		t.Fatal("loadLatestChecks scan error = nil")
	}
	if _, err := loadDueCheckAttempts(ctx, rowsDBTX{rows: &failingRows{remaining: 1, scanErr: boom}}, "app", 1, fixedInstant); err == nil {
		t.Fatal("loadDueCheckAttempts scan error = nil")
	}
	if _, err := loadRecordedVerificationOutcomes(ctx, rowsDBTX{rows: &failingRows{remaining: 1, scanErr: boom}}, "app", 1); err == nil {
		t.Fatal("loadRecordedVerificationOutcomes scan error = nil")
	}

	iterDB := rowsDBTX{rows: &failingRows{err: boom}}
	if _, err := loadLatestChecks(ctx, iterDB, "app", 1); err == nil {
		t.Fatal("loadLatestChecks iterate error = nil")
	}
	if _, err := loadDueCheckAttempts(ctx, iterDB, "app", 1, fixedInstant); err == nil {
		t.Fatal("loadDueCheckAttempts iterate error = nil")
	}
	if _, err := loadRecordedVerificationOutcomes(ctx, iterDB, "app", 1); err == nil {
		t.Fatal("loadRecordedVerificationOutcomes iterate error = nil")
	}
}

func TestR11cClosedStoreErrorPaths(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	_ = useMutableClock(t, s)
	s.store.Close()
	if _, err := s.svc.ProcessDueChecks(t.Context(), servicePrincipal, "closed-store"); err == nil {
		t.Fatal("ProcessDueChecks on closed store = nil error")
	}
}

func TestR11cStaleScheduledAttemptIsCleared(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	mc := useMutableClock(t, s)
	s.svc.simulations[civil] = simulation{fault: "unavailable"}
	draft := createDraft(t, s, tokenOwner, "individual", purposeFull, individualWith("000000001", "Ada", "Lovelace"))
	assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 1, ""), http.StatusOK)
	requeue := fixedInstant.Add(testRetryDelay1)
	requireDueProcessed(t, s, mc, requeue, "due-retry-1", 1)
	if _, err := s.store.Exec(t.Context(),
		`UPDATE verification_check SET next_retry = $1
		 WHERE application = $2 AND provider = 'civil' AND cycle = 1 AND attempt = 1`,
		requeue, draft.Reference); err != nil {
		t.Fatalf("requeue stale attempt: %v", err)
	}
	res, err := processDueAt(t, s, mc, requeue.Add(testRetryDelay2), "due-retry-2")
	if err != nil || res.Processed != 1 {
		t.Fatalf("stale schedule process = %+v/%v", res, err)
	}
	attempts := listProviderAttempts(t, s, draft.Reference, civil)
	if len(attempts) != 3 || attempts[2].Attempt != 3 || !attempts[2].Exhausted {
		t.Fatalf("attempt rows after stale schedule = %+v", attempts)
	}
	if attempts[0].NextRetry != nil {
		t.Fatalf("stale attempt schedule not cleared: %+v", attempts[0])
	}
	if _, err := s.store.Exec(t.Context(),
		`UPDATE verification_check SET exhausted = false, next_retry = $1
		 WHERE application = $2 AND provider = 'civil' AND cycle = 1 AND attempt = 3`,
		requeue.Add(testRetryDelay2), draft.Reference); err != nil {
		t.Fatalf("requeue exhausted attempt: %v", err)
	}
	res, err = processDueAt(t, s, mc, requeue.Add(testRetryDelay2), "due-exhausted")
	if err != nil || res.Processed != 0 {
		t.Fatalf("exhausted schedule process = %+v/%v", res, err)
	}
	exhausted := listProviderAttempts(t, s, draft.Reference, civil)[2]
	if exhausted.NextRetry != nil {
		t.Fatalf("exhausted attempt schedule not cleared: %+v", exhausted)
	}
}

func processDueAt(t *testing.T, s *testServer, mc *mutableClock, at time.Time, requestID string) (CheckProcessingResult, error) {
	t.Helper()
	mc.Set(at)
	return s.svc.ProcessDueChecks(t.Context(), servicePrincipal, requestID)
}

func TestR11cDeliveredResultProofMismatch(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	_ = useMutableClock(t, s)
	s.svc.simulations[civil] = simulation{fault: "pending"}
	draft := createDraft(t, s, tokenOwner, "individual", purposeFull, individualWith("000000001", "Ada", "Lovelace"))
	assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 1, ""), http.StatusOK)
	updated, applied, err := s.svc.DeliverCheckResult(t.Context(), servicePrincipal, "wrong-proof", CheckResultDelivery{
		Application: draft.Reference, Revision: 1, Provider: civil, Cycle: 1, Attempt: 1,
		Outcome: CheckOutcomePassed, EvidenceToken: "WRONG12345",
	})
	if err != nil || !applied || updated.Outcome != CheckOutcomeFailed || updated.Reason != "mismatch" {
		t.Fatalf("proof mismatch delivery = %+v applied=%v err=%v", updated, applied, err)
	}
	if updated.NextRetry != nil || updated.Exhausted {
		t.Fatalf("terminal mismatch scheduled retry: %+v", updated)
	}
	app := readRegistration(t, s, draft.Reference)
	if app.State != StateHeld || !hasHold(app, "civil_verification_pending") {
		t.Fatalf("after mismatch state=%s holds=%v", app.State, app.Holds)
	}
}

func TestR11cReconcileNoOpStates(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	_ = useMutableClock(t, s)
	draftState := Application{State: StateDraft}
	if err := s.svc.reconcileApplicationHolds(t.Context(), nil, &draftState, holdReconcile{}); err != nil {
		t.Fatalf("reconcile draft state = %v", err)
	}
	draft := createDraft(t, s, tokenOwner, "individual", purposeFull, individualWith("000000001", "Ada", "Lovelace"))
	assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 1, ""), http.StatusOK)
	if err := s.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		app, found, err := loadApplication(ctx, tx, draft.Reference, true)
		if err != nil || !found {
			return err
		}
		return s.svc.reconcileApplicationHolds(ctx, tx, &app,
			holdReconcile{Actor: servicePrincipal.ID, RequestID: "noop", Now: fixedInstant, Channel: channelService})
	}); err != nil {
		t.Fatalf("reconcile submitted no-hold state = %v", err)
	}
}

func TestR11cDeliveryNotFoundHelper(t *testing.T) {
	t.Parallel()
	boom := errors.New("load failed")
	if got := deliveryNotFound(boom); !errors.Is(got, boom) {
		t.Fatalf("deliveryNotFound(load error) = %v, want original", got)
	}
	if got := deliveryNotFound(nil); !errors.Is(got, domain.ErrNotFound) {
		t.Fatalf("deliveryNotFound(nil) = %v, want not found", got)
	}
}

func TestR11cCheckBasisUnmatchedGrant(t *testing.T) {
	t.Parallel()
	s := &Service{pack: &countrypack.Pack{Edition: "TEST-1"}}
	if got := s.checkBasis(verification{recipient: civil, purpose: "verify individual"}); got != "" {
		t.Fatalf("checkBasis with no matching grant = %q, want empty", got)
	}
}
