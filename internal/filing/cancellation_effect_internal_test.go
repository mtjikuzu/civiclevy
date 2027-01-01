package filing

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

func f5fIntPointer(value int) *int {
	return &value
}

func TestF5fReplayStandingRowMaintainsAliveStack(t *testing.T) {
	t.Parallel()
	stack, err := replayStandingRow(nil, 1, f5fIntPointer(1), returnStandingCauseFirst)
	if err != nil || len(stack) != 1 || stack[0] != 1 {
		t.Fatalf("first standing row = %v, %v", stack, err)
	}
	stack, err = replayStandingRow(stack, 2, f5fIntPointer(2), returnStandingCauseSupersede)
	if err != nil || len(stack) != 2 || stack[1] != 2 {
		t.Fatalf("supersede standing row = %v, %v", stack, err)
	}
	stack, err = replayStandingRow(stack, 3, f5fIntPointer(1), returnStandingCauseCancel)
	if err != nil || len(stack) != 1 || stack[0] != 1 {
		t.Fatalf("restore standing row = %v, %v", stack, err)
	}
	stack, err = replayStandingRow(stack, 4, nil, returnStandingCauseCancel)
	if err != nil || len(stack) != 0 {
		t.Fatalf("empty standing row = %v, %v", stack, err)
	}
	f5fAssertReplayErrors(t)
}

func f5fAssertReplayErrors(t *testing.T) {
	t.Helper()
	cases := []struct {
		name    string
		stack   []int
		version *int
		cause   string
	}{
		{"first without version", nil, nil, returnStandingCauseFirst},
		{"cancel empty stack", nil, nil, returnStandingCauseCancel},
		{"cancel mismatched version", []int{1, 2}, f5fIntPointer(2), returnStandingCauseCancel},
		{"cancel non-empty remainder", []int{1, 2}, nil, returnStandingCauseCancel},
		{"unknown cause", nil, f5fIntPointer(1), "mystery"},
	}
	for _, tc := range cases {
		if _, err := replayStandingRow(tc.stack, 1, tc.version, tc.cause); err == nil {
			t.Fatalf("%s succeeded, want error", tc.name)
		}
	}
	if standingTopMatches([]int{1}, f5fIntPointer(2)) {
		t.Fatal("standingTopMatches matched a different version")
	}
	if !standingTopMatches(nil, nil) || standingTopMatches([]int{1}, nil) {
		t.Fatal("standingTopMatches handled an empty stack wrongly")
	}
}

func TestF5fCancellationPayloadAndFormattingHelpers(t *testing.T) {
	t.Parallel()
	req := Request{Reference: "request-1", Payload: []byte(`{"version":2,"version_revision":5}`)}
	payload, err := decodeCancellationPayload(req)
	if err != nil || payload.Version != 2 || payload.VersionRevision != 5 {
		t.Fatalf("decode cancellation payload = %+v, %v", payload, err)
	}
	for _, body := range []string{`{`, `{"version":0,"version_revision":1}`} {
		if _, err := decodeCancellationPayload(Request{
			Reference: "request-bad", Payload: []byte(body),
		}); err == nil {
			t.Fatalf("decode cancellation payload %q succeeded", body)
		}
	}
	if headerVersion(0, 3) != 3 || headerVersion(2, 3) != 2 {
		t.Fatal("headerVersion picked the wrong version")
	}
	if got, err := formatCancellationMoney("example", 2, 4250000); err != nil || got != "42500.00" {
		t.Fatalf("formatCancellationMoney = %q, %v", got, err)
	}
	if _, err := formatCancellationMoney("", 2, 1); err == nil {
		t.Fatal("formatCancellationMoney accepted an empty currency")
	}
	inputs := cancellationHandoffInputs([]cancellationHandoffEntry{{
		kind: HandoffEntryReverse, versionNo: 2, sequence: 3, amountText: "38000.00",
		currency: "example", reverses: "return-1/v2/post/1",
	}})
	want := []HandoffEntryInput{{
		Kind: HandoffEntryReverse, VersionNo: 2, Sequence: 3,
		Amount: "38000.00", Currency: "example", Reverses: "return-1/v2/post/1",
	}}
	if len(inputs) != 1 || inputs[0] != want[0] {
		t.Fatalf("cancellation handoff inputs = %+v, want %+v", inputs, want)
	}
}

type f5fVersionRow struct {
	kind     string
	state    string
	revision int
	err      error
}

func (r f5fVersionRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	kind, ok := dest[0].(*string)
	if !ok {
		return errors.New("unexpected kind destination")
	}
	state, ok := dest[1].(*string)
	if !ok {
		return errors.New("unexpected state destination")
	}
	revision, ok := dest[2].(*int)
	if !ok {
		return errors.New("unexpected revision destination")
	}
	*kind, *state, *revision = r.kind, r.state, r.revision
	return nil
}

type f5fBoolRow struct {
	value bool
	err   error
}

func (r f5fBoolRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	pointer, ok := dest[0].(*bool)
	if !ok {
		return errors.New("unexpected bool destination")
	}
	*pointer = r.value
	return nil
}

type f5fStringRow struct {
	value string
	err   error
}

func (r f5fStringRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	pointer, ok := dest[0].(*string)
	if !ok {
		return errors.New("unexpected string destination")
	}
	*pointer = r.value
	return nil
}

func TestF5fCheckCancellationSubjectGuards(t *testing.T) {
	t.Parallel()
	req := Request{Reference: "request-1", Payload: []byte(`{"version":1,"version_revision":4}`)}
	subject := &cancellationDecisionRecord{returnRef: "return-1", standingVersion: 1}
	if err := checkCancellationSubjectChanged(t.Context(), &f1sStubTx{}, req, nil); err == nil {
		t.Fatal("nil cancellation subject succeeded")
	}
	badPayload := Request{Reference: "request-bad", Payload: []byte(`{`)}
	if err := checkCancellationSubjectChanged(t.Context(), &f1sStubTx{}, badPayload, subject); err == nil {
		t.Fatal("malformed payload succeeded")
	}
	changed := &cancellationDecisionRecord{returnRef: "return-1", standingVersion: 2}
	if err := checkCancellationSubjectChanged(t.Context(), &f1sStubTx{}, req, changed); err == nil {
		t.Fatal("changed standing version succeeded")
	}
	f5fAssertStandingGuardCases(t, req, subject)
}

func f5fAssertStandingGuardCases(t *testing.T, req Request, subject *cancellationDecisionRecord) {
	t.Helper()
	cases := []struct {
		name     string
		version  f5fVersionRow
		inFlight f5fBoolRow
		reason   domain.Code
	}{
		{"missing version", f5fVersionRow{err: pgx.ErrNoRows}, f5fBoolRow{},
			domain.ReasonRequestChanged},
		{"not posted", f5fVersionRow{kind: "original", state: "handed_over", revision: 4},
			f5fBoolRow{}, domain.ReasonRequestChanged},
		{"revision changed", f5fVersionRow{kind: "original", state: "posted", revision: 3},
			f5fBoolRow{}, domain.ReasonRequestChanged},
		{"authority version", f5fVersionRow{kind: "deemed", state: "posted", revision: 4},
			f5fBoolRow{}, domain.ReasonAuthorityInitiatedNotCancellable},
		{"version in flight", f5fVersionRow{kind: "original", state: "posted", revision: 4},
			f5fBoolRow{value: true}, domain.ReasonVersionInFlight},
	}
	for _, tc := range cases {
		tx := &f1sStubTx{queryRow: func(call int) pgx.Row {
			if call == 1 {
				return tc.version
			}
			return tc.inFlight
		}}
		err := checkCancellationSubjectChanged(t.Context(), tx, req, subject)
		f5fAssertConflict(t, tc.name, err, tc.reason)
	}
	okTx := &f1sStubTx{queryRow: func(call int) pgx.Row {
		if call == 1 {
			return f5fVersionRow{kind: "original", state: ReturnStatePosted, revision: 4}
		}
		return f5fBoolRow{}
	}}
	if err := checkCancellationSubjectChanged(t.Context(), okTx, req, subject); err != nil {
		t.Fatalf("valid cancellation subject = %v", err)
	}
}

func f5fAssertConflict(t *testing.T, name string, err error,
	reason domain.Code,
) {
	t.Helper()
	var conflict domain.ConflictError
	if !errors.As(err, &conflict) || conflict.Conflict().Reason != reason {
		t.Fatalf("%s error = %v, want conflict %s", name, err, reason)
	}
}

func TestF5fCancellationWritesAndFailures(t *testing.T) {
	t.Parallel()
	f5fAssertHandoffInsertFailures(t)
	f5fAssertReceiptRevocation(t)
	f5fAssertObligationRevert(t)
	f5fAssertCancellationEventPublication(t)
}

func f5fAssertHandoffInsertFailures(t *testing.T) {
	t.Helper()
	plan := cancellationHandoffPlan{
		handoffRef: "handoff-1",
		record:     assessmentVersionRecord{returnRef: "return-1"},
		entries: []cancellationHandoffEntry{{
			kind: HandoffEntryReverse, versionNo: 1, sequence: 1,
			amountMinor: 4250000, amountText: "42500.00", currency: "example",
		}},
	}
	if err := insertCancellationHandoff(t.Context(), &f1sStubTx{}, plan); err != nil {
		t.Fatalf("insert cancellation handoff = %v", err)
	}
	failure := errors.New("insert failed")
	for _, tc := range []struct {
		name string
		exec func(int) (pgconn.CommandTag, error)
	}{
		{"handoff fails", f1sExecFailingAt(1, failure)},
		{"entry fails", f1sExecFailingAt(2, failure)},
	} {
		if err := insertCancellationHandoff(t.Context(),
			&f1sStubTx{exec: tc.exec}, plan); err == nil {
			t.Fatalf("%s succeeded, want error", tc.name)
		}
	}
	bad := plan
	bad.entries = []cancellationHandoffEntry{{
		kind: HandoffEntryPost, versionNo: 0, sequence: 1,
	}}
	if err := insertCancellationHandoff(t.Context(), &f1sStubTx{}, bad); err == nil {
		t.Fatal("insert cancellation handoff with an invalid reference succeeded")
	}
}

func f5fAssertReceiptRevocation(t *testing.T) {
	t.Helper()
	now := f1sInternalNow
	if err := revokeCancelledReceipt(t.Context(), &f1sStubTx{},
		"return-1", 2, now); err != nil {
		t.Fatalf("revoke receipt = %v", err)
	}
	failure := errors.New("revoke failed")
	if err := revokeCancelledReceipt(t.Context(),
		&f1sStubTx{exec: f1sExecFailingAt(1, failure)},
		"return-1", 2, now); err == nil {
		t.Fatal("failing receipt revocation succeeded")
	}
	if err := revokeCancelledReceipt(t.Context(),
		&f1sStubTx{exec: f1sExecTaggedAt(1, pgconn.NewCommandTag("UPDATE 0"))},
		"return-1", 2, now); err == nil {
		t.Fatal("receipt revocation that matched no row succeeded")
	}
}

func f5fInternalPack(t *testing.T) *countrypack.Pack {
	t.Helper()
	pack, err := testpack.Default(clock.NewFixedClock(f1sInternalNow))
	if err != nil {
		t.Fatalf("load reference pack: %v", err)
	}
	return pack
}

func f5fDecisionForObligation() decisionContext {
	return decisionContext{
		req: Request{Reference: "request-1"},
		record: obligationRecord{Obligation: Obligation{
			Reference: "ob-1", OpensOn: "2026-12-01",
			EffectiveDueDate: "2027-01-04", State: obligationStateFiled,
			FiledReturn: "return-1", Revision: 3,
		}},
		now: f1sInternalNow, day: "2027-01-05",
	}
}

func f5fAssertObligationRevert(t *testing.T) {
	t.Helper()
	service := &RequestService{pack: f5fInternalPack(t)}
	d := f5fDecisionForObligation()
	if err := service.revertCancelledObligation(t.Context(), &f1sStubTx{}, d); err != nil {
		t.Fatalf("revert cancelled obligation = %v", err)
	}
	escalated := f5fDecisionForObligation()
	escalated.record.EscalatedOn = "2027-01-01"
	if err := service.revertCancelledObligation(t.Context(), &f1sStubTx{}, escalated); err != nil {
		t.Fatalf("revert escalated obligation = %v", err)
	}
	failure := errors.New("revert failed")
	for _, tc := range []struct {
		name string
		tx   *f1sStubTx
	}{
		{"update fails", &f1sStubTx{exec: f1sExecFailingAt(1, failure)}},
		{"update misses", &f1sStubTx{exec: f1sExecTaggedAt(1, pgconn.NewCommandTag("UPDATE 0"))}},
		{"history fails", &f1sStubTx{exec: f1sExecFailingAt(2, failure)}},
		{"sequence query fails", &f1sStubTx{queryRow: f1sQueryFailingAt(1, failure)}},
	} {
		if err := service.revertCancelledObligation(t.Context(), tc.tx, d); err == nil {
			t.Fatalf("%s succeeded, want error", tc.name)
		}
	}
}

func f5fEventDecision() decisionContext {
	return decisionContext{
		req: Request{Reference: "request-1"},
		record: obligationRecord{
			Obligation: Obligation{
				Reference: "ob-1", RegistrationReference: "typereg-1",
				ReturnType: "vat_monthly", PeriodStart: "2026-12-01",
				PeriodEnd: "2027-01-01",
			},
			TaxpayerReference: "taxpayer-1",
		},
		cancellation: &cancellationDecisionRecord{returnRef: "return-1"},
		now:          f1sInternalNow,
	}
}

func f5fAssertCancellationEventPublication(t *testing.T) {
	t.Helper()
	tx := &f1sStubTx{queryRow: func(int) pgx.Row {
		return f3gStubRow{value: 1}
	}}
	if err := publishReturnCancelled(t.Context(), tx, f5fEventDecision(), 2, 1); err != nil {
		t.Fatalf("publish return_cancelled = %v", err)
	}
	if err := publishReturnCancelled(t.Context(), &f1sStubTx{}, f5fEventDecision(), 2, 1); err != nil {
		t.Fatalf("publish return_cancelled without prior events = %v", err)
	}
	noticeTx := &f1sStubTx{queryRow: func(call int) pgx.Row {
		if call == 1 {
			return f5fStringRow{value: "notice-000001"}
		}
		return f3gStubRow{value: 1}
	}}
	if err := publishCancellationNotice(t.Context(), noticeTx, f5fEventDecision(), 2); err != nil {
		t.Fatalf("publish filing_cancellation_notice = %v", err)
	}
	failure := errors.New("append failed")
	for _, tc := range []struct {
		name string
		tx   *f1sStubTx
		d    decisionContext
	}{
		{"return_cancelled build fails", &f1sStubTx{}, f5fEventDecisionWithZeroTime()},
		{"return_cancelled append fails",
			&f1sStubTx{exec: f1sExecFailingAt(1, failure)}, f5fEventDecision()},
		{"notice sequence fails", &f1sStubTx{queryRow: f1sQueryFailingAt(2, failure)},
			f5fEventDecision()},
		{"notice build fails",
			&f1sStubTx{queryRow: func(int) pgx.Row { return f5fStringRow{value: "notice-000001"} }},
			f5fEventDecisionWithZeroTime()},
		{"notice append fails",
			&f1sStubTx{queryRow: func(int) pgx.Row { return f5fStringRow{value: "notice-000001"} },
				exec: f1sExecFailingAt(1, failure)},
			f5fEventDecision()},
	} {
		var err error
		if tc.name == "return_cancelled build fails" || tc.name == "return_cancelled append fails" {
			err = publishReturnCancelled(t.Context(), tc.tx, tc.d, 2, 1)
		} else {
			err = publishCancellationNotice(t.Context(), tc.tx, tc.d, 2)
		}
		if err == nil {
			t.Fatalf("%s succeeded, want error", tc.name)
		}
	}
}

func f5fEventDecisionWithZeroTime() decisionContext {
	d := f5fEventDecision()
	d.now = time.Time{}
	return d
}

func TestF5fApplyCancellationApprovalRefusesMissingSubject(t *testing.T) {
	t.Parallel()
	service := &RequestService{pack: f5fInternalPack(t)}
	d := f5fEventDecision()
	d.cancellation = nil
	if err := service.applyCancellationApproval(t.Context(), &f1sStubTx{},
		d, CancellationPayload{Version: 1}); err == nil {
		t.Fatal("cancellation approval without a subject succeeded")
	}
}

type f5fStandingHistoryRow struct {
	sequence  int
	versionNo *int
	cause     string
}

type f5fStubRows struct {
	pgx.Rows
	rows    []f5fStandingHistoryRow
	index   int
	scanErr error
	rowsErr error
}

func (r *f5fStubRows) Next() bool {
	if r.index >= len(r.rows) {
		return false
	}
	r.index++
	return true
}

func (r *f5fStubRows) Scan(dest ...any) error {
	row := r.rows[r.index-1]
	if r.scanErr != nil {
		return r.scanErr
	}
	sequence, ok := dest[0].(*int)
	if !ok {
		return errors.New("unexpected sequence destination")
	}
	versionNo, ok := dest[1].(**int)
	if !ok {
		return errors.New("unexpected version destination")
	}
	cause, ok := dest[2].(*string)
	if !ok {
		return errors.New("unexpected cause destination")
	}
	*sequence, *versionNo, *cause = row.sequence, row.versionNo, row.cause
	return nil
}

func (r *f5fStubRows) Err() error { return r.rowsErr }

func (r *f5fStubRows) Close() {}

type f5fQueryTx struct {
	pgx.Tx
	rows pgx.Rows
	err  error
}

func (t *f5fQueryTx) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return t.rows, t.err
}

func TestF5fPreviousStandingVersionReplaysHistory(t *testing.T) {
	t.Parallel()
	restore := f5fStubRows{rows: []f5fStandingHistoryRow{
		{sequence: 1, versionNo: f5fIntPointer(1), cause: returnStandingCauseFirst},
		{sequence: 2, versionNo: f5fIntPointer(2), cause: returnStandingCauseSupersede},
	}}
	previous, err := previousStandingVersionAfterCancel(t.Context(),
		&f5fQueryTx{rows: &restore}, "return-1", 2)
	if err != nil || previous != 1 {
		t.Fatalf("previous standing version = %d, %v, want 1", previous, err)
	}
	only := f5fStubRows{rows: []f5fStandingHistoryRow{
		{sequence: 1, versionNo: f5fIntPointer(1), cause: returnStandingCauseFirst},
	}}
	previous, err = previousStandingVersionAfterCancel(t.Context(),
		&f5fQueryTx{rows: &only}, "return-1", 1)
	if err != nil || previous != 0 {
		t.Fatalf("only standing version previous = %d, %v, want 0", previous, err)
	}
	f5fAssertPreviousStandingErrors(t)
}

func f5fAssertPreviousStandingErrors(t *testing.T) {
	t.Helper()
	failure := errors.New("standing history failed")
	cases := []struct {
		name      string
		tx        *f5fQueryTx
		cancelled int
	}{
		{"query fails", &f5fQueryTx{err: failure}, 1},
		{"scan fails", &f5fQueryTx{rows: &f5fStubRows{
			rows:    []f5fStandingHistoryRow{{sequence: 1, versionNo: f5fIntPointer(1), cause: returnStandingCauseFirst}},
			scanErr: failure,
		}}, 1},
		{"rows fail", &f5fQueryTx{rows: &f5fStubRows{
			rows:    []f5fStandingHistoryRow{{sequence: 1, versionNo: f5fIntPointer(1), cause: returnStandingCauseFirst}},
			rowsErr: failure,
		}}, 1},
		{"pointer mismatch", &f5fQueryTx{rows: &f5fStubRows{
			rows: []f5fStandingHistoryRow{{sequence: 1, versionNo: f5fIntPointer(1), cause: returnStandingCauseFirst}},
		}}, 2},
		{"replay fails", &f5fQueryTx{rows: &f5fStubRows{
			rows: []f5fStandingHistoryRow{{sequence: 1, versionNo: nil, cause: returnStandingCauseFirst}},
		}}, 1},
	}
	for _, tc := range cases {
		if _, err := previousStandingVersionAfterCancel(t.Context(),
			tc.tx, "return-1", tc.cancelled); err == nil {
			t.Fatalf("%s succeeded, want error", tc.name)
		}
	}
}

func TestCancellationDecisionMissingReturn(t *testing.T) {
	t.Parallel()
	st := openF3cInternalFilingStore(t)
	err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, _, err := loadCancellationDecisionRecord(ctx, tx, Request{SubjectReference: "missing"})
		return err
	})
	if !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("decision for missing return = %v", err)
	}
}
