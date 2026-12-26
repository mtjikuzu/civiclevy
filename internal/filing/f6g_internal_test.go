package filing

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

var (
	errF6gFind = errors.New("find failed")
	errF6gLock = errors.New("lock failed")
)

func TestF6gAutoRejectOpenDeemedAssessmentNoOpenRequest(t *testing.T) {
	t.Parallel()
	tx := &f1sStubTx{queryRow: func(int) pgx.Row {
		return f6fScanRow{err: pgx.ErrNoRows}
	}}
	err := autoRejectOpenDeemedAssessment(t.Context(), tx, "ob-1",
		auth.Principal{ID: "principal-owner"}, f6fDecisionFixture().now)
	if err != nil || tx.execs != 0 {
		t.Fatalf("auto-reject with no open request = %v with %d execs, want nil and 0",
			err, tx.execs)
	}
}

func TestF6gAutoRejectOpenDeemedAssessmentMovesOpenRequest(t *testing.T) {
	t.Parallel()
	tx := &f1sStubTx{queryRow: func(call int) pgx.Row {
		if call == 1 {
			return f6fScanRow{values: []any{"request-1", RequestStateDraft, 1}}
		}
		return f3gStubRow{value: 2}
	}}
	err := autoRejectOpenDeemedAssessment(t.Context(), tx, "ob-1",
		auth.Principal{ID: "principal-owner"}, f6fDecisionFixture().now)
	if err != nil || tx.execs != 2 {
		t.Fatalf("auto-reject success = %v with %d execs, want nil and 2", err, tx.execs)
	}
}

func TestF6gAutoRejectOpenDeemedAssessmentErrors(t *testing.T) {
	t.Parallel()
	openRow := func(int) pgx.Row {
		return f6fScanRow{values: []any{"request-1", RequestStateProposed, 2}}
	}
	cases := []struct {
		name     string
		queryRow func(int) pgx.Row
		exec     func(int) (pgconn.CommandTag, error)
	}{
		{
			name: "lock failure",
			queryRow: func(int) pgx.Row {
				return f6fScanRow{err: errF6gLock}
			},
		},
		{
			name:     "update failure",
			queryRow: openRow,
			exec: func(int) (pgconn.CommandTag, error) {
				return pgconn.CommandTag{}, errors.New("update failed")
			},
		},
		{
			name:     "update missing row",
			queryRow: openRow,
			exec: func(int) (pgconn.CommandTag, error) {
				return pgconn.NewCommandTag("UPDATE 0"), nil
			},
		},
		{
			name: "sequence failure",
			queryRow: func(call int) pgx.Row {
				if call == 1 {
					return openRow(call)
				}
				return f6fScanRow{err: errors.New("sequence failed")}
			},
		},
		{
			name: "append failure",
			queryRow: func(call int) pgx.Row {
				if call == 1 {
					return openRow(call)
				}
				return f3gStubRow{value: 3}
			},
			exec: func(call int) (pgconn.CommandTag, error) {
				if call == 2 {
					return pgconn.CommandTag{}, errors.New("append failed")
				}
				return pgconn.NewCommandTag("UPDATE 1"), nil
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tx := &f1sStubTx{queryRow: tc.queryRow, exec: tc.exec}
			if err := autoRejectOpenDeemedAssessment(t.Context(), tx, "ob-1",
				auth.Principal{ID: "principal-owner"}, f6fDecisionFixture().now); err == nil {
				t.Fatal("autoRejectOpenDeemedAssessment succeeded, want error")
			}
		})
	}
}

func TestF6gLockObligationRow(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		row  pgx.Row
		want bool
	}{
		{"error", f6fScanRow{err: errF6gLock}, true},
		{"missing", f6fScanRow{err: pgx.ErrNoRows}, false},
		{"locked", f6fScanRow{values: []any{"ob-1"}}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tx := &f1sStubTx{queryRow: func(int) pgx.Row { return tc.row }}
			err := lockObligationRow(t.Context(), tx, "ob-1")
			if (err != nil) != tc.want {
				t.Fatalf("lockObligationRow = %v, want error=%v", err, tc.want)
			}
		})
	}
}

func TestF6gLockReturnObligationFirst(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		queryRow func(int) pgx.Row
		wantErr  error
	}{
		{"missing return", func(int) pgx.Row {
			return f6fScanRow{err: pgx.ErrNoRows}
		}, domain.ErrNotFound},
		{"find failure", func(int) pgx.Row {
			return f6fScanRow{err: errF6gFind}
		}, errF6gFind},
		{"missing obligation", func(call int) pgx.Row {
			if call == 1 {
				return f6fScanRow{values: []any{"ob-1"}}
			}
			return f6fScanRow{err: pgx.ErrNoRows}
		}, nil},
		{"lock failure", func(call int) pgx.Row {
			if call == 1 {
				return f6fScanRow{values: []any{"ob-1"}}
			}
			return f6fScanRow{err: errF6gLock}
		}, errF6gLock},
		{"locked", func(call int) pgx.Row {
			if call == 1 {
				return f6fScanRow{values: []any{"ob-1"}}
			}
			return f6fScanRow{values: []any{"ob-1"}}
		}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tx := &f1sStubTx{queryRow: tc.queryRow}
			err := lockReturnObligationFirst(t.Context(), tx, "return-1")
			assertF6gLockError(t, err, tc.wantErr)
		})
	}
}

func TestF6gLockDeemedObligationFirst(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		queryRow func(int) pgx.Row
		wantErr  error
	}{
		{"missing request", func(int) pgx.Row {
			return f6fScanRow{err: pgx.ErrNoRows}
		}, nil},
		{"find failure", func(int) pgx.Row {
			return f6fScanRow{err: errF6gFind}
		}, errF6gFind},
		{"non-deemed kind", func(int) pgx.Row {
			return f6fScanRow{values: []any{RequestKindExtension,
				RequestSubjectObligation, "ob-1"}}
		}, nil},
		{"deemed return subject", func(int) pgx.Row {
			return f6fScanRow{values: []any{RequestKindDeemedAssessment,
				RequestSubjectReturn, "return-1"}}
		}, nil},
		{"lock failure", func(call int) pgx.Row {
			if call == 1 {
				return f6fScanRow{values: []any{RequestKindDeemedAssessment,
					RequestSubjectObligation, "ob-1"}}
			}
			return f6fScanRow{err: errF6gLock}
		}, errF6gLock},
		{"locked", func(call int) pgx.Row {
			if call == 1 {
				return f6fScanRow{values: []any{RequestKindDeemedAssessment,
					RequestSubjectObligation, "ob-1"}}
			}
			return f6fScanRow{values: []any{"ob-1"}}
		}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tx := &f1sStubTx{queryRow: tc.queryRow}
			err := lockDeemedObligationFirst(t.Context(), tx, "request-1")
			assertF6gLockError(t, err, tc.wantErr)
		})
	}
}

func TestF6gLockDeemedRequestObligation(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		queryRow func(int) pgx.Row
		wantErr  error
	}{
		{"missing request", func(int) pgx.Row {
			return f6fScanRow{err: pgx.ErrNoRows}
		}, nil},
		{"find failure", func(int) pgx.Row {
			return f6fScanRow{err: errF6gFind}
		}, errF6gFind},
		{"non-deemed kind", func(int) pgx.Row {
			return f6fScanRow{values: []any{RequestKindExtension, ""}}
		}, nil},
		{"missing estimate row", func(int) pgx.Row {
			return f6fScanRow{values: []any{RequestKindDeemedAssessment, ""}}
		}, nil},
		{"lock failure", func(call int) pgx.Row {
			if call == 1 {
				return f6fScanRow{values: []any{RequestKindDeemedAssessment, "ob-1"}}
			}
			return f6fScanRow{err: errF6gLock}
		}, errF6gLock},
		{"locked", func(call int) pgx.Row {
			if call == 1 {
				return f6fScanRow{values: []any{RequestKindDeemedAssessment, "ob-1"}}
			}
			return f6fScanRow{values: []any{"ob-1"}}
		}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tx := &f1sStubTx{queryRow: tc.queryRow}
			err := lockDeemedRequestObligation(t.Context(), tx, "request-1")
			assertF6gLockError(t, err, tc.wantErr)
		})
	}
}

func assertF6gLockError(t *testing.T, got, want error) {
	t.Helper()
	if want == nil {
		if got != nil {
			t.Fatalf("lock helper = %v, want nil", got)
		}
		return
	}
	if got == nil || !errors.Is(got, want) {
		t.Fatalf("lock helper = %v, want %v", got, want)
	}
}
