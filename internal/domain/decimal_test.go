package domain

import (
	"encoding/json"
	"testing"
)

func TestParseDecimalValid(t *testing.T) {
	t.Parallel()
	if t.Context().Err() != nil {
		t.Fatal("context cancelled")
	}
	tests := []struct {
		in   string
		frac int
	}{
		{in: "0", frac: 2},
		{in: "0.00", frac: 2},
		{in: "000123.40", frac: 2},
		{in: "99999999999999.99", frac: 2},
		{in: "100", frac: 0},
	}
	for _, tt := range tests {
		got, err := ParseDecimal(tt.in, tt.frac)
		if err != nil {
			t.Fatalf("ParseDecimal(%q, %d) error = %v", tt.in, tt.frac, err)
		}
		if got.String() != tt.in {
			t.Fatalf("String() = %q, want %q", got.String(), tt.in)
		}
	}
}

func TestParseDecimalRejects(t *testing.T) {
	t.Parallel()
	if t.Context().Err() != nil {
		t.Fatal("context cancelled")
	}
	tests := []struct {
		name string
		in   string
		frac int
	}{
		{name: "negative", in: "-1.00", frac: 2},
		{name: "signed", in: "+1.00", frac: 2},
		{name: "empty", in: "", frac: 2},
		{name: "multiple points", in: "1.2.3", frac: 2},
		{name: "empty whole", in: ".50", frac: 2},
		{name: "too many whole", in: "123456789012345", frac: 2},
		{name: "non-digit whole", in: "12a", frac: 2},
		{name: "empty fraction", in: "12.", frac: 2},
		{name: "excess precision", in: "12.345", frac: 2},
		{name: "non-digit fraction", in: "12.3x", frac: 2},
		{name: "bad config", in: "12", frac: 10},
		{name: "negative config", in: "12", frac: -1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if _, err := ParseDecimal(tt.in, tt.frac); err == nil {
				t.Fatalf("ParseDecimal(%q, %d) = nil error, want rejection", tt.in, tt.frac)
			}
		})
	}
}

func TestDecimalPredicates(t *testing.T) {
	t.Parallel()
	if t.Context().Err() != nil {
		t.Fatal("context cancelled")
	}
	var zero Decimal
	if !zero.IsZero() || zero.IsPositive() {
		t.Fatal("zero-value Decimal must be zero and not positive")
	}
	parsed, err := ParseDecimal("0.00", 2)
	if err != nil {
		t.Fatalf("ParseDecimal: %v", err)
	}
	if !parsed.IsZero() || parsed.IsPositive() {
		t.Fatal("0.00 must be zero and not positive")
	}
	positive, err := ParseDecimal("0.01", 2)
	if err != nil {
		t.Fatalf("ParseDecimal: %v", err)
	}
	if positive.IsZero() || !positive.IsPositive() {
		t.Fatal("0.01 must be positive")
	}
	if err := positive.CheckPrecision(2); err != nil {
		t.Fatalf("CheckPrecision(2) = %v", err)
	}
	if err := positive.CheckPrecision(1); err == nil {
		t.Fatal("CheckPrecision(1) = nil, want error")
	}
}

func TestDecimalJSON(t *testing.T) {
	t.Parallel()
	if t.Context().Err() != nil {
		t.Fatal("context cancelled")
	}
	parsed, err := ParseDecimal("12345678901234.56", 2)
	if err != nil {
		t.Fatalf("ParseDecimal: %v", err)
	}
	data, err := json.Marshal(parsed)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if string(data) != `"12345678901234.56"` {
		t.Fatalf("marshaled decimal = %s", data)
	}
	var round Decimal
	if err := json.Unmarshal(data, &round); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if round.String() != parsed.String() {
		t.Fatalf("round trip = %q, want %q", round.String(), parsed.String())
	}
	var nullValue Decimal
	if err := json.Unmarshal([]byte("null"), &nullValue); err != nil {
		t.Fatalf("Unmarshal null: %v", err)
	}
	if err := json.Unmarshal([]byte("123"), &nullValue); err == nil {
		t.Fatal("Unmarshal number = nil, want error")
	}
	if err := json.Unmarshal([]byte(`"-1.00"`), &nullValue); err == nil {
		t.Fatal("Unmarshal negative = nil, want error")
	}
}
