package protected

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

func TestKeySealOpenRoundTripAndNonceFreshness(t *testing.T) {
	t.Parallel()
	key := NewKey([]byte("test-protected-material"))
	plain := []byte(`{"field":"value"}`)
	first, err := key.Seal(plain)
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	second, err := key.Seal(plain)
	if err != nil {
		t.Fatalf("second Seal: %v", err)
	}
	if bytes.Equal(first, second) {
		t.Fatal("two seals of the same value produced identical ciphertext")
	}
	if bytes.Contains(first, plain) {
		t.Fatal("sealed value contains plaintext")
	}
	opened, err := key.Open(first)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if !bytes.Equal(opened, plain) {
		t.Fatalf("opened = %q, want %q", opened, plain)
	}
}

func TestKeyOpenRejectsWrongKeyShortAndTamperedValues(t *testing.T) {
	t.Parallel()
	key := NewKey([]byte("first-material"))
	other := NewKey([]byte("second-material"))
	sealed, err := key.Seal([]byte("protected"))
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	if _, err := other.Open(sealed); err == nil {
		t.Fatal("Open with a different key = nil, want error")
	}
	if _, err := key.Open([]byte("short")); err == nil {
		t.Fatal("Open with short ciphertext = nil, want error")
	}
	tampered := append([]byte(nil), sealed...)
	tampered[len(tampered)-1] ^= 0xff
	if _, err := key.Open(tampered); err == nil {
		t.Fatal("Open with tampered ciphertext = nil, want error")
	}
	if err := (&Value{}).UnmarshalJSON([]byte("{")); err == nil {
		t.Fatal("UnmarshalJSON invalid = nil, want error")
	}
	if _, err := (Value{raw: []byte("{")}).MarshalJSON(); err == nil {
		t.Fatal("MarshalJSON invalid = nil, want error")
	}
	var unconfigured Key
	if _, err := unconfigured.Seal([]byte("value")); err == nil {
		t.Fatal("unconfigured Seal = nil, want error")
	}
	if _, err := unconfigured.Open(sealed); err == nil {
		t.Fatal("unconfigured Open = nil, want error")
	}
}

func TestValueMarshalUnmarshalAndRedaction(t *testing.T) {
	t.Parallel()
	const secret = "secret-contact-value"
	raw, err := json.Marshal(secret)
	if err != nil {
		t.Fatalf("marshal secret: %v", err)
	}
	value := NewValue(raw)
	out, err := json.Marshal(map[string]any{"value": value})
	if err != nil {
		t.Fatalf("marshal protected map: %v", err)
	}
	var decoded map[string]string
	if err := json.Unmarshal(out, &decoded); err != nil {
		t.Fatalf("unmarshal protected map: %v", err)
	}
	if decoded["value"] != secret {
		t.Fatalf("JSON value = %q, want %q", decoded["value"], secret)
	}

	var roundTrip Value
	if err := json.Unmarshal(raw, &roundTrip); err != nil {
		t.Fatalf("UnmarshalJSON: %v", err)
	}
	roundOut, err := roundTrip.MarshalJSON()
	if err != nil {
		t.Fatalf("MarshalJSON: %v", err)
	}
	if string(roundOut) != string(raw) {
		t.Fatalf("round-trip JSON = %s, want %s", roundOut, raw)
	}

	var nilValue Value
	if out, err := NewValue(nil).MarshalJSON(); err != nil || string(out) != "null" {
		t.Fatalf("NewValue(nil) = %s, %v, want null", out, err)
	}
	nilOut, err := nilValue.MarshalJSON()
	if err != nil {
		t.Fatalf("nil MarshalJSON: %v", err)
	}
	if string(nilOut) != "null" {
		t.Fatalf("nil value JSON = %s, want null", nilOut)
	}

	outputs := []string{
		fmt.Sprintf("%v", value),
		fmt.Sprintf("%+v", value),
		fmt.Sprintf("%q", value),
		fmt.Sprintf("%#v", value),
		fmt.Sprintf("%s", value),
		value.String(),
		value.GoString(),
		string(RedactedJSON()),
	}
	var log bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	logger.InfoContext(t.Context(), "protected value", slog.Any("value", value))
	outputs = append(outputs, log.String())
	for _, output := range outputs {
		if strings.Contains(output, secret) {
			t.Fatalf("formatted output leaked protected value: %q", output)
		}
		if !strings.Contains(output, "REDACTED") {
			t.Fatalf("formatted output %q is missing redaction marker", output)
		}
	}
	if got := value.LogValue().String(); strings.Contains(got, secret) || !strings.Contains(got, "REDACTED") {
		t.Fatalf("LogValue = %q, want redaction", got)
	}
}
