package paymentcontract

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestBuilderFixturesCoverRegisteredMessages(t *testing.T) {
	t.Parallel()
	dir := filepath.Join("testdata", "builders")
	for action := range Instructions() {
		readBuilderFixture(t, dir, action)
	}
	readBuilderFixture(t, dir, ActionPaymentCleared)
}

func TestBuilderFixturesNormaliseAtPackScale(t *testing.T) {
	t.Parallel()
	dir := filepath.Join("testdata", "builders")
	for action, def := range Instructions() {
		raw := readBuilderFixture(t, dir, action)
		in := def.New()
		if err := json.Unmarshal(raw, in); err != nil {
			t.Fatalf("%s: %v", action, err)
		}
		if issues := Normalise(in, 2); len(issues) != 0 {
			t.Errorf("%s: %v", action, issues)
		}
		*in.Marker() = domain.VersionOne(def.Schema)
		if !Valid(in) || in.Subject() == "" {
			t.Errorf("%s: invalid fixture", action)
		}
	}
	raw := readBuilderFixture(t, dir, ActionPaymentCleared)
	var in Message
	if err := json.Unmarshal(raw, &in); err != nil {
		t.Fatal(err)
	}
	payment, issues := BuildPaymentCleared(in, 2)
	if len(issues) != 0 || !Valid(payment) || payment.Subject() == "" {
		t.Errorf("payment_cleared: payment=%+v issues=%v", payment, issues)
	}
}

func readBuilderFixture(t *testing.T, dir, action string) []byte {
	t.Helper()
	path := filepath.Join(dir, action+".json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("missing builder fixture for message type %s: %v", action, err)
	}
	var envelope struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil || envelope.Message != action {
		t.Fatalf("builder fixture %s selects %q, want %q", path, envelope.Message, action)
	}
	return raw
}
