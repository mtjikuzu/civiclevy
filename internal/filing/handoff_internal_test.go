package filing

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

var f1sInternalNow = time.Date(2027, time.January, 5, 9, 0, 0, 0, time.UTC)

func f1sInternalRecord() assessmentVersionRecord {
	return assessmentVersionRecord{
		returnRef:             "return-1",
		versionNo:             1,
		state:                 ReturnStateAssessed,
		registrationReference: "typereg-1",
		returnType:            "vat_monthly",
		taxpayerReference:     "taxpayer-1",
		taxType:               "vat",
		periodStart:           "2026-12-01",
		periodEnd:             "2027-01-01",
		effectiveDueDate:      "2027-02-20",
		statutoryDueDate:      "2027-01-20",
		filedOn:               "2027-01-05",
		firstFiledOn:          "2027-01-05",
		filedAt:               f1sInternalNow,
		subjectRevision:       1,
	}
}

func f1sInternalInput() assessmentInput {
	return assessmentInput{
		view:          AssessmentView{AssessedTaxDue: "42500.00", Currency: "example"},
		assessedMinor: 4250000,
		now:           f1sInternalNow,
	}
}

type f1sStubTx struct {
	pgx.Tx
	execs    int
	rows     int
	exec     func(int) (pgconn.CommandTag, error)
	queryRow func(int) pgx.Row
}

func (t *f1sStubTx) Exec(_ context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	t.execs++
	if t.exec != nil {
		return t.exec(t.execs)
	}
	return pgconn.NewCommandTag("UPDATE 1"), nil
}

func (t *f1sStubTx) QueryRow(_ context.Context, _ string, _ ...any) pgx.Row {
	t.rows++
	if t.queryRow != nil {
		return t.queryRow(t.rows)
	}
	return f3gStubRow{value: 1}
}

func f1sExecFailingAt(failAt int, failure error) func(int) (pgconn.CommandTag, error) {
	return func(call int) (pgconn.CommandTag, error) {
		if call == failAt {
			return pgconn.CommandTag{}, failure
		}
		return pgconn.NewCommandTag("UPDATE 1"), nil
	}
}

func f1sExecTaggedAt(tagAt int, tag pgconn.CommandTag) func(int) (pgconn.CommandTag, error) {
	return func(call int) (pgconn.CommandTag, error) {
		if call == tagAt {
			return tag, nil
		}
		return pgconn.NewCommandTag("UPDATE 1"), nil
	}
}

func f1sQueryFailingAt(failAt int, failure error) func(int) pgx.Row {
	return func(call int) pgx.Row {
		if call == failAt {
			return f3gStubRow{err: failure}
		}
		return f3gStubRow{value: 1}
	}
}

type f2jPostingRow struct {
	reference string
	amount    int64
	currency  string
	err       error
}

func (r f2jPostingRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	ref, ok := dest[0].(*string)
	if !ok {
		return errors.New("unexpected posting reference destination")
	}
	amount, ok := dest[1].(*int64)
	if !ok {
		return errors.New("unexpected posting amount destination")
	}
	currency, ok := dest[2].(*string)
	if !ok {
		return errors.New("unexpected posting currency destination")
	}
	*ref, *amount, *currency = r.reference, r.amount, r.currency
	return nil
}

func f2jInternalRecord() assessmentVersionRecord {
	record := f1sInternalRecord()
	record.versionNo = 2
	record.state = ReturnStateAssessed
	record.standingVersion = 1
	record.standingKind = ReturnKindOriginal
	return record
}

func f2jInternalInput() assessmentInput {
	input := f1sInternalInput()
	input.view.AssessedTaxDue = "38000.00"
	input.assessedMinor = 3800000
	return input
}

func newF2jPosting() f2jPostingRow {
	return f2jPostingRow{reference: "return-1/v1/post/1", amount: 4250000, currency: "example"}
}

func TestF2jHandoffSupersedeWritesReverseThenPostAndEvents(t *testing.T) {
	t.Parallel()
	pack, _ := f1pInternalPack(t)
	service := &AssessmentService{pack: pack}
	row := newF2jPosting()
	tx := &f1sStubTx{queryRow: func(call int) pgx.Row {
		if call == 1 {
			return row
		}
		return f3gStubRow{value: 2}
	}}
	if err := service.handoffAssessedVersion(t.Context(), tx, f2jInternalRecord(),
		f2jInternalInput()); err != nil {
		t.Fatalf("supersede handoff = %v", err)
	}
	if tx.execs != 9 || tx.rows != 5 {
		t.Fatalf("supersede handoff database calls = execs %d rows %d, want 9 and 5",
			tx.execs, tx.rows)
	}
}

type f2jFailureCase struct {
	name         string
	mutateRecord func(*assessmentVersionRecord)
	disablePack  bool
	posting      *f2jPostingRow
	failQueryAt  int
	queryRow     func(int) pgx.Row
	exec         func(int) (pgconn.CommandTag, error)
}

func f2jFailureCases() []f2jFailureCase {
	failExec := errors.New("injected exec failure")
	zeroTag := pgconn.NewCommandTag("UPDATE 0")
	badRef := newF2jPosting()
	badRef.reference = "bad"
	wrongVersion := newF2jPosting()
	wrongVersion.reference = "return-1/v3/post/1"
	invalidCurrency := newF2jPosting()
	invalidCurrency.currency = ""
	return []f2jFailureCase{
		{name: "standing posting missing", queryRow: func(int) pgx.Row {
			return f2jPostingRow{err: pgx.ErrNoRows}
		}},
		{name: "standing posting query fails", queryRow: func(int) pgx.Row {
			return f2jPostingRow{err: errors.New("posting query failure")}
		}},
		{name: "standing posting malformed", posting: &badRef},
		{name: "standing posting wrong version", posting: &wrongVersion},
		{name: "pack unavailable", disablePack: true},
		{name: "invalid new version reference", mutateRecord: func(r *assessmentVersionRecord) {
			r.versionNo = 0
		}},
		{name: "invalid posting currency", posting: &invalidCurrency},
		{name: "insert handoff fails", exec: f1sExecFailingAt(1, failExec)},
		{name: "insert reverse entry fails", exec: f1sExecFailingAt(2, failExec)},
		{name: "insert post entry fails", exec: f1sExecFailingAt(3, failExec)},
		{name: "standing sequence query fails", failQueryAt: 2},
		{name: "insert standing fails", exec: f1sExecFailingAt(4, failExec)},
		{name: "pointer update fails", exec: f1sExecFailingAt(5, failExec)},
		{name: "pointer update misses", exec: f1sExecTaggedAt(5, zeroTag)},
		{name: "version move fails", exec: f1sExecFailingAt(6, failExec)},
		{name: "version move misses", exec: f1sExecTaggedAt(6, zeroTag)},
		{name: "history sequence query fails", failQueryAt: 3},
		{name: "history insert fails", exec: f1sExecFailingAt(7, failExec)},
		{name: "handoff event sequence query fails", failQueryAt: 4},
		{name: "handoff payload build fails", mutateRecord: func(r *assessmentVersionRecord) {
			r.taxpayerReference = ""
		}},
		{name: "handoff event append fails", exec: f1sExecFailingAt(8, failExec)},
		{name: "superseded event sequence query fails", failQueryAt: 5},
		{name: "superseded event append fails", exec: f1sExecFailingAt(9, failExec)},
	}
}

func f2jFailureQueryRow(tc f2jFailureCase) func(int) pgx.Row {
	if tc.queryRow != nil {
		return tc.queryRow
	}
	posting := newF2jPosting()
	if tc.posting != nil {
		posting = *tc.posting
	}
	return func(call int) pgx.Row {
		if tc.failQueryAt == call {
			return f3gStubRow{err: errors.New("injected row failure")}
		}
		if call == 1 {
			return posting
		}
		return f3gStubRow{value: 2}
	}
}

func TestF2jHandoffSupersedePropagatesFailures(t *testing.T) {
	t.Parallel()
	pack, _ := f1pInternalPack(t)
	for _, tc := range f2jFailureCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			service := &AssessmentService{pack: pack}
			if tc.disablePack {
				service.pack = nil
			}
			record := f2jInternalRecord()
			if tc.mutateRecord != nil {
				tc.mutateRecord(&record)
			}
			tx := &f1sStubTx{exec: tc.exec, queryRow: f2jFailureQueryRow(tc)}
			if err := service.handoffAssessedVersion(t.Context(), tx, record,
				f2jInternalInput()); err == nil {
				t.Fatal("supersede handoff succeeded, want error")
			}
		})
	}
}

func TestF2jPublishSupersededEventPropagatesBuildFailure(t *testing.T) {
	t.Parallel()
	input := f2jInternalInput()
	input.now = time.Time{}
	tx := &f1sStubTx{queryRow: func(int) pgx.Row { return f3gStubRow{value: 1} }}
	if err := publishReturnVersionSuperseded(t.Context(), tx, f2jInternalRecord(), input); err == nil {
		t.Fatal("build-failing superseded event append succeeded")
	}
}

func TestF1sHandoffAssessedVersionRefusesInvalidBusinessReference(t *testing.T) {
	t.Parallel()
	service := &AssessmentService{}
	badVersion := f1sInternalRecord()
	badVersion.versionNo = 0
	tx := &f1sStubTx{}
	if err := service.handoffAssessedVersion(t.Context(), tx, badVersion,
		f1sInternalInput()); err == nil {
		t.Fatal("handoff with invalid business reference succeeded")
	}
}

type f1sFailureCase struct {
	name         string
	mutateRecord func(*assessmentVersionRecord)
	mutateInput  func(*assessmentInput)
	exec         func(int) (pgconn.CommandTag, error)
	queryRow     func(int) pgx.Row
	wantErr      bool
	wantFallback bool
}

func f1sFailureCases() []f1sFailureCase {
	failExec := errors.New("injected exec failure")
	failRow := errors.New("injected row failure")
	zeroTag := pgconn.NewCommandTag("UPDATE 0")
	return []f1sFailureCase{
		{"insert handoff fails", nil, nil, f1sExecFailingAt(1, failExec), nil, true, false},
		{"insert entry fails", nil, nil, f1sExecFailingAt(2, failExec), nil, true, false},
		{"standing sequence query fails", nil, nil, nil, f1sQueryFailingAt(1, failRow), true, false},
		{"standing insert fails", nil, nil, f1sExecFailingAt(3, failExec), nil, true, false},
		{"standing pointer update fails", nil, nil, f1sExecFailingAt(4, failExec), nil, true, false},
		{"standing pointer update misses", nil, nil,
			f1sExecTaggedAt(4, zeroTag), nil, true, false},
		{"version move fails", nil, nil, f1sExecFailingAt(5, failExec), nil, true, false},
		{"version move misses", nil, nil, f1sExecTaggedAt(5, zeroTag), nil, true, false},
		{"history sequence query fails", nil, nil, nil, f1sQueryFailingAt(2, failRow), true, false},
		{"history insert fails", nil, nil, f1sExecFailingAt(6, failExec), nil, true, false},
		{"build payload fails", func(r *assessmentVersionRecord) {
			r.taxpayerReference = ""
		}, nil, nil, nil, true, false},
		{"event sequence query fails", nil, nil, nil, f1sQueryFailingAt(3, failRow), true, false},
		{"event build fails", nil, func(in *assessmentInput) {
			in.now = time.Time{}
		}, nil, nil, true, false},
		{"event append fails", nil, nil, f1sExecFailingAt(7, failExec), nil, true, false},
		{"first filed day falls back", func(r *assessmentVersionRecord) {
			r.firstFiledOn = ""
		}, nil, nil, nil, false, true},
	}
}

func TestF1sHandoffAssessedVersionPropagatesInvalidAndUnavailableInputs(t *testing.T) {
	t.Parallel()
	service := &AssessmentService{}
	for _, tc := range f1sFailureCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f1sRunFailureCase(t, service, tc)
		})
	}
}

func f1sRunFailureCase(t *testing.T, service *AssessmentService, tc f1sFailureCase) {
	t.Helper()
	record := f1sInternalRecord()
	input := f1sInternalInput()
	if tc.mutateRecord != nil {
		tc.mutateRecord(&record)
	}
	if tc.mutateInput != nil {
		tc.mutateInput(&input)
	}
	stub := &f1sStubTx{exec: tc.exec, queryRow: tc.queryRow}
	err := service.handoffAssessedVersion(t.Context(), stub, record, input)
	if tc.wantErr && err == nil {
		t.Fatal("handoffAssessedVersion succeeded, want error")
	}
	if !tc.wantErr && err != nil {
		t.Fatalf("handoffAssessedVersion = %v, want nil", err)
	}
	if tc.wantFallback && stub.execs != 7 {
		t.Fatalf("fallback handoff execs = %d, want 7", stub.execs)
	}
}
