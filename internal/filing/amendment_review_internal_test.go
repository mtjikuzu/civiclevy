package filing

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func f2mAssign(dest any, value any) error {
	switch pointer := dest.(type) {
	case *string:
		text, ok := value.(string)
		if !ok {
			return fmt.Errorf("value %T is not string", value)
		}
		*pointer = text
	case *int:
		number, ok := value.(int)
		if !ok {
			return fmt.Errorf("value %T is not int", value)
		}
		*pointer = number
	case *bool:
		flag, ok := value.(bool)
		if !ok {
			return fmt.Errorf("value %T is not bool", value)
		}
		*pointer = flag
	case *[]byte:
		data, ok := value.([]byte)
		if !ok {
			return fmt.Errorf("value %T is not []byte", value)
		}
		*pointer = data
	case *json.RawMessage:
		data, ok := value.([]byte)
		if !ok {
			return fmt.Errorf("value %T is not json.RawMessage data", value)
		}
		*pointer = json.RawMessage(data)
	default:
		return fmt.Errorf("unexpected scan destination %T", dest)
	}
	return nil
}

type f2mInternalRow struct {
	err    error
	values []any
}

func (r f2mInternalRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) != len(r.values) {
		return fmt.Errorf("scan destinations %d, values %d", len(dest), len(r.values))
	}
	for i := range dest {
		if err := f2mAssign(dest[i], r.values[i]); err != nil {
			return err
		}
	}
	return nil
}

func f2mInternalVersionRow(record amendmentReviewVersionRecord) f2mInternalRow {
	return f2mInternalRow{values: []any{
		record.returnRef, record.versionNo, record.kind, record.priorVersion,
		record.state, record.revision, record.definitionCode,
		record.definitionVersion, []byte(record.content), record.nilReturn,
		record.submittedBy, record.reason,
	}}
}

func f2mInternalPriorRow(record amendmentReviewPriorRecord) f2mInternalRow {
	return f2mInternalRow{values: []any{
		record.versionNo, record.definitionCode, record.definitionVersion,
		[]byte(record.content),
	}}
}

func f2mInternalTx(rows ...func(int) pgx.Row) *f1sStubTx {
	return &f1sStubTx{queryRow: func(call int) pgx.Row {
		if call <= len(rows) {
			return rows[call-1](call)
		}
		return f2mInternalRow{err: pgx.ErrNoRows}
	}}
}

func f2mInternalRowFunc(row pgx.Row) func(int) pgx.Row {
	return func(int) pgx.Row { return row }
}

func f2mInternalErrorRow(err error) func(int) pgx.Row {
	return func(int) pgx.Row { return f2mInternalRow{err: err} }
}

func TestF2mAmendmentReviewLoadersPropagateErrors(t *testing.T) {
	t.Parallel()
	queryErr := errors.New("query failed")
	failing := func() *f1sStubTx {
		return f2mInternalTx(f2mInternalErrorRow(queryErr))
	}
	missing := func() *f1sStubTx {
		return f2mInternalTx(f2mInternalRowFunc(f2mInternalRow{err: pgx.ErrNoRows}))
	}
	if _, _, err := loadAmendmentReviewVersion(t.Context(), failing(), "return-1", 2); !errors.Is(err, queryErr) {
		t.Fatalf("loadAmendmentReviewVersion error = %v, want %v", err, queryErr)
	}
	if _, found, err := loadAmendmentReviewVersion(t.Context(), missing(), "return-1", 2); err != nil || found {
		t.Fatalf("loadAmendmentReviewVersion missing = found %v err %v, want false nil",
			found, err)
	}
	if _, err := loadAmendmentReviewPriorVersion(t.Context(), failing(), "return-1", 2); !errors.Is(err, queryErr) {
		t.Fatalf("loadAmendmentReviewPriorVersion error = %v, want %v", err, queryErr)
	}
	if _, err := loadAmendmentReviewPriorVersion(t.Context(), missing(), "return-1", 2); err == nil {
		t.Fatal("loadAmendmentReviewPriorVersion missing succeeded")
	}
	if _, _, err := loadAmendmentReviewSubject(t.Context(), failing(), "return-1"); !errors.Is(err, queryErr) {
		t.Fatalf("loadAmendmentReviewSubject error = %v, want %v", err, queryErr)
	}
	if _, _, err := loadAmendmentReviewSubject(t.Context(), missing(), "return-1"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("loadAmendmentReviewSubject missing error = %v, want not found", err)
	}
	subject := f2mInternalTx(f2mInternalRowFunc(f2mInternalRow{values: []any{0, "A"}}))
	revision, office, err := loadAmendmentReviewSubject(t.Context(), subject, "return-1")
	if err != nil || revision != 1 || office != "A" {
		t.Fatalf("loadAmendmentReviewSubject = rev %d office %q err %v", revision, office, err)
	}
	if _, err := obligationReferenceForReturn(t.Context(), failing(), "return-1"); !errors.Is(err, queryErr) {
		t.Fatalf("obligationReferenceForReturn error = %v, want %v", err, queryErr)
	}
	if _, err := obligationReferenceForReturn(t.Context(), missing(), "return-1"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("obligationReferenceForReturn missing error = %v, want not found", err)
	}
	if _, err := decodeAmendmentReviewPayload(Request{Reference: "r", Payload: []byte("{")}); err == nil {
		t.Fatal("decodeAmendmentReviewPayload invalid json succeeded")
	}
}

func TestF2mAmendmentReviewTaxDueAndPayloadErrors(t *testing.T) {
	t.Parallel()
	pack := f2gInternalPack(t)
	if _, err := amendmentTaxDueMinor(pack,
		countrypack.ReturnDefinition{}, ReturnVersionContent{}); err == nil {
		t.Fatal("amendmentTaxDueMinor empty tax due field succeeded")
	}
	if _, err := amendmentTaxDueMinor(pack,
		countrypack.ReturnDefinition{TaxDueField: "box_05_net_tax_due"},
		ReturnVersionContent{}); err == nil {
		t.Fatal("amendmentTaxDueMinor missing field succeeded")
	}
	if _, err := amendmentTaxDueMinor(pack,
		countrypack.ReturnDefinition{TaxDueField: "box_05_net_tax_due"},
		ReturnVersionContent{Fields: map[string]json.RawMessage{
			"box_05_net_tax_due": json.RawMessage(`"bad"`),
		}}); err == nil {
		t.Fatal("amendmentTaxDueMinor bad money succeeded")
	}
	amount, err := amendmentTaxDueMinor(pack,
		countrypack.ReturnDefinition{TaxDueField: "box_05_net_tax_due"},
		ReturnVersionContent{Fields: map[string]json.RawMessage{
			"box_05_net_tax_due": json.RawMessage(`"42500.00"`),
		}})
	if err != nil || amount != 4250000 {
		t.Fatalf("amendmentTaxDueMinor valid = %d, %v; want 4250000", amount, err)
	}

	baseRecord := amendmentReviewVersionRecord{
		returnRef: "return-1", versionNo: 2, kind: ReturnKindTaxpayerAmendment,
		priorVersion: 1, definitionCode: "vat_monthly", definitionVersion: 1,
		content: json.RawMessage(`{"fields":{"box_05_net_tax_due":3050000},"nil":false}`),
	}
	priorOK := amendmentReviewPriorRecord{
		versionNo: 1, definitionCode: "vat_monthly", definitionVersion: 1,
		content: json.RawMessage(`{"fields":{"box_05_net_tax_due":4250000},"nil":false}`),
	}
	emptyPrior := priorOK
	emptyPrior.content = json.RawMessage(`{"fields":{},"nil":false}`)
	emptyRecord := baseRecord
	emptyRecord.content = json.RawMessage(`{"fields":{},"nil":false}`)

	if _, needed, err := amendmentReviewPayloadFor(t.Context(), &f1sStubTx{},
		pack, amendmentReviewVersionRecord{kind: ReturnKindOriginal}); err != nil || needed {
		t.Fatalf("original kind payload = needed %v err %v, want false nil", needed, err)
	}
	if _, _, err := amendmentReviewPayloadFor(t.Context(), &f1sStubTx{}, nil,
		baseRecord); err == nil {
		t.Fatal("nil pack payload succeeded")
	}
	if _, _, err := amendmentReviewPayloadFor(t.Context(),
		f2mInternalTx(f2mInternalErrorRow(errors.New("prior"))), pack, baseRecord); err == nil {
		t.Fatal("prior load failure payload succeeded")
	}

	missingNewDef := baseRecord
	missingNewDef.definitionCode = "missing"
	if _, _, err := amendmentReviewPayloadFor(t.Context(),
		f2mInternalTx(f2mInternalRowFunc(f2mInternalPriorRow(priorOK))), pack,
		missingNewDef); err == nil {
		t.Fatal("missing new definition payload succeeded")
	}
	missingPriorDef := priorOK
	missingPriorDef.definitionCode = "missing"
	if _, _, err := amendmentReviewPayloadFor(t.Context(),
		f2mInternalTx(f2mInternalRowFunc(f2mInternalPriorRow(missingPriorDef))), pack,
		baseRecord); err == nil {
		t.Fatal("missing prior definition payload succeeded")
	}
	badPrior := priorOK
	badPrior.content = json.RawMessage("{")
	if _, _, err := amendmentReviewPayloadFor(t.Context(),
		f2mInternalTx(f2mInternalRowFunc(f2mInternalPriorRow(badPrior))), pack,
		baseRecord); err == nil {
		t.Fatal("bad prior content payload succeeded")
	}
	badNew := baseRecord
	badNew.content = json.RawMessage("{")
	if _, _, err := amendmentReviewPayloadFor(t.Context(),
		f2mInternalTx(f2mInternalRowFunc(f2mInternalPriorRow(priorOK))), pack,
		badNew); err == nil {
		t.Fatal("bad new content payload succeeded")
	}
	if _, _, err := amendmentReviewPayloadFor(t.Context(),
		f2mInternalTx(f2mInternalRowFunc(f2mInternalPriorRow(emptyPrior))), pack,
		baseRecord); err == nil {
		t.Fatal("missing prior tax due payload succeeded")
	}
	if _, _, err := amendmentReviewPayloadFor(t.Context(),
		f2mInternalTx(f2mInternalRowFunc(f2mInternalPriorRow(priorOK))), pack,
		emptyRecord); err == nil {
		t.Fatal("missing amendment tax due payload succeeded")
	}
	badThreshold := *pack
	badThreshold.Filing.Amendments.Review.DecreaseAbove = f2mStringPtr("bad")
	if _, _, err := amendmentReviewPayloadFor(t.Context(),
		f2mInternalTx(f2mInternalRowFunc(f2mInternalPriorRow(priorOK))), &badThreshold,
		baseRecord); err == nil {
		t.Fatal("bad review threshold payload succeeded")
	}
}

func f2mStringPtr(text string) *string { return &text }

func TestF2mAmendmentReviewTransitionAndApplyErrors(t *testing.T) {
	t.Parallel()
	record := amendmentReviewVersionRecord{
		returnRef: "return-1", versionNo: 2, kind: ReturnKindTaxpayerAmendment,
		priorVersion: 1, state: ReturnStateSubmitted, revision: 1,
		definitionCode: "vat_monthly", definitionVersion: 1,
		content:     json.RawMessage(`{"fields":{"box_05_net_tax_due":3050000},"nil":false}`),
		submittedBy: "owner", reason: "reason",
	}
	now := time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC)
	if _, err := transitionAmendmentReviewVersion(t.Context(),
		f2mInternalTx(f2mInternalRowFunc(f2mInternalRow{err: pgx.ErrNoRows})), record,
		ReturnStateSubmitted, ReturnStateAwaitingApproval, "cause", "owner", now); err == nil {
		t.Fatal("transition no rows succeeded")
	}
	queryErr := errors.New("transition failed")
	failing := func() *f1sStubTx {
		return f2mInternalTx(f2mInternalErrorRow(queryErr))
	}
	if _, err := transitionAmendmentReviewVersion(t.Context(), failing(), record,
		ReturnStateSubmitted, ReturnStateAwaitingApproval, "cause", "owner", now); !errors.Is(err, queryErr) {
		t.Fatalf("transition query error = %v, want %v", err, queryErr)
	}
	historyErr := errors.New("history failed")
	history := f2mInternalTx(
		f2mInternalRowFunc(f2mInternalRow{values: []any{2}}),
		f2mInternalErrorRow(historyErr),
	)
	if _, err := transitionAmendmentReviewVersion(t.Context(), history, record,
		ReturnStateSubmitted, ReturnStateAwaitingApproval, "cause", "owner", now); !errors.Is(err, historyErr) {
		t.Fatalf("transition history error = %v, want %v", err, historyErr)
	}

	pack := f2gInternalPack(t)
	if _, err := applyAmendmentReviewIfNeeded(t.Context(), failing(), pack, "return-1", 2, now); !errors.Is(err, queryErr) {
		t.Fatalf("apply load error = %v, want %v", err, queryErr)
	}
	if reviewed, err := applyAmendmentReviewIfNeeded(t.Context(),
		f2mInternalTx(f2mInternalRowFunc(f2mInternalRow{err: pgx.ErrNoRows})), pack,
		"return-1", 2, now); err != nil || reviewed {
		t.Fatalf("apply missing version = reviewed %v err %v, want false nil", reviewed, err)
	}
	posted := record
	posted.state = "posted"
	if reviewed, err := applyAmendmentReviewIfNeeded(t.Context(),
		f2mInternalTx(f2mInternalRowFunc(f2mInternalVersionRow(posted))), pack,
		"return-1", 2, now); err != nil || reviewed {
		t.Fatalf("apply posted version = reviewed %v err %v, want false nil", reviewed, err)
	}
	if reviewed, err := applyAmendmentReviewIfNeeded(t.Context(),
		f2mInternalTx(f2mInternalRowFunc(f2mInternalVersionRow(record))), nil,
		"return-1", 2, now); err == nil || reviewed {
		t.Fatalf("apply nil pack = reviewed %v err %v, want error", reviewed, err)
	}
	prior := amendmentReviewPriorRecord{
		versionNo: 1, definitionCode: "vat_monthly", definitionVersion: 1,
		content: json.RawMessage(`{"fields":{"box_05_net_tax_due":4250000},"nil":false}`),
	}
	if _, err := applyAmendmentReviewIfNeeded(t.Context(), f2mInternalTx(
		f2mInternalRowFunc(f2mInternalVersionRow(record)),
		f2mInternalRowFunc(f2mInternalPriorRow(prior)),
		f2mInternalErrorRow(queryErr),
	), pack, "return-1", 2, now); !errors.Is(err, queryErr) {
		t.Fatalf("apply transition error = %v, want %v", err, queryErr)
	}
	subjectErr := errors.New("subject failed")
	if _, err := applyAmendmentReviewIfNeeded(t.Context(), f2mInternalTx(
		f2mInternalRowFunc(f2mInternalVersionRow(record)),
		f2mInternalRowFunc(f2mInternalPriorRow(prior)),
		f2mInternalRowFunc(f2mInternalRow{values: []any{2}}),
		f2mInternalRowFunc(f2mInternalRow{values: []any{1}}),
		f2mInternalErrorRow(subjectErr),
	), pack, "return-1", 2, now); !errors.Is(err, subjectErr) {
		t.Fatalf("apply subject error = %v, want %v", err, subjectErr)
	}
	insertErr := errors.New("insert failed")
	insertTx := f2mInternalTx(
		f2mInternalRowFunc(f2mInternalVersionRow(record)),
		f2mInternalRowFunc(f2mInternalPriorRow(prior)),
		f2mInternalRowFunc(f2mInternalRow{values: []any{2}}),
		f2mInternalRowFunc(f2mInternalRow{values: []any{1}}),
		f2mInternalRowFunc(f2mInternalRow{values: []any{2, "A"}}),
	)
	insertTx.exec = f1sExecFailingAt(1, insertErr)
	if _, err := applyAmendmentReviewIfNeeded(t.Context(), insertTx, pack,
		"return-1", 2, now); !errors.Is(err, insertErr) {
		t.Fatalf("apply insert error = %v, want %v", err, insertErr)
	}
	historyTx := f2mInternalTx(
		f2mInternalRowFunc(f2mInternalVersionRow(record)),
		f2mInternalRowFunc(f2mInternalPriorRow(prior)),
		f2mInternalRowFunc(f2mInternalRow{values: []any{2}}),
		f2mInternalRowFunc(f2mInternalRow{values: []any{1}}),
		f2mInternalRowFunc(f2mInternalRow{values: []any{2, "A"}}),
	)
	historyTx.exec = f1sExecFailingAt(2, historyErr)
	if _, err := applyAmendmentReviewIfNeeded(t.Context(), historyTx, pack,
		"return-1", 2, now); !errors.Is(err, historyErr) {
		t.Fatalf("apply history error = %v, want %v", err, historyErr)
	}
}

func TestF2mAmendmentReviewDecisionHelperErrors(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC)
	record := amendmentReviewVersionRecord{
		returnRef: "return-1", versionNo: 2, kind: ReturnKindTaxpayerAmendment,
		priorVersion: 1, state: ReturnStateAwaitingApproval, revision: 2,
		definitionCode: "vat_monthly", definitionVersion: 1,
		submittedBy: "owner", reason: "reason",
	}
	payload, err := json.Marshal(AmendmentReviewPayload{
		Version: 2, VersionRevision: 2, PriorVersion: 1,
		Trigger: countrypack.AmendmentReviewTriggerDecrease,
	})
	if err != nil {
		t.Fatal(err)
	}
	d := decisionContext{
		req: Request{
			Reference: "request-1", Kind: RequestKindAmendmentReview,
			SubjectKind: RequestSubjectReturn, SubjectReference: "return-1",
			State: RequestStateProposed, Revision: 1, Payload: payload,
		},
		record: obligationRecord{Obligation: Obligation{
			Reference: "ob-1", RegistrationReference: "typereg-1", ReturnType: "vat_monthly",
			PeriodStart: "2026-12-01", PeriodEnd: "2027-01-01",
		}, TaxpayerReference: "taxpayer-1"},
		actor: auth.Principal{ID: "principal-checker-a"},
		now:   now,
	}
	service := &RequestService{pack: f2gInternalPack(t)}
	queryErr := errors.New("query failed")
	badPayload := d
	badPayload.req.Payload = []byte("{")

	if err := service.rejectAmendmentReviewVersion(t.Context(), &f1sStubTx{}, badPayload,
		"no"); err == nil {
		t.Fatal("reject bad payload succeeded")
	}
	if err := service.rejectAmendmentReviewVersion(t.Context(), f2mInternalTx(
		f2mInternalErrorRow(queryErr)), d, "no"); !errors.Is(err, queryErr) {
		t.Fatalf("reject load error = %v, want %v", err, queryErr)
	}
	if err := service.rejectAmendmentReviewVersion(t.Context(), f2mInternalTx(
		f2mInternalRowFunc(f2mInternalRow{err: pgx.ErrNoRows})), d, "no"); err == nil {
		t.Fatal("reject missing version succeeded")
	}
	posted := record
	posted.state = "posted"
	if err := service.rejectAmendmentReviewVersion(t.Context(), f2mInternalTx(
		f2mInternalRowFunc(f2mInternalVersionRow(posted))), d, "no"); err == nil {
		t.Fatal("reject posted version succeeded")
	}
	if err := service.rejectAmendmentReviewVersion(t.Context(), f2mInternalTx(
		f2mInternalRowFunc(f2mInternalVersionRow(record)),
		f2mInternalErrorRow(queryErr),
	), d, "no"); !errors.Is(err, queryErr) {
		t.Fatalf("reject transition error = %v, want %v", err, queryErr)
	}
	if err := service.rejectAmendmentReviewVersion(t.Context(), f2mInternalTx(
		f2mInternalRowFunc(f2mInternalVersionRow(record)),
		f2mInternalRowFunc(f2mInternalRow{values: []any{3}}),
		f2mInternalErrorRow(queryErr),
	), d, "no"); !errors.Is(err, queryErr) {
		t.Fatalf("reject publish error = %v, want %v", err, queryErr)
	}

	if err := service.approveAmendmentReviewVersion(t.Context(), &f1sStubTx{}, &badPayload); err == nil {
		t.Fatal("approve bad payload succeeded")
	}
	if err := service.approveAmendmentReviewVersion(t.Context(), f2mInternalTx(
		f2mInternalErrorRow(queryErr)), &d); !errors.Is(err, queryErr) {
		t.Fatalf("approve load error = %v, want %v", err, queryErr)
	}
	if err := service.approveAmendmentReviewVersion(t.Context(), f2mInternalTx(
		f2mInternalRowFunc(f2mInternalVersionRow(posted))), &d); err == nil {
		t.Fatal("approve posted version succeeded")
	}
	if err := service.approveAmendmentReviewVersion(t.Context(), f2mInternalTx(
		f2mInternalRowFunc(f2mInternalVersionRow(record)),
		f2mInternalErrorRow(queryErr),
	), &d); !errors.Is(err, queryErr) {
		t.Fatalf("approve transition error = %v, want %v", err, queryErr)
	}
	if err := service.approveAmendmentReviewVersion(t.Context(), f2mInternalTx(
		f2mInternalRowFunc(f2mInternalVersionRow(record)),
		f2mInternalRowFunc(f2mInternalRow{values: []any{3}}),
		f2mInternalErrorRow(queryErr),
	), &d); !errors.Is(err, queryErr) {
		t.Fatalf("approve assessment error = %v, want %v", err, queryErr)
	}

	if err := checkAmendmentReviewSubject(t.Context(), &f1sStubTx{}, &badPayload); err == nil {
		t.Fatal("check subject bad payload succeeded")
	}
	if err := checkAmendmentReviewSubject(t.Context(), f2mInternalTx(
		f2mInternalErrorRow(queryErr)), &d); !errors.Is(err, queryErr) {
		t.Fatalf("check subject load error = %v, want %v", err, queryErr)
	}
	if err := checkAmendmentReviewSubject(t.Context(), f2mInternalTx(
		f2mInternalRowFunc(f2mInternalVersionRow(posted))), &d); err == nil {
		t.Fatal("check subject changed version succeeded")
	}

	noTaxpayer := d
	noTaxpayer.record.TaxpayerReference = ""
	if err := publishFilingRejectionNotice(t.Context(), f2mInternalTx(
		f2mInternalErrorRow(queryErr)), noTaxpayer, record, "no", 1); !errors.Is(err, queryErr) {
		t.Fatalf("notice taxpayer error = %v, want %v", err, queryErr)
	}
	if err := publishFilingRejectionNotice(t.Context(), f2mInternalTx(
		f2mInternalRowFunc(f2mInternalRow{err: pgx.ErrNoRows})),
		noTaxpayer, record, "no", 1); err == nil {
		t.Fatal("notice without taxpayer succeeded")
	}
	if err := publishFilingRejectionNotice(t.Context(), f2mInternalTx(
		f2mInternalErrorRow(queryErr)), d, record, "no", 1); !errors.Is(err, queryErr) {
		t.Fatalf("notice number error = %v, want %v", err, queryErr)
	}
	if err := publishFilingRejectionNotice(t.Context(), f2mInternalTx(
		f2mInternalRowFunc(f2mInternalRow{values: []any{"notice-000001"}}),
		f2mInternalErrorRow(queryErr),
	), d, record, "no", 1); !errors.Is(err, queryErr) {
		t.Fatalf("notice sequence error = %v, want %v", err, queryErr)
	}
	appendTx := &f1sStubTx{
		queryRow: f2mInternalTx(
			f2mInternalRowFunc(f2mInternalRow{values: []any{"notice-000001"}}),
			f2mInternalRowFunc(f2mInternalRow{values: []any{1}}),
		).queryRow,
		exec: f1sExecFailingAt(1, queryErr),
	}
	if err := publishFilingRejectionNotice(t.Context(), appendTx, d, record, "no", 1); !errors.Is(err, queryErr) {
		t.Fatalf("notice append error = %v, want %v", err, queryErr)
	}
}
