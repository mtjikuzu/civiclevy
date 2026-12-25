package filing_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

type f1oFakeSigner struct{}

func (f1oFakeSigner) SignReceipt(in filing.ReceiptSigningInput) (filing.SignedReceipt, error) {
	if in.Digest == "" || in.FiledOn == "" || in.IssuanceKey == "" {
		return filing.SignedReceipt{}, errors.New("incomplete signing input")
	}
	serial := "CLRECEIPT-" + strings.NewReplacer(":", "-", "/", "-").Replace(in.IssuanceKey)
	credential := fmt.Sprintf("signed:%s:%s:%d:%s:%s:%s:%s",
		in.Digest, in.FiledOn, in.Version, in.Taxpayer, in.ReturnType,
		in.PeriodStart, in.PeriodEnd)
	return filing.SignedReceipt{Serial: serial, Credential: credential}, nil
}

func f1oTestOptions() []filing.ReturnServiceOption {
	return []filing.ReturnServiceOption{filing.WithReceiptSigner(f1oFakeSigner{})}
}

func f1oReceiptPath(ref string, version int) string {
	return f1lVersionPath(ref, version) + "/receipt"
}

func f1oReadReceipt(t *testing.T, handler http.Handler, actor auth.Principal,
	ref string, version int,
) *httptest.ResponseRecorder {
	t.Helper()
	return f1iRequest(t, handler, actor, http.MethodGet, f1oReceiptPath(ref, version), "")
}

func f1oDecodeReceipt(t *testing.T, rec *httptest.ResponseRecorder) filing.ReturnReceiptView {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var view filing.ReturnReceiptView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode receipt: %v; body=%s", err, rec.Body.String())
	}
	return view
}

func f1oAssertReceiptMatchesVersion(t *testing.T, receipt filing.ReturnReceiptView,
	version filing.ReturnVersionView,
) {
	t.Helper()
	if receipt.Reference != "receipt-000001" || receipt.Return != version.Return ||
		receipt.Version != version.Version || receipt.Kind != filing.ReceiptKindElectronic ||
		receipt.Digest != version.Digest || receipt.FiledOn != version.FiledOn ||
		receipt.FiledAt != version.FiledAt || receipt.IssuedAt != version.FiledAt ||
		receipt.Serial != "CLRECEIPT-filing_receipt-"+version.Return+"-1" ||
		receipt.CredentialReference != "cred-"+receipt.Serial ||
		receipt.Credential != fmt.Sprintf("signed:%s:%s:1:taxpayer-000000001:vat_monthly:"+
			"2026-12-01:2027-01-01", version.Digest, version.FiledOn) ||
		receipt.PrintCount != 0 || receipt.RevokedAt != nil {
		t.Fatalf("receipt = %+v, version = %+v", receipt, version)
	}
}

func TestF1oAcceptanceIssuesSignedReceiptAndReadsItBack(t *testing.T) {
	t.Parallel()
	handler, st := f1iHandler(t)
	f1iSeedRegistration(t, st, "typereg-1")
	f1iSeedObligation(t, st, "typereg-1", "ob-1", "2026-12-01", "2027-01-01", "open")
	opened := f1lPrepareCleanDraft(t, handler)

	submitted := f1lSubmit(t, handler, f1eOwner1(), opened.Reference,
		`{"acknowledged_warnings":[]}`, "f1o-accept")
	version := f1lDecodeVersion(t, submitted, http.StatusCreated)
	if version.Receipt == nil {
		t.Fatal("submission reply has no receipt")
	}
	f1oAssertReceiptMatchesVersion(t, *version.Receipt, version)
	if got := countF1oReceipts(t, st); got != 1 {
		t.Fatalf("stored receipts = %d, want 1", got)
	}

	first := f1oDecodeReceipt(t, f1oReadReceipt(t, handler, f1eOwner1(), opened.Reference, 1))
	if !reflect.DeepEqual(first, *version.Receipt) {
		t.Fatalf("read receipt = %+v, want submission reply %+v", first, *version.Receipt)
	}
	second := f1oDecodeReceipt(t, f1oReadReceipt(t, handler, f1eOwner1(), opened.Reference, 1))
	if !reflect.DeepEqual(second, first) {
		t.Fatalf("second receipt read = %+v, want %+v", second, first)
	}
}

func TestF1oReceiptReadRefusalsAndAuthorization(t *testing.T) {
	t.Parallel()
	handler, st := f1iHandler(t)
	f1iSeedRegistration(t, st, "typereg-1")
	f1iSeedObligation(t, st, "typereg-1", "ob-1", "2026-12-01", "2027-01-01", "open")
	opened := f1lPrepareCleanDraft(t, handler)
	f1lDecodeVersion(t, f1lSubmit(t, handler, f1eOwner1(), opened.Reference,
		`{}`, "f1o-auth"), http.StatusCreated)
	before := f1lSnapshot(t, st)

	other := f1oReadReceipt(t, handler, f1eOwner2(), opened.Reference, 1)
	f1iAssertProblem(t, other, http.StatusNotFound, "", "")
	missing := f1oReadReceipt(t, handler, f1eOwner1(), opened.Reference, 2)
	f1iAssertProblem(t, missing, http.StatusNotFound, "", "")
	unknownReturn := f1oReadReceipt(t, handler, f1eOwner1(), "return-missing", 1)
	f1iAssertProblem(t, unknownReturn, http.StatusNotFound, "", "")
	badVersion := f1oReadReceipt(t, handler, f1eOwner1(), opened.Reference, 0)
	f1iAssertProblem(t, badVersion, http.StatusNotFound, "", "")
	badText := f1iRequest(t, handler, f1eOwner1(), http.MethodGet,
		f1lVersionsPath(opened.Reference)+"/abc/receipt", "")
	f1iAssertProblem(t, badText, http.StatusNotFound, "", "")
	method := f1iRequest(t, handler, f1eOwner1(), http.MethodPost,
		f1oReceiptPath(opened.Reference, 1), "")
	if method.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST receipt status = %d, want 405; body=%s", method.Code, method.Body.String())
	}
	if got := f1lSnapshot(t, st); got != before {
		t.Fatalf("refused receipt reads changed stored state: before=%s after=%s", before, got)
	}
	if _, err := st.Exec(t.Context(),
		`UPDATE registration_view SET view_state = 'bootstrapping'
		 WHERE registration_reference = 'typereg-1'`); err != nil {
		t.Fatalf("mark view bootstrapping: %v", err)
	}
	bootstrapping := f1oReadReceipt(t, handler, f1eOwner1(), opened.Reference, 1)
	f1iAssertProblem(t, bootstrapping, http.StatusConflict,
		"/registration_reference", "registration_view_not_ready")
}

func TestF1oIdempotentRetryKeepsOneReceipt(t *testing.T) {
	t.Parallel()
	handler, st := f1iHandler(t)
	f1iSeedRegistration(t, st, "typereg-1")
	f1iSeedObligation(t, st, "typereg-1", "ob-1", "2026-12-01", "2027-01-01", "open")
	opened := f1lPrepareCleanDraft(t, handler)
	body := `{"acknowledged_warnings":[]}`

	first := f1lSubmit(t, handler, f1eOwner1(), opened.Reference, body, "f1o-retry")
	version := f1lDecodeVersion(t, first, http.StatusCreated)
	second := f1lSubmit(t, handler, f1eOwner1(), opened.Reference, body, "f1o-retry")
	replay := f1lDecodeVersion(t, second, http.StatusCreated)
	if strings.TrimSpace(second.Body.String()) != strings.TrimSpace(first.Body.String()) ||
		!reflect.DeepEqual(replay.Receipt, version.Receipt) {
		t.Fatalf("idempotent replay differs: first=%s replay=%s", first.Body, second.Body)
	}
	if got := countF1oReceipts(t, st); got != 1 {
		t.Fatalf("stored receipts after retry = %d, want 1", got)
	}
}

func TestF1oRejectedSubmissionConsumesNoReceiptNumber(t *testing.T) {
	t.Parallel()
	handler, st := f1iHandler(t)
	f1iSeedRegistration(t, st, "typereg-1")
	f1iSeedObligation(t, st, "typereg-1", "ob-1", "2026-12-01", "2027-01-01", "open")
	opened := f1iOpenReturn(t, handler, "ob-1")
	f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodPut,
		f1iDraftPath(opened.Reference), f1iSaveBody(1, map[string]string{
			"box_01_std_sales": "250000.00",
		})), http.StatusOK)
	before := f1lSnapshot(t, st)
	sequenceBefore, calledBefore := f1oSequenceState(t, st)

	refused := f1lSubmit(t, handler, f1eOwner1(), opened.Reference,
		`{"acknowledged_warnings":[]}`, "f1o-invalid")
	f1iAssertProblem(t, refused, http.StatusUnprocessableEntity,
		"/fields/box_02_output_vat", "required")
	if got := f1lSnapshot(t, st); got != before {
		t.Fatalf("rejected submission changed state: before=%s after=%s", before, got)
	}
	sequenceAfter, calledAfter := f1oSequenceState(t, st)
	if sequenceAfter != sequenceBefore || calledAfter != calledBefore {
		t.Fatalf("rejected submission advanced sequence: before=%d/%v after=%d/%v",
			sequenceBefore, calledBefore, sequenceAfter, calledAfter)
	}

	f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodPut,
		f1iDraftPath(opened.Reference), f1iSaveBody(2, f1oCleanFields())),
		http.StatusOK)
	accepted := f1lDecodeVersion(t, f1lSubmit(t, handler, f1eOwner1(),
		opened.Reference, `{}`, "f1o-valid"), http.StatusCreated)
	if accepted.Receipt == nil || accepted.Receipt.Reference != "receipt-000001" {
		t.Fatalf("accepted receipt = %+v, want receipt-000001", accepted.Receipt)
	}
}

func TestF1oSecondAcceptedReturnGetsNextReceiptNumber(t *testing.T) {
	t.Parallel()
	handler, st := f1iHandler(t)
	f1iSeedRegistration(t, st, "typereg-1")
	f1iSeedObligation(t, st, "typereg-1", "ob-1", "2026-12-01", "2027-01-01", "open")
	opened := f1lPrepareCleanDraft(t, handler)
	f1lDecodeVersion(t, f1lSubmit(t, handler, f1eOwner1(), opened.Reference,
		`{}`, "f1o-first"), http.StatusCreated)

	insertFilingView(t, st, "typereg-2", "000000002", "principal-owner2", "A", "vat")
	f1iSeedObligation(t, st, "typereg-2", "ob-2", "2026-12-01", "2027-01-01", "open")
	openedTwo := f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner2(), http.MethodPost,
		"/api/v1/obligations/ob-2/returns", ""), http.StatusCreated)
	f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner2(), http.MethodPut,
		f1iDraftPath(openedTwo.Reference), f1iSaveBody(1, f1oCleanFields())),
		http.StatusOK)
	second := f1lDecodeVersion(t, f1lSubmit(t, handler, f1eOwner2(), openedTwo.Reference,
		`{}`, "f1o-second"), http.StatusCreated)
	if second.Receipt == nil || second.Receipt.Reference != "receipt-000002" {
		t.Fatalf("second accepted receipt = %+v, want receipt-000002", second.Receipt)
	}
}

func TestF1oReceiptIsAppendOnlyAndUniquePerVersion(t *testing.T) {
	t.Parallel()
	handler, st := f1iHandler(t)
	f1iSeedRegistration(t, st, "typereg-1")
	f1iSeedObligation(t, st, "typereg-1", "ob-1", "2026-12-01", "2027-01-01", "open")
	opened := f1lPrepareCleanDraft(t, handler)
	version := f1lDecodeVersion(t, f1lSubmit(t, handler, f1eOwner1(), opened.Reference,
		`{}`, "f1o-append"), http.StatusCreated)
	receipt := version.Receipt
	if receipt == nil {
		t.Fatal("submission reply has no receipt")
	}

	if _, err := st.Exec(t.Context(),
		`UPDATE filing_receipt SET print_count = 1 WHERE reference = $1`,
		receipt.Reference); err == nil {
		t.Fatal("updating filing_receipt succeeded, want append-only refusal")
	}
	if _, err := st.Exec(t.Context(),
		`DELETE FROM filing_receipt WHERE reference = $1`,
		receipt.Reference); err == nil {
		t.Fatal("deleting filing_receipt succeeded, want append-only refusal")
	}
	_, err := st.Exec(t.Context(),
		`INSERT INTO filing_receipt
		 (reference, "return", version_no, kind, serial, digest, issued_at,
		  credential_reference, credential)
		 VALUES ('receipt-duplicate', $1, 1, 'electronic', 'CLRECEIPT-DUP', $2,
		         $3, 'cred-CLRECEIPT-DUP', 'credential-dup')`,
		opened.Reference, version.Digest, version.FiledAt)
	if err == nil {
		t.Fatal("second receipt for one version succeeded, want refusal")
	}
	if got := countF1oReceipts(t, st); got != 1 {
		t.Fatalf("stored receipts = %d, want 1", got)
	}
}

func TestF1oReceiptSigningFailureRollsBackAcceptance(t *testing.T) {
	t.Parallel()
	st := openFilingTestStore(t)
	f1iSeedRegistration(t, st, "typereg-1")
	for index, start := range []string{"2026-12-01", "2027-01-01", "2027-02-01"} {
		f1iSeedObligation(t, st, "typereg-1", fmt.Sprintf("ob-%d", index+1),
			start, "2027-01-01", "open")
	}
	cases := []struct {
		name string
		opts []filing.ReturnServiceOption
	}{
		{"nil signer", nil},
		{"signer error", []filing.ReturnServiceOption{
			filing.WithReceiptSigner(f1oFailingSigner{}),
		}},
		{"empty signature", []filing.ReturnServiceOption{
			filing.WithReceiptSigner(f1oEmptySigner{}),
		}},
	}
	for index, tc := range cases {
		handler := filing.NewReturnHandler(st, f1iPack(t), f1iClock(), tc.opts...)
		opened := f1iOpenReturn(t, handler, fmt.Sprintf("ob-%d", index+1))
		f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodPut,
			f1iDraftPath(opened.Reference), `{"revision":1,"fields":`+f1jCleanDraft+`}`),
			http.StatusOK)
		before := f1lSnapshot(t, st)
		rec := f1lSubmit(t, handler, f1eOwner1(), opened.Reference, `{}`,
			fmt.Sprintf("f1o-fail-%d", index))
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("%s: status = %d, want 500; body=%s", tc.name, rec.Code, rec.Body.String())
		}
		if got := f1lSnapshot(t, st); got != before {
			t.Fatalf("%s: failed receipt signing changed state: before=%s after=%s",
				tc.name, before, got)
		}
	}
}

type f1oFailingSigner struct{}

func (f1oFailingSigner) SignReceipt(filing.ReceiptSigningInput) (filing.SignedReceipt, error) {
	return filing.SignedReceipt{}, errors.New("signer unavailable")
}

type f1oEmptySigner struct{}

func (f1oEmptySigner) SignReceipt(filing.ReceiptSigningInput) (filing.SignedReceipt, error) {
	return filing.SignedReceipt{}, nil
}

func f1oCleanFields() map[string]string {
	return map[string]string{
		"box_01_std_sales":   "250000.00",
		"box_02_output_vat":  "25000.00",
		"box_03_input_vat":   "9000.00",
		"box_04_import_vat":  "1000.00",
		"box_05_net_tax_due": "15000.00",
	}
}

func countF1oReceipts(t *testing.T, st *store.Store) int {
	t.Helper()
	var count int
	if err := st.QueryRow(t.Context(),
		`SELECT count(*) FROM filing_receipt`).Scan(&count); err != nil {
		t.Fatalf("count receipts: %v", err)
	}
	return count
}

func f1oSequenceState(t *testing.T, st *store.Store) (int64, bool) {
	t.Helper()
	var value int64
	var called bool
	if err := st.QueryRow(t.Context(),
		`SELECT last_value, is_called FROM filing_receipt_reference_seq`).
		Scan(&value, &called); err != nil {
		t.Fatalf("read receipt sequence: %v", err)
	}
	return value, called
}
