package paymentcontract

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/api"
)

func TestBuildMessageMatchesSharedFixtures(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob(filepath.Join("testdata", "builders", "*.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("builder fixtures: %v", err)
	}
	for _, file := range files {
		action := strings.TrimSuffix(filepath.Base(file), ".json")
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		got, issues, err := BuildMessage(raw, 2)
		if err != nil || len(issues) > 0 {
			t.Fatalf("%s: built=%+v issues=%v err=%v", action, got, issues, err)
		}
		want := readPaymentFixture(t, action)
		if !reflect.DeepEqual(normalizeJSONValue(t, got.Payload), want) {
			t.Errorf("%s payload = %v, want %v", action, normalizeJSONValue(t, got.Payload), want)
		}
		eventType := TypePrefix + action
		subjectField := fixtureSubject(want)
		if action == ActionPaymentCleared {
			eventType = PaymentClearedType
		}
		if got.EventType != eventType || got.Subject != subjectField {
			t.Errorf("%s envelope = %s/%s, want %s/%s", action, got.EventType, got.Subject, eventType, subjectField)
		}
	}
}

func TestBuildMessageReturnsClearedPayloadType(t *testing.T) {
	t.Parallel()
	raw := readBuilderFixture(t, filepath.Join("testdata", "builders"), ActionPaymentCleared)
	out, issues, err := BuildMessage(raw, 2)
	if err != nil || len(issues) > 0 {
		t.Fatalf("issues=%v err=%v", issues, err)
	}
	payment, ok := out.Payload.(PaymentCleared)
	if !ok || payment.SchemaID != SchemaPaymentCleared || payment.Amount != "125.20" || payment.Subject() == "" {
		t.Fatalf("payload = %T %+v", out.Payload, out.Payload)
	}
}

func TestBuildMessageRejectsInvalidRequests(t *testing.T) {
	t.Parallel()
	const base = `{"message":"refund_approved","refund_reference":"REF-2","amount":"25.5"}`
	for _, tc := range []struct {
		name, raw string
		want      error
	}{
		{"bad json", "{", api.ErrBadJSON},
		{"non-object", "[]", api.ErrBadJSON},
		{"bad message", `{"message":1}`, api.ErrBadJSON},
		{"schema marker", `{"message":"refund_approved","schema_id":"RefundApproved","refund_reference":"REF-2","amount":"25.5"}`, api.ErrBadJSON},
		{"schema version", `{"message":"refund_approved","schema_version":1,"refund_reference":"REF-2","amount":"25.5"}`, api.ErrBadJSON},
		{"null field", `{"message":"refund_approved","refund_reference":"REF-2","amount":null}`, api.ErrBadJSON},
		{"unknown field", `{"message":"refund_approved","refund_reference":"REF-2","amount":"25.5","extra":1}`, api.ErrBadJSON},
	} {
		if _, _, err := BuildMessage([]byte(tc.raw), 2); !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v, want %v", tc.name, err, tc.want)
		}
	}
	if _, issues, err := BuildMessage([]byte(strings.Replace(base, `"25.5"`, `"25.501"`, 1)), 2); err != nil ||
		len(issues) != 1 || issues[0].Pointer != "/amount" || issues[0].Detail != "Invalid Payments instruction field." {
		t.Fatalf("excess precision issues = %v, err = %v", issues, err)
	}
	if _, issues, err := BuildMessage([]byte(`{"message":"other"}`), 2); err != nil || len(issues) != 1 ||
		issues[0].Pointer != "/message" || issues[0].Reason != "message_unknown" {
		t.Fatalf("unknown message issues = %v, err = %v", issues, err)
	}
	if out, issues, err := BuildMessage([]byte(base), 2); err != nil || len(issues) != 0 ||
		out.EventType != TypePrefix+"refund_approved" || out.Subject != "REF-2" {
		t.Fatalf("approval = %+v, issues = %v, err = %v", out, issues, err)
	}
}

func TestBuildMessageRendersMoneyAtPackScale(t *testing.T) {
	t.Parallel()
	out, issues, err := BuildMessage([]byte(`{"message":"refund_approved","refund_reference":"REF-2","amount":"25.5"}`), 3)
	if err != nil || len(issues) > 0 {
		t.Fatalf("issues = %v, err = %v", issues, err)
	}
	payload, err := json.Marshal(out.Payload)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Amount string `json:"amount"`
	}
	if err := json.Unmarshal(payload, &got); err != nil || got.Amount != "25.500" {
		t.Fatalf("amount = %q, err = %v, payload = %s", got.Amount, err, payload)
	}
}

func readPaymentFixture(t *testing.T, action string) any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "api", "testdata", "payments", action+".json"))
	if err != nil {
		t.Fatal(err)
	}
	return normalizeJSONValue(t, raw)
}

func normalizeJSONValue(t *testing.T, value any) any {
	t.Helper()
	var data []byte
	var err error
	switch typed := value.(type) {
	case []byte:
		data = typed
	default:
		data, err = json.Marshal(typed)
		if err != nil {
			t.Fatal(err)
		}
	case json.RawMessage:
		data = typed
	}
	var out any
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func fixtureSubject(payload any) string {
	object, _ := payload.(map[string]any)
	if target, ok := object["target"].(map[string]any); ok {
		if reference, _ := target["registration_reference"].(string); reference != "" {
			return reference
		}
	}
	for _, field := range []string{"payment_reference", "refund_reference", "credit_reference", "claim_reference", "deposit_reference", "plan_reference"} {
		if reference, _ := object[field].(string); reference != "" {
			return reference
		}
	}
	return ""
}

func TestBuildMessageFixtureOutputIsStable(t *testing.T) {
	t.Parallel()
	raw := readBuilderFixture(t, filepath.Join("testdata", "builders"), "refund_interest_due")
	out, issues, err := BuildMessage(raw, 2)
	if err != nil || len(issues) > 0 {
		t.Fatalf("issues=%v err=%v", issues, err)
	}
	first, err := json.Marshal(out.Payload)
	if err != nil {
		t.Fatal(err)
	}
	second, issues, err := BuildMessage(raw, 2)
	if err != nil || len(issues) > 0 {
		t.Fatalf("issues=%v err=%v", issues, err)
	}
	again, err := json.Marshal(second.Payload)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first, again) {
		t.Fatalf("payload not stable: %s vs %s", first, again)
	}
}

func TestSimulationCannotAllocateTouristRetry(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"message":"tourist_refund_paid","claim_reference":"CLM-3","amount":"24","bank_account":"BANK-2","attempt":2}`)
	if _, _, err := BuildMessage(raw, 2); err == nil {
		t.Fatal("simulator chose a new payout attempt")
	}
	if Valid(&TouristRefundPaid{ClaimReference: "CLM-3", Amount: "24", BankAccount: "BANK-2", Attempt: -1}) {
		t.Fatal("negative attempt accepted")
	}
	if got := TouristPaymentReference("CLM-3", 1); got != "CLM-3" {
		t.Fatalf("first payment changed reference to %q", got)
	}
	if got := TouristPaymentReference("CLM-3", 2); got != "CLM-3:2" {
		t.Fatalf("retry reference = %s", got)
	}
}
