package filing

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type f5dStubRow struct {
	scan func(...any) error
}

func (r f5dStubRow) Scan(dest ...any) error {
	return r.scan(dest...)
}

func f5dErrorRow(err error) pgx.Row {
	return f5dStubRow{scan: func(...any) error { return err }}
}

func f5dStringRow(value string) pgx.Row {
	return f5dStubRow{scan: func(dest ...any) error {
		*(dest[0].(*string)) = value
		return nil
	}}
}

func f5dKindPriorRow(kind string, prior int) pgx.Row {
	return f5dStubRow{scan: func(dest ...any) error {
		*(dest[0].(*string)) = kind
		*(dest[1].(*int)) = prior
		return nil
	}}
}

func f5dVersionContentRow(code, content string) pgx.Row {
	return f5dStubRow{scan: func(dest ...any) error {
		*(dest[0].(*string)) = code
		*(dest[1].(*int)) = 1
		*(dest[2].(*json.RawMessage)) = json.RawMessage(content)
		return nil
	}}
}

func f5dTaxReturnRow(standing, latest, revision int) pgx.Row {
	return f5dStubRow{scan: func(dest ...any) error {
		*(dest[0].(*int)) = standing
		*(dest[1].(*int)) = latest
		*(dest[2].(*int)) = revision
		for index := 3; index < 7; index++ {
			*(dest[index].(*string)) = ""
		}
		return nil
	}}
}

type f5dStubQueryer struct {
	rows  []pgx.Row
	calls int
}

func (q *f5dStubQueryer) QueryRow(context.Context, string, ...any) pgx.Row {
	q.calls++
	if q.calls <= len(q.rows) {
		return q.rows[q.calls-1]
	}
	return f5dErrorRow(pgx.ErrNoRows)
}

func TestF5dReturnDecisionRecordMissingAndQueryFailure(t *testing.T) {
	t.Parallel()
	notFound := &f1sStubTx{queryRow: func(int) pgx.Row {
		return f5dErrorRow(pgx.ErrNoRows)
	}}
	if _, err := loadReturnDecisionRecord(t.Context(), notFound, "return-missing"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing return error = %v, want not found", err)
	}
	failed := errors.New("return query failed")
	queryErr := &f1sStubTx{queryRow: func(int) pgx.Row {
		return f5dErrorRow(failed)
	}}
	if _, err := loadReturnDecisionRecord(t.Context(), queryErr, "return-1"); !errors.Is(err, failed) {
		t.Fatalf("return query error = %v, want %v", err, failed)
	}
	missingObligation := &f1sStubTx{queryRow: func(call int) pgx.Row {
		if call == 1 {
			return f5dStringRow("ob-missing")
		}
		return f5dErrorRow(pgx.ErrNoRows)
	}}
	if _, err := loadReturnDecisionRecord(t.Context(), missingObligation, "return-1"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing obligation error = %v, want not found", err)
	}
	obligationErr := errors.New("obligation query failed")
	secondQueryFails := &f1sStubTx{queryRow: func(call int) pgx.Row {
		if call == 1 {
			return f5dStringRow("ob-1")
		}
		return f5dErrorRow(obligationErr)
	}}
	if _, err := loadReturnDecisionRecord(t.Context(), secondQueryFails, "return-1"); !errors.Is(err, obligationErr) {
		t.Fatalf("obligation query error = %v, want %v", err, obligationErr)
	}
}

func TestF5dOfficerRevisionSubjectRefusesMissingVersionAndErrors(t *testing.T) {
	t.Parallel()
	payload := OfficerRevisionPayload{Version: 1, VersionRevision: 4}
	req := Request{Reference: "request-1", SubjectReference: "return-1"}
	for _, tc := range []struct {
		name string
		tx   *f1sStubTx
		code domain.Code
	}{
		{"missing return", &f1sStubTx{queryRow: func(int) pgx.Row {
			return f5dErrorRow(pgx.ErrNoRows)
		}}, ""},
		{"missing standing version", &f1sStubTx{queryRow: func(call int) pgx.Row {
			if call == 1 {
				return f5dTaxReturnRow(1, 1, 2)
			}
			return f5dErrorRow(pgx.ErrNoRows)
		}}, domain.ReasonRequestChanged},
	} {
		_, err := loadOfficerRevisionSubject(t.Context(), tc.tx, req, payload)
		if err == nil {
			t.Fatalf("%s: accepted malformed subject", tc.name)
		}
		if tc.code != "" && conflictReason(err) != tc.code {
			t.Fatalf("%s: reason = %q, want %q", tc.name, conflictReason(err), tc.code)
		}
	}
	readErr := errors.New("return lock failed")
	if _, err := loadOfficerRevisionSubject(t.Context(),
		&f1sStubTx{queryRow: func(int) pgx.Row { return f5dErrorRow(readErr) }},
		req, payload); !errors.Is(err, readErr) {
		t.Fatalf("return lock error = %v, want %v", err, readErr)
	}
	standingErr := errors.New("standing version lock failed")
	if _, err := loadOfficerRevisionSubject(t.Context(),
		&f1sStubTx{queryRow: func(call int) pgx.Row {
			if call == 1 {
				return f5dTaxReturnRow(1, 1, 2)
			}
			return f5dErrorRow(standingErr)
		}}, req, payload); !errors.Is(err, standingErr) {
		t.Fatalf("standing lock error = %v, want %v", err, standingErr)
	}
	if _, err := decodeOfficerRevisionPayload(Request{Reference: "request-1",
		Payload: []byte("{")}); err == nil {
		t.Fatal("malformed officer revision payload accepted")
	}
}

func TestF5dApplyOfficerRevisionApprovalRejectsBadDefinitionAndContent(t *testing.T) {
	t.Parallel()
	s := &RequestService{pack: f2gInternalPack(t)}
	missingDefinition := officerRevisionSubject{
		returnRef: "return-1", standingVersion: 1, latestVersionNo: 1,
		standing: revisionStandingVersion{
			definitionCode: "vat_monthly", definitionVersion: 99,
			channel: ReturnChannelAPI,
		},
	}
	if _, err := s.applyOfficerRevisionApproval(t.Context(), nil,
		&decisionContext{}, missingDefinition); err == nil {
		t.Fatal("missing definition accepted")
	}
	badContent := missingDefinition
	badContent.standing.definitionVersion = 1
	badContent.payload = OfficerRevisionPayload{Content: ReturnDraftContent{
		Fields: map[string]json.RawMessage{
			"box_03_input_vat": json.RawMessage(`"abc"`),
		},
	}}
	if _, err := s.applyOfficerRevisionApproval(t.Context(), nil,
		&decisionContext{}, badContent); err == nil {
		t.Fatal("malformed proposed content accepted")
	}
}

func TestF5dOfficerRevisionDifferencesAndComparisonErrors(t *testing.T) {
	t.Parallel()
	s := &RequestService{pack: f2gInternalPack(t)}
	validView := RequestView{Reference: "request-1"}
	for _, body := range []string{"{", `{"version":0}`} {
		if _, err := s.withOfficerRevisionDifferences(t.Context(), &f5dStubQueryer{},
			Request{Reference: "request-1", Payload: []byte(body)}, validView); err == nil {
			t.Fatalf("payload %q accepted", body)
		}
	}
	loadErr := errors.New("version load failed")
	if _, err := s.withOfficerRevisionDifferences(t.Context(), &f5dStubQueryer{
		rows: []pgx.Row{f5dErrorRow(loadErr)},
	}, Request{Reference: "request-1", Payload: []byte(
		`{"version":1,"content":{"fields":{}}}`)}, validView); !errors.Is(err, loadErr) {
		t.Fatalf("load error = %v, want %v", err, loadErr)
	}
	standing := `{"fields":{"box_01_std_sales":25000000,"box_02_output_vat":2500000,` +
		`"box_03_input_vat":900000,"box_04_import_vat":100000,` +
		`"box_05_net_tax_due":1500000},"nil":false}`
	compareFails := &f5dStubQueryer{rows: []pgx.Row{
		f5dVersionContentRow("vat_monthly", standing),
	}}
	if _, err := s.withOfficerRevisionDifferences(t.Context(), compareFails,
		Request{Reference: "request-1", Payload: []byte(
			`{"version":1,"content":{"fields":{"box_03_input_vat":"not-money"}}}`)},
		validView); err == nil {
		t.Fatal("non-money proposed value accepted for comparison")
	}
	definePair := []struct {
		name string
		row  func() pgx.Row
	}{
		{"no version", func() pgx.Row { return f5dErrorRow(pgx.ErrNoRows) }},
		{"query failure", func() pgx.Row { return f5dErrorRow(errors.New("boom")) }},
		{"missing definition", func() pgx.Row {
			return f5dVersionContentRow("missing", "{}")
		}},
		{"malformed content", func() pgx.Row {
			return f5dVersionContentRow("vat_monthly", "{")
		}},
	}
	for _, tc := range definePair {
		q := &f5dStubQueryer{rows: []pgx.Row{tc.row()}}
		if _, _, err := loadComparisonVersionContent(t.Context(), q,
			s.pack, "return-1", 1); err == nil {
			t.Fatalf("%s: comparison version accepted", tc.name)
		}
	}
	if _, _, err := loadComparisonVersionContent(t.Context(), nil,
		s.pack, "return-1", 1); err == nil {
		t.Fatal("nil queryer accepted")
	}
}

func TestF5dRevisionNoticeHelpersCoverEdgeCases(t *testing.T) {
	t.Parallel()
	pack := f2gInternalPack(t)
	if _, _, err := revisionVersionChanges(t.Context(), &f5dStubQueryer{}, pack,
		"return-1", 0, 2); err == nil {
		t.Fatal("revision without prior version accepted")
	}
	standing := `{"fields":{"box_01_std_sales":25000000,"box_02_output_vat":2500000,` +
		`"box_03_input_vat":900000,"box_04_import_vat":100000,` +
		`"box_05_net_tax_due":1500000},"nil":false}`
	for _, rows := range [][]pgx.Row{
		{f5dErrorRow(pgx.ErrNoRows)},
		{f5dVersionContentRow("vat_monthly", standing)},
	} {
		q := &f5dStubQueryer{rows: rows}
		if _, _, err := revisionVersionChanges(t.Context(), q, pack,
			"return-1", 1, 2); err == nil {
			t.Fatal("revision changes accepted a failed version load")
		}
	}
	if _, _, err := loadPostedVersionFacts(t.Context(),
		&f5dStubQueryer{rows: []pgx.Row{f5dErrorRow(pgx.ErrNoRows)}},
		"return-1", 2); err == nil {
		t.Fatal("missing posted version facts accepted")
	}
	handoff := handoffAcknowledgementRecord{
		returnRef: "return-1", registrationReference: "typereg-1",
	}
	at := time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC)
	factsFail := &f1sStubTx{queryRow: func(int) pgx.Row {
		return f5dErrorRow(pgx.ErrNoRows)
	}}
	if err := publishFilingRevisionNoticeIfNeeded(t.Context(), factsFail, pack,
		handoff, 2, at); err == nil {
		t.Fatal("missing posted version accepted by notice publisher")
	}
	noPrior := &f1sStubTx{queryRow: func(call int) pgx.Row {
		if call == 1 {
			return f5dKindPriorRow(ReturnKindOfficerRevision, 0)
		}
		return f5dErrorRow(errors.New("unexpected query"))
	}}
	if err := publishFilingRevisionNoticeIfNeeded(t.Context(), noPrior, pack,
		handoff, 2, at); err == nil {
		t.Fatal("officer revision notice with no prior version accepted")
	}
	for _, raw := range []json.RawMessage{nil, json.RawMessage(`"text"`),
		json.RawMessage(`true`)} {
		if got := revisionWireText(raw); got == "" {
			t.Fatalf("revisionWireText(%s) returned empty", raw)
		}
	}
	if got := revisionWireText(nil); got != "null" {
		t.Fatalf("revisionWireText(nil) = %q, want null", got)
	}
}

func TestF5dStaffRequestAssignmentAndScopeErrors(t *testing.T) {
	t.Parallel()
	s := &RequestService{}
	office, segment, found, err := s.staffRequestAssignment(t.Context(), nil,
		Request{SubjectKind: RequestSubjectPaperDocument})
	if err != nil || found || office != "" || segment != "" {
		t.Fatalf("unknown subject assignment = %q %q %v %v",
			office, segment, found, err)
	}
	failErr := errors.New("assignment failed")
	missing := func() *f5dStubQueryer {
		return &f5dStubQueryer{rows: []pgx.Row{f5dErrorRow(pgx.ErrNoRows)}}
	}
	failed := func() *f5dStubQueryer {
		return &f5dStubQueryer{rows: []pgx.Row{f5dErrorRow(failErr)}}
	}
	if _, _, found, err := s.requestObligationAssignment(t.Context(), missing(), "ob-1"); err != nil || found {
		t.Fatalf("missing obligation = %v, %v; want not found", found, err)
	}
	if _, _, _, err := s.requestObligationAssignment(t.Context(), failed(), "ob-1"); !errors.Is(err, failErr) {
		t.Fatalf("obligation failure = %v, want %v", err, failErr)
	}
	if _, _, found, err := s.requestReturnAssignment(t.Context(), missing(), "return-1"); err != nil || found {
		t.Fatalf("missing return = %v, %v; want not found", found, err)
	}
	if _, _, _, err := s.requestReturnAssignment(t.Context(), failed(), "return-1"); !errors.Is(err, failErr) {
		t.Fatalf("return failure = %v, want %v", err, failErr)
	}
}
