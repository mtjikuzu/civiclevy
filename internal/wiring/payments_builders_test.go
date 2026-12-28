package wiring

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/simulated/payments"
)

func TestPaymentsModuleAndSimulatedBuildersAgree(t *testing.T) {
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
		compareBuilderOutputs(t, action, raw)
		if action == paymentsmodule.ActionPaymentCleared {
			compareClearedBuilders(t, raw)
		}
	}
}

func compareBuilderOutputs(t *testing.T, action string, raw []byte) {
	t.Helper()
	moduleOut, moduleIssues, moduleErr := paymentsmodule.BuildMessage(raw, 2)
	simOut, simIssues, simErr := payments.BuildMessage(raw, 2)
	if moduleErr != nil || simErr != nil || len(moduleIssues) > 0 || len(simIssues) > 0 {
		t.Fatalf("%s: module=%v/%v sim=%v/%v", action, moduleIssues, moduleErr, simIssues, simErr)
	}
	moduleEnvelope, err := json.Marshal(struct{ EventType, Subject string }{moduleOut.EventType, moduleOut.Subject})
	if err != nil {
		t.Fatal(err)
	}
	simEnvelope, err := json.Marshal(struct{ EventType, Subject string }{simOut.EventType, simOut.Subject})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(moduleEnvelope, simEnvelope) {
		t.Errorf("%s envelope = %s, want %s", action, moduleEnvelope, simEnvelope)
	}
	modulePayload, err := json.Marshal(moduleOut.Payload)
	if err != nil {
		t.Fatal(err)
	}
	simPayload, err := json.Marshal(simOut.Payload)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(modulePayload, simPayload) {
		t.Errorf("%s payload = %s, want %s", action, modulePayload, simPayload)
	}
}

func compareClearedBuilders(t *testing.T, raw []byte) {
	t.Helper()
	var in paymentsmodule.Message
	if err := json.Unmarshal(raw, &in); err != nil {
		t.Fatal(err)
	}
	modulePayload, moduleIssues := paymentsmodule.BuildPaymentCleared(in, 2)
	simPayload, simIssues := payments.BuildPaymentCleared(payments.Message(in), 2)
	if len(moduleIssues) > 0 || len(simIssues) > 0 {
		t.Fatalf("payment_cleared: module=%v sim=%v", moduleIssues, simIssues)
	}
	moduleBytes, err := json.Marshal(modulePayload)
	if err != nil {
		t.Fatal(err)
	}
	simBytes, err := json.Marshal(simPayload)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(moduleBytes, simBytes) {
		t.Errorf("payment_cleared payload = %s, want %s", moduleBytes, simBytes)
	}
}
