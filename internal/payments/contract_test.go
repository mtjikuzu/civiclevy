package payments_test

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
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
	"github.com/mtjikuzu/civiclevy/internal/payments"
)

func TestBuildMessageMatchesSharedFixtures(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob(filepath.Join("..", "paymentcontract", "testdata", "builders", "*.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("builder fixtures: %v", err)
	}
	for _, file := range files {
		action := file[len(filepath.Dir(file))+1 : len(file)-len(".json")]
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		got, issues, err := payments.BuildMessage(raw, 2)
		if err != nil || len(issues) > 0 {
			t.Fatalf("%s: built=%+v issues=%v err=%v", action, got, issues, err)
		}
		want := readFixturePayload(t, action)
		if !requiredEqual(t, got.Payload, want) {
			t.Errorf("%s payload = %v, want %v", action, normalize(t, got.Payload), want)
		}
		eventType := paymentcontract.TypePrefix + action
		if action == payments.ActionPaymentCleared {
			eventType = payments.PaymentClearedType
		}
		if got.EventType != eventType || got.Subject != fixtureSubject(want) {
			t.Errorf("%s envelope = %s/%s, want %s/%s", action, got.EventType, got.Subject, eventType, fixtureSubject(want))
		}
	}
}

func TestBuildPaymentClearedMatchesMessageFixture(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "paymentcontract", "testdata", "builders", "payment_cleared.json"))
	if err != nil {
		t.Fatal(err)
	}
	var in payments.Message
	if err := json.Unmarshal(raw, &in); err != nil {
		t.Fatal(err)
	}
	direct, issues := payments.BuildPaymentCleared(in, 2)
	if len(issues) > 0 {
		t.Fatal(issues)
	}
	out, buildIssues, err := payments.BuildMessage(raw, 2)
	if err != nil || len(buildIssues) > 0 {
		t.Fatalf("built=%+v issues=%v err=%v", out, buildIssues, err)
	}
	directJSON, err := json.Marshal(direct)
	if err != nil {
		t.Fatal(err)
	}
	builtJSON, err := json.Marshal(out.Payload)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(directJSON, builtJSON) || !requiredEqual(t, direct, readFixturePayload(t, payments.ActionPaymentCleared)) {
		t.Fatalf("direct payment = %s, message payload = %s", directJSON, builtJSON)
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
		{"schema marker", `{"message":"refund_approved","schema_id":"RefundApproved","refund_reference":"REF-2","amount":"25.5"}`, api.ErrBadJSON},
		{"schema version", `{"message":"refund_approved","schema_version":1,"refund_reference":"REF-2","amount":"25.5"}`, api.ErrBadJSON},
		{"null field", `{"message":"refund_approved","refund_reference":"REF-2","amount":null}`, api.ErrBadJSON},
		{"unknown field", `{"message":"refund_approved","refund_reference":"REF-2","amount":"25.5","extra":1}`, api.ErrBadJSON},
	} {
		if _, _, err := payments.BuildMessage([]byte(tc.raw), 2); !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v, want %v", tc.name, err, tc.want)
		}
	}
	if _, issues, err := payments.BuildMessage([]byte(strings.Replace(base, `"25.5"`, `"25.501"`, 1)), 2); err != nil || len(issues) != 1 || issues[0].Pointer != "/amount" {
		t.Fatalf("excess precision issues = %v, err = %v", issues, err)
	}
	if _, issues, err := payments.BuildMessage([]byte(`{"message":"other"}`), 2); err != nil || len(issues) != 1 ||
		issues[0].Pointer != "/message" || issues[0].Reason != "message_unknown" {
		t.Fatalf("unknown message issues = %v, err = %v", issues, err)
	}
}

func readFixturePayload(t *testing.T, action string) any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "api", "testdata", "payments", action+".json"))
	if err != nil {
		t.Fatal(err)
	}
	return normalize(t, data)
}

func normalize(t *testing.T, value any) any {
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
	}
	var out any
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func requiredEqual(t *testing.T, left, right any) bool {
	t.Helper()
	return reflect.DeepEqual(normalize(t, left), normalize(t, right))
}

func fixtureSubject(payload any) string {
	object, _ := payload.(map[string]any)
	if target, ok := object["target"].(map[string]any); ok {
		if reference, _ := target["registration_reference"].(string); reference != "" {
			return reference
		}
	}
	for _, field := range []string{"payment_reference", "refund_reference", "credit_reference", "claim_reference", "plan_reference"} {
		if reference, _ := object[field].(string); reference != "" {
			return reference
		}
	}
	return ""
}
