package filing_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func TestF1vAcceptedReturnPublishesFilingReceiptNotice(t *testing.T) {
	t.Parallel()
	handler, st := f1iHandler(t)
	f1iSeedRegistration(t, st, "typereg-1")
	f1iSeedObligation(t, st, "typereg-1", "ob-1", "2026-12-01", "2027-01-01", "open")
	opened := f1lPrepareCleanDraft(t, handler)
	submitted := f1lSubmit(t, handler, f1eOwner1(), opened.Reference, `{}`, "f1v-accept")
	version := f1lDecodeVersion(t, submitted, http.StatusCreated)
	if version.Receipt == nil {
		t.Fatal("submission reply has no receipt")
	}

	payload, raw := f1vReceiptPayload(t, st)
	if payload.NoticeNumber != "notice-000001" ||
		payload.TaxpayerReference != "taxpayer-000000001" ||
		payload.RegistrationReference != "typereg-1" ||
		payload.Obligation != "ob-1" || payload.ReturnType != "vat_monthly" ||
		payload.PeriodStart != "2026-12-01" || payload.PeriodEnd != "2027-01-01" ||
		payload.ReceiptReference != version.Receipt.Reference ||
		payload.Return != opened.Reference || payload.Version != 1 ||
		payload.Kind != filing.ReceiptKindElectronic ||
		payload.Digest != version.Receipt.Digest ||
		payload.FiledOn != version.FiledOn || payload.FiledAt != version.FiledAt {
		t.Fatalf("filing_receipt payload = %+v, receipt = %+v", payload, *version.Receipt)
	}
	var schema struct {
		SchemaID      string `json:"schema_id"`
		SchemaVersion int    `json:"schema_version"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatalf("decode FilingReceipt schema: %v", err)
	}
	if schema.SchemaID != "FilingReceipt" || schema.SchemaVersion != 1 {
		t.Fatalf("filing_receipt schema = %s/%d, want FilingReceipt/1", schema.SchemaID, schema.SchemaVersion)
	}
	var object map[string]any
	if err := json.Unmarshal(raw, &object); err != nil {
		t.Fatalf("decode filing_receipt payload object: %v", err)
	}
	for _, forbidden := range []string{"email", "phone", "tin", "address", "addresses", "contact"} {
		if _, found := object[forbidden]; found {
			t.Errorf("filing_receipt payload carries contact field %q", forbidden)
		}
	}
	var last int64
	var called bool
	if err := st.QueryRow(t.Context(),
		`SELECT last_value, is_called FROM filing_notice_number_seq`).Scan(&last, &called); err != nil {
		t.Fatalf("read notice number sequence: %v", err)
	}
	if last != 1 || !called {
		t.Fatalf("notice number sequence = %d called=%v, want 1 called", last, called)
	}
}

func TestF1vRefusedSubmissionConsumesNoNoticeNumberOrEvent(t *testing.T) {
	t.Parallel()
	handler, st := f1iHandler(t)
	f1iSeedRegistration(t, st, "typereg-1")
	f1iSeedObligation(t, st, "typereg-1", "ob-1", "2026-12-01", "2027-01-01", "open")
	opened := f1iOpenReturn(t, handler, "ob-1")
	f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodPut,
		f1iDraftPath(opened.Reference), `{"revision":1,"fields":{
			"box_01_std_sales":"250000.00","box_02_output_vat":"25000.00",
			"box_03_input_vat":"9000.00","box_04_import_vat":"1000.00"}}`),
		http.StatusOK)
	before := f1vNoticeSnapshot(t, st)
	refused := f1lSubmit(t, handler, f1eOwner1(), opened.Reference, `{}`, "f1v-invalid")
	if refused.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid submission status = %d, want 422; body=%s",
			refused.Code, refused.Body.String())
	}
	if got := f1vNoticeSnapshot(t, st); got != before {
		t.Fatalf("refused submission changed notice state: before=%s after=%s", before, got)
	}
}

func TestF1vReceiptNoticePayloadRequiresSchemaVersionOne(t *testing.T) {
	t.Parallel()
	payload := filing.ReceiptPayload{
		NoticeNumber: "notice-000001", TaxpayerReference: "taxpayer-1",
		RegistrationReference: "typereg-1", Obligation: "ob-1",
		ReturnType: "vat_monthly", PeriodStart: "2026-12-01", PeriodEnd: "2027-01-01",
		ReceiptReference: "receipt-000001", Return: "return-1", Version: 1,
		Kind: filing.ReceiptKindElectronic, Digest: strings.Repeat("a", 64),
		FiledOn: "2027-01-05",
	}
	if got := payload.Schema(); got.SchemaID != "FilingReceipt" || got.SchemaVersion != 1 {
		t.Fatalf("ReceiptPayload schema = %+v", got)
	}
}

func f1vReceiptPayload(t *testing.T, st *store.Store) (filing.ReceiptPayload, []byte) {
	t.Helper()
	var raw []byte
	if err := st.QueryRow(t.Context(),
		`SELECT data FROM outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionFilingReceipt)).Scan(&raw); err != nil {
		t.Fatalf("read filing_receipt event: %v", err)
	}
	var payload filing.ReceiptPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("decode filing_receipt payload: %v", err)
	}
	return payload, raw
}

func f1vNoticeSnapshot(t *testing.T, st *store.Store) string {
	t.Helper()
	var snapshot string
	if err := st.QueryRow(t.Context(),
		`SELECT COALESCE((SELECT count(*)::text FROM outbox WHERE event_type = $1), '0') || '|' ||
		        COALESCE((SELECT last_value::text || ':' || is_called::text
		                  FROM filing_notice_number_seq), '')`,
		filing.EventType(filing.ActionFilingReceipt)).Scan(&snapshot); err != nil {
		t.Fatalf("read notice snapshot: %v", err)
	}
	return snapshot
}
