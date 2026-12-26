package filing

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type f6hObligationRow struct {
	state    string
	revision int
	err      error
}

func (r f6hObligationRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	state, ok := dest[0].(*string)
	if !ok {
		return errors.New("unexpected obligation state destination")
	}
	revision, ok := dest[1].(*int)
	if !ok {
		return errors.New("unexpected obligation revision destination")
	}
	*state, *revision = r.state, r.revision
	return nil
}

func f6hInternalRecord() assessmentVersionRecord {
	record := f2jInternalRecord()
	record.kind = ReturnKindOriginal
	record.standingKind = ReturnKindDeemed
	record.obligationRef = "ob-1"
	record.submittedBy = "principal-owner"
	return record
}

func f6hInternalQueryRow(obligation f6hObligationRow) func(int) pgx.Row {
	posting := f2jPostingRow{reference: "return-1/v1/post/1", amount: 5000000, currency: "example"}
	return func(call int) pgx.Row {
		switch call {
		case 1:
			return posting
		case 4:
			return obligation
		default:
			return f3gStubRow{value: 1}
		}
	}
}

func TestF6hHandoffDeemedReplacementWritesReplacementAndMovesObligation(t *testing.T) {
	t.Parallel()
	pack, _ := f1pInternalPack(t)
	service := &AssessmentService{pack: pack}
	tx := &f1sStubTx{queryRow: f6hInternalQueryRow(
		f6hObligationRow{state: obligationStateEscalated, revision: 1})}
	if err := service.handoffDeemedReplacement(t.Context(), tx,
		f6hInternalRecord(), f2jInternalInput()); err != nil {
		t.Fatalf("deemed replacement handoff = %v", err)
	}
	if tx.execs != 11 || tx.rows != 7 {
		t.Fatalf("deemed replacement database calls = execs %d rows %d, want 11 and 7",
			tx.execs, tx.rows)
	}
}

func f6hRowFunc(row f6hObligationRow) func(int) pgx.Row {
	return func(int) pgx.Row { return row }
}

func f6hHistorySeqFailRow() func(int) pgx.Row {
	return func(call int) pgx.Row {
		if call == 2 {
			return f3gStubRow{err: errors.New("sequence failed")}
		}
		return f6hObligationRow{state: obligationStateEscalated, revision: 1}
	}
}

func f6hObligationThenIntRow() func(int) pgx.Row {
	return func(call int) pgx.Row {
		if call == 1 {
			return f6hObligationRow{state: obligationStateEscalated, revision: 1}
		}
		return f3gStubRow{value: 1}
	}
}

func f6hUpdateFailExec() func(int) (pgconn.CommandTag, error) {
	return func(int) (pgconn.CommandTag, error) {
		return pgconn.CommandTag{}, errors.New("update failed")
	}
}

func f6hUpdateMissExec() func(int) (pgconn.CommandTag, error) {
	return func(int) (pgconn.CommandTag, error) {
		return pgconn.NewCommandTag("UPDATE 0"), nil
	}
}

func f6hHistoryInsertFailExec() func(int) (pgconn.CommandTag, error) {
	return func(call int) (pgconn.CommandTag, error) {
		if call == 2 {
			return pgconn.CommandTag{}, errors.New("history failed")
		}
		return pgconn.NewCommandTag("UPDATE 1"), nil
	}
}

func f6hEnsureCases(escalated f6hObligationRow) []struct {
	name      string
	queryRow  func(int) pgx.Row
	exec      func(int) (pgconn.CommandTag, error)
	wantErr   bool
	wantExecs int
	wantRows  int
} {
	return []struct {
		name      string
		queryRow  func(int) pgx.Row
		exec      func(int) (pgconn.CommandTag, error)
		wantErr   bool
		wantExecs int
		wantRows  int
	}{
		{
			name:     "missing obligation",
			queryRow: f6hRowFunc(f6hObligationRow{err: pgx.ErrNoRows}),
			wantErr:  true, wantRows: 1,
		},
		{
			name:     "lock failure",
			queryRow: f6hRowFunc(f6hObligationRow{err: errors.New("lock failed")}),
			wantErr:  true, wantRows: 1,
		},
		{
			name:     "already filed",
			queryRow: f6hRowFunc(f6hObligationRow{state: obligationStateFiled, revision: 3}),
			wantRows: 1,
		},
		{
			name:     "update failure",
			queryRow: f6hRowFunc(escalated),
			exec:     f6hUpdateFailExec(),
			wantErr:  true, wantExecs: 1, wantRows: 1,
		},
		{
			name:     "update misses",
			queryRow: f6hRowFunc(escalated),
			exec:     f6hUpdateMissExec(),
			wantErr:  true, wantExecs: 1, wantRows: 1,
		},
		{
			name:     "history sequence failure",
			queryRow: f6hHistorySeqFailRow(),
			wantErr:  true, wantExecs: 1, wantRows: 2,
		},
		{
			name:     "history insert failure",
			queryRow: f6hObligationThenIntRow(),
			exec:     f6hHistoryInsertFailExec(),
			wantErr:  true, wantExecs: 2, wantRows: 2,
		},
		{
			name:      "success",
			queryRow:  f6hObligationThenIntRow(),
			wantExecs: 2, wantRows: 2,
		},
	}
}

func TestF6hEnsureObligationFiledOnReplacementCases(t *testing.T) {
	t.Parallel()
	now := f1sInternalNow
	record := f6hInternalRecord()
	escalated := f6hObligationRow{state: obligationStateEscalated, revision: 1}
	for _, tc := range f6hEnsureCases(escalated) {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tx := &f1sStubTx{queryRow: tc.queryRow, exec: tc.exec}
			err := ensureObligationFiledOnReplacement(t.Context(), tx, record, now)
			if (err != nil) != tc.wantErr {
				t.Fatalf("ensure obligation = %v, want error=%v", err, tc.wantErr)
			}
			if tx.execs != tc.wantExecs || tx.rows != tc.wantRows {
				t.Fatalf("calls = execs %d rows %d, want %d/%d",
					tx.execs, tx.rows, tc.wantExecs, tc.wantRows)
			}
		})
	}
}

func TestF6hPublishDeemedAssessmentReplacedPropagatesFailures(t *testing.T) {
	t.Parallel()
	record := f6hInternalRecord()
	cases := []struct {
		name     string
		now      time.Time
		queryRow func(int) pgx.Row
		exec     func(int) (pgconn.CommandTag, error)
	}{
		{
			name: "sequence failure",
			now:  f1sInternalNow,
			queryRow: func(int) pgx.Row {
				return f3gStubRow{err: errors.New("sequence failed")}
			},
		},
		{
			name: "event build failure",
			now:  time.Time{},
			queryRow: func(int) pgx.Row {
				return f3gStubRow{value: 1}
			},
		},
		{
			name: "append failure",
			now:  f1sInternalNow,
			queryRow: func(int) pgx.Row {
				return f3gStubRow{value: 1}
			},
			exec: func(int) (pgconn.CommandTag, error) {
				return pgconn.CommandTag{}, errors.New("append failed")
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tx := &f1sStubTx{queryRow: tc.queryRow, exec: tc.exec}
			if err := publishDeemedAssessmentReplaced(t.Context(), tx, record, tc.now); err == nil {
				t.Fatal("publishDeemedAssessmentReplaced succeeded, want error")
			}
		})
	}
}

func TestF6hHandoffDeemedReplacementPropagatesFailures(t *testing.T) {
	t.Parallel()
	pack, _ := f1pInternalPack(t)
	failExec := errors.New("injected exec failure")
	cases := []struct {
		name     string
		mutate   func(*assessmentVersionRecord, *assessmentInput)
		queryRow func(int) pgx.Row
		exec     func(int) (pgconn.CommandTag, error)
	}{
		{
			name: "posting query fails",
			queryRow: func(int) pgx.Row {
				return f2jPostingRow{err: errors.New("posting failed")}
			},
		},
		{
			name: "replacement write fails",
			queryRow: f6hInternalQueryRow(
				f6hObligationRow{state: obligationStateFiled}),
			exec: f1sExecFailingAt(1, failExec),
		},
		{
			name: "obligation update fails",
			queryRow: f6hInternalQueryRow(
				f6hObligationRow{state: obligationStateEscalated, revision: 1}),
			exec: f1sExecFailingAt(8, failExec),
		},
		{
			name: "handoff payload build fails",
			mutate: func(record *assessmentVersionRecord, _ *assessmentInput) {
				record.taxpayerReference = ""
			},
			queryRow: f6hInternalQueryRow(
				f6hObligationRow{state: obligationStateFiled}),
		},
		{
			name: "handoff event append fails",
			queryRow: f6hInternalQueryRow(
				f6hObligationRow{state: obligationStateFiled}),
			exec: f1sExecFailingAt(8, failExec),
		},
		{
			name: "replaced event append fails",
			queryRow: f6hInternalQueryRow(
				f6hObligationRow{state: obligationStateFiled}),
			exec: f1sExecFailingAt(9, failExec),
		},
		{
			name: "refund event append fails",
			mutate: func(_ *assessmentVersionRecord, input *assessmentInput) {
				input.refundHold = true
			},
			queryRow: f6hInternalQueryRow(
				f6hObligationRow{state: obligationStateFiled}),
			exec: f1sExecFailingAt(10, failExec),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			service := &AssessmentService{pack: pack}
			record, input := f6hInternalRecord(), f2jInternalInput()
			if tc.mutate != nil {
				tc.mutate(&record, &input)
			}
			tx := &f1sStubTx{queryRow: tc.queryRow, exec: tc.exec}
			err := service.handoffDeemedReplacement(t.Context(), tx, record, input)
			if err == nil {
				t.Fatal("handoffDeemedReplacement succeeded, want error")
			}
			if tc.name == "handoff event append fails" && !strings.Contains(err.Error(), "append") {
				t.Fatalf("handoff append error = %v", err)
			}
		})
	}
}
