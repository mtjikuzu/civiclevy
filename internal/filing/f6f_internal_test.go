package filing

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

type f6fScanRow struct {
	values []any
	err    error
}

func (r f6fScanRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	for i, target := range dest {
		if i >= len(r.values) {
			return fmt.Errorf("missing stub value %d", i)
		}
		if err := f6fAssignScanValue(target, r.values[i]); err != nil {
			return err
		}
	}
	return nil
}

func f6fAssignScanValue(target, value any) error {
	switch d := target.(type) {
	case *string:
		return f6fAssignString(d, value)
	case *int:
		return f6fAssignInt(d, value)
	case *int64:
		return f6fAssignInt64(d, value)
	case *json.RawMessage:
		return f6fAssignRawJSON(d, value)
	default:
		return fmt.Errorf("unsupported stub destination %T", target)
	}
}

func f6fAssignString(dest *string, value any) error {
	typed, ok := value.(string)
	if !ok {
		return errors.New("stub value is not a string")
	}
	*dest = typed
	return nil
}

func f6fAssignInt(dest *int, value any) error {
	typed, ok := value.(int)
	if !ok {
		return errors.New("stub value is not an int")
	}
	*dest = typed
	return nil
}

func f6fAssignInt64(dest *int64, value any) error {
	typed, ok := value.(int64)
	if !ok {
		return errors.New("stub value is not an int64")
	}
	*dest = typed
	return nil
}

func f6fAssignRawJSON(dest *json.RawMessage, value any) error {
	typed, ok := value.([]byte)
	if !ok {
		return errors.New("stub value is not raw json")
	}
	*dest = append(json.RawMessage(nil), typed...)
	return nil
}

func f6fDecisionFixture() decisionContext {
	return decisionContext{
		req: Request{Reference: "request-1", Reason: "Estimate"},
		record: obligationRecord{
			Obligation: Obligation{Reference: "ob-1", RegistrationReference: "typereg-1"},
		},
		actor: auth.Principal{ID: "principal-manager-1"},
		now:   time.Date(2027, 5, 22, 12, 0, 0, 0, time.UTC),
		day:   "2027-05-22",
	}
}

func TestF6fPublishDeemedAssessmentApprovedPropagatesFailures(t *testing.T) {
	t.Parallel()
	d := f6fDecisionFixture()
	cases := []struct {
		name     string
		queryRow func(int) pgx.Row
		exec     func(int) (pgconn.CommandTag, error)
	}{
		{"revision failure", func(int) pgx.Row {
			return f6fScanRow{err: errors.New("revision failed")}
		}, nil},
		{"sequence failure", func(call int) pgx.Row {
			if call == 1 {
				return f3gStubRow{value: 1}
			}
			return f6fScanRow{err: errors.New("sequence failed")}
		}, nil},
		{"build failure", func(call int) pgx.Row {
			if call == 1 {
				return f3gStubRow{value: 1}
			}
			return f3gStubRow{value: 0}
		}, nil},
		{"append failure", func(int) pgx.Row {
			return f3gStubRow{value: 1}
		}, func(int) (pgconn.CommandTag, error) {
			return pgconn.CommandTag{}, errors.New("append failed")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tx := &f1sStubTx{queryRow: tc.queryRow, exec: tc.exec}
			if err := publishDeemedAssessmentApproved(t.Context(), tx, &d, 1); err == nil {
				t.Fatal("publishDeemedAssessmentApproved succeeded, want error")
			}
		})
	}
}

func TestF6fDeemedVersionContentErrors(t *testing.T) {
	t.Parallel()
	svc := &RequestService{pack: f2gInternalPack(t)}
	valid := obligationRecord{Obligation: Obligation{
		ReturnType: "vat_monthly", PeriodStart: "2027-01-01",
	}}
	if _, err := svc.deemedVersionContent(
		obligationRecord{Obligation: Obligation{ReturnType: "missing", PeriodStart: "2027-01-01"}},
		deemedAssessmentRecord{}); err == nil {
		t.Fatal("deemedVersionContent without definition succeeded")
	}
	if _, err := svc.deemedVersionContent(valid, deemedAssessmentRecord{
		Content: json.RawMessage("{"),
	}); err == nil {
		t.Fatal("deemedVersionContent accepted malformed content")
	}
	if _, err := svc.deemedVersionContent(valid, deemedAssessmentRecord{
		Request: "request-1",
		Content: json.RawMessage(`{"fields":{"box_01_std_sales":"abc"}}`),
	}); err == nil {
		t.Fatal("deemedVersionContent accepted invalid money")
	}
}

func TestF6fLockOrCreateDeemedReturnBranches(t *testing.T) {
	t.Parallel()
	rec := obligationRecord{Obligation: Obligation{
		Reference: "ob-1", RegistrationReference: "typereg-1", ReturnType: "vat_monthly",
	}}
	t.Run("lock failure", func(t *testing.T) {
		t.Parallel()
		tx := &f1sStubTx{queryRow: func(int) pgx.Row {
			return f6fScanRow{err: errors.New("lock failed")}
		}}
		if _, _, _, err := lockOrCreateDeemedReturn(t.Context(), tx, rec); err == nil {
			t.Fatal("lockOrCreateDeemedReturn lock failure succeeded")
		}
	})
	t.Run("existing return", func(t *testing.T) {
		t.Parallel()
		tx := &f1sStubTx{queryRow: func(int) pgx.Row {
			return f6fScanRow{values: []any{"return-1", 1, 2}}
		}}
		ref, standing, latest, err := lockOrCreateDeemedReturn(t.Context(), tx, rec)
		if err != nil || ref != "return-1" || standing != 1 || latest != 2 {
			t.Fatalf("lockOrCreateDeemedReturn existing = %q/%d/%d, %v",
				ref, standing, latest, err)
		}
	})
	t.Run("create failure", func(t *testing.T) {
		t.Parallel()
		tx := &f1sStubTx{
			queryRow: func(int) pgx.Row { return f6fScanRow{err: pgx.ErrNoRows} },
			exec: func(int) (pgconn.CommandTag, error) {
				return pgconn.CommandTag{}, errors.New("insert failed")
			},
		}
		if _, _, _, err := lockOrCreateDeemedReturn(t.Context(), tx, rec); err == nil {
			t.Fatal("lockOrCreateDeemedReturn create failure succeeded")
		}
	})
}

func TestF6fInsertDeemedReturnVersionErrors(t *testing.T) {
	t.Parallel()
	d := f6fDecisionFixture()
	resolved := deemedVersionContent{
		definition: countrypack.ReturnDefinition{ReturnType: "vat_monthly", Version: 1},
		content:    []byte(`{}`),
		digest:     strings.Repeat("a", 64),
	}
	cases := []struct {
		name     string
		exec     func(int) (pgconn.CommandTag, error)
		queryRow func(int) pgx.Row
	}{
		{"insert failure", func(int) (pgconn.CommandTag, error) {
			return pgconn.CommandTag{}, errors.New("insert failed")
		}, nil},
		{"history query failure", nil, func(int) pgx.Row {
			return f6fScanRow{err: errors.New("sequence failed")}
		}},
		{"advance failure", func(call int) (pgconn.CommandTag, error) {
			if call == 3 {
				return pgconn.CommandTag{}, errors.New("advance failed")
			}
			return pgconn.NewCommandTag("UPDATE 1"), nil
		}, nil},
		{"advance missing return", func(call int) (pgconn.CommandTag, error) {
			if call == 3 {
				return pgconn.NewCommandTag("UPDATE 0"), nil
			}
			return pgconn.NewCommandTag("UPDATE 1"), nil
		}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tx := &f1sStubTx{exec: tc.exec, queryRow: tc.queryRow}
			if tc.queryRow == nil {
				tx.queryRow = func(int) pgx.Row { return f3gStubRow{value: 1} }
			}
			if err := insertDeemedReturnVersion(t.Context(), tx, &d, resolved,
				"return-1", 1, 0); err == nil {
				t.Fatal("insertDeemedReturnVersion succeeded, want error")
			}
		})
	}
}

func TestF6fLoadDeemedDecisionRecordErrors(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		err  error
	}{
		{"missing estimate row", pgx.ErrNoRows},
		{"query failure", errors.New("query failed")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tx := &f1sStubTx{queryRow: func(int) pgx.Row {
				return f6fScanRow{err: tc.err}
			}}
			if _, err := loadDeemedDecisionRecord(t.Context(), tx, "request-1"); err == nil {
				t.Fatal("loadDeemedDecisionRecord succeeded, want error")
			}
		})
	}
}

func TestF6fApplyDeemedApprovalLoadFailure(t *testing.T) {
	t.Parallel()
	d := f6fDecisionFixture()
	svc := &RequestService{pack: f2gInternalPack(t)}
	tx := &f1sStubTx{queryRow: func(int) pgx.Row {
		return f6fScanRow{err: errors.New("load failed")}
	}}
	if err := svc.applyDeemedAssessmentApproval(t.Context(), tx, &d); err == nil {
		t.Fatal("applyDeemedAssessmentApproval load failure succeeded")
	}
}

func TestF6fCheckDeemedAssessmentSubjectErrors(t *testing.T) {
	t.Parallel()
	pack := f2gInternalPack(t)
	svc := &RequestService{pack: pack}
	d := f6fDecisionFixture()
	d.req.SubjectRevision = 1
	d.record.ViewState = ViewReady
	d.record.Obligation = Obligation{
		Reference: "ob-1", RegistrationReference: "typereg-1",
		ReturnType: "vat_monthly", PeriodStart: "2027-01-01",
		State: ObligationOverdue, Revision: 2, EffectiveDueDate: "2027-02-20",
	}
	d.record.TaxType = "vat"
	d.record.Segment = "small"
	t.Run("load failure", func(t *testing.T) {
		t.Parallel()
		tx := &f1sStubTx{queryRow: func(int) pgx.Row {
			return f6fScanRow{err: errors.New("load failed")}
		}}
		if err := svc.checkDeemedAssessmentSubject(t.Context(), tx, d); err == nil {
			t.Fatal("checkDeemedAssessmentSubject load failure succeeded")
		}
	})
	t.Run("clock revision query failure", func(t *testing.T) {
		t.Parallel()
		tx := &f1sStubTx{queryRow: func(call int) pgx.Row {
			if call == 1 {
				return f6fScanRow{values: []any{
					"request-1", "ob-1", "prior_period", "", 0,
					[]byte(`{"fields":{}}`), 0,
				}}
			}
			return f6fScanRow{err: errors.New("history failed")}
		}}
		if err := svc.checkDeemedAssessmentSubject(t.Context(), tx, d); err == nil {
			t.Fatal("checkDeemedAssessmentSubject history failure succeeded")
		}
	})
}

func TestF6fReturnVersionKindErrors(t *testing.T) {
	t.Parallel()
	for _, err := range []error{pgx.ErrNoRows, errors.New("query failed")} {
		tx := &f1sStubTx{queryRow: func(int) pgx.Row { return f6fScanRow{err: err} }}
		if _, gotErr := returnVersionKind(t.Context(), tx, "return-1", 1); gotErr == nil {
			t.Fatalf("returnVersionKind error = %v, want error", gotErr)
		}
	}
}

type f6fNoticeFailure struct {
	errAt        int
	currency     string
	sequenceZero bool
	appendErr    bool
}

func (c f6fNoticeFailure) queryRow(call int) pgx.Row {
	if c.errAt == call {
		return f6fScanRow{err: errors.New("query failed")}
	}
	switch call {
	case 1:
		return f6fScanRow{values: []any{
			"ob-1", "vat_monthly", "2027-01-01", "2027-02-01", "taxpayer-1",
			int64(5000000), int64(5000000), c.currency, "2027-02-20",
		}}
	case 2:
		return f6fScanRow{values: []any{"notice-000001"}}
	case 3:
		return f6fScanRow{values: []any{1}}
	case 4:
		if c.sequenceZero {
			return f6fScanRow{values: []any{0}}
		}
		return f6fScanRow{values: []any{1}}
	default:
		return f6fScanRow{values: []any{1}}
	}
}

func TestF6fPublishDeemedAssessmentNoticeErrors(t *testing.T) {
	t.Parallel()
	pack := f2gInternalPack(t)
	handoff := handoffAcknowledgementRecord{
		returnRef: "return-1", registrationReference: "typereg-1",
	}
	at := time.Date(2027, 5, 22, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		fail f6fNoticeFailure
	}{
		{"load failure", f6fNoticeFailure{errAt: 1, currency: "example"}},
		{"money failure", f6fNoticeFailure{currency: ""}},
		{"notice number failure", f6fNoticeFailure{errAt: 2, currency: "example"}},
		{"revision failure", f6fNoticeFailure{errAt: 3, currency: "example"}},
		{"sequence failure", f6fNoticeFailure{errAt: 4, currency: "example"}},
		{"build failure", f6fNoticeFailure{currency: "example", sequenceZero: true}},
		{"append failure", f6fNoticeFailure{currency: "example", appendErr: true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tx := &f1sStubTx{queryRow: tc.fail.queryRow}
			if tc.fail.appendErr {
				tx.exec = func(int) (pgconn.CommandTag, error) {
					return pgconn.CommandTag{}, errors.New("append failed")
				}
			}
			if err := publishFilingDeemedAssessmentNotice(t.Context(), tx, pack,
				handoff, 1, at); err == nil {
				t.Fatal("publishFilingDeemedAssessmentNotice succeeded, want error")
			}
		})
	}
}
