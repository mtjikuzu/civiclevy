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

func TestF1sHandoffAssessedVersionSkipsWhenEarlierVersionStands(t *testing.T) {
	t.Parallel()
	service := &AssessmentService{}
	standing := f1sInternalRecord()
	standing.standingVersion = 1
	tx := &f1sStubTx{}
	if err := service.handoffAssessedVersion(t.Context(), tx, standing, f1sInternalInput()); err != nil {
		t.Fatalf("supersede handoff = %v, want nil until F2j", err)
	}
	if tx.execs != 0 || tx.rows != 0 {
		t.Fatalf("supersede handoff touched database: execs=%d rows=%d", tx.execs, tx.rows)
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
