package payments_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
	"github.com/mtjikuzu/civiclevy/internal/payments"
)

func TestModuleBuildersUseSharedContract(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "paymentcontract", "testdata", "builders", "payment_cleared.json"))
	if err != nil {
		t.Fatal(err)
	}
	out, issues, err := payments.BuildMessage(raw, 2)
	if err != nil || len(issues) > 0 {
		t.Fatalf("built=%+v issues=%v err=%v", out, issues, err)
	}
	shared, sharedIssues, err := paymentcontract.BuildMessage(raw, 2)
	if err != nil || len(sharedIssues) > 0 {
		t.Fatalf("shared=%+v issues=%v err=%v", shared, sharedIssues, err)
	}
	modulePayload, err := json.Marshal(out.Payload)
	if err != nil {
		t.Fatal(err)
	}
	sharedPayload, err := json.Marshal(shared.Payload)
	if err != nil {
		t.Fatal(err)
	}
	if out.EventType != payments.PaymentClearedType || out.Subject != shared.Subject || !bytes.Equal(modulePayload, sharedPayload) {
		t.Fatalf("module=%+v payload=%s shared=%+v payload=%s", out, modulePayload, shared, sharedPayload)
	}
	var message payments.Message
	if err := json.Unmarshal(raw, &message); err != nil {
		t.Fatal(err)
	}
	direct, directIssues := payments.BuildPaymentCleared(message, 2)
	if len(directIssues) > 0 {
		t.Fatal(directIssues)
	}
	directPayload, err := json.Marshal(direct)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(directPayload, modulePayload) {
		t.Fatalf("direct=%s message=%s", directPayload, modulePayload)
	}
}

func TestModuleBuildMessageReportsContractErrors(t *testing.T) {
	t.Parallel()
	if _, _, err := payments.BuildMessage([]byte("{"), 2); !errors.Is(err, api.ErrBadJSON) {
		t.Fatalf("bad json error = %v", err)
	}
	if _, issues, err := payments.BuildMessage([]byte(`{"message":"other"}`), 2); err != nil ||
		len(issues) != 1 || issues[0].Pointer != "/message" {
		t.Fatalf("unknown message issues = %v, err = %v", issues, err)
	}
}

func TestOutboxSchemasIncludeSharedMessageVersions(t *testing.T) {
	t.Parallel()
	published := payments.OutboxSchemas()
	for action, versions := range paymentcontract.Schemas() {
		for version, def := range versions {
			if published[action] != def.Schema {
				t.Errorf("%s version %d: outbox schema = %q, want %q", action, version, published[action], def.Schema)
			}
		}
	}
}
