package payments

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	liabilityTestRef             = "LIAB-1"
	liabilityTestAccount         = "ACC-1"
	liabilityTestReg             = "REG-1"
	liabilityTestTaxType         = "vat"
	liabilityTestCurrency        = "example"
	liabilityTestPeriodStart     = "2026-01-01"
	liabilityTestPeriodEnd       = "2026-03-31"
	liabilityTestDueDate         = "2026-04-24"
	liabilityTestComponent       = "TAXLB"
	liabilityTestAmount          = "1200.00"
	liabilityTestScale           = 2
	liabilityTestOpenField       = "open_by_component"
	liabilityTestSchemaField     = "schema_id"
	liabilityTestVersionFld      = "schema_version"
	liabilityTestOriginField     = "origin"
	liabilityTestSettlementField = "settlement"
	liabilityTestRevisionField   = "revision"
)

func liabilityTestPayload() map[string]any {
	return map[string]any{
		liabilityTestSchemaField:     LiabilitySettlementChangedSchema,
		liabilityTestVersionFld:      1,
		"liability_reference":        liabilityTestRef,
		"account_reference":          liabilityTestAccount,
		"registration_reference":     liabilityTestReg,
		"tax_type":                   liabilityTestTaxType,
		"currency":                   liabilityTestCurrency,
		liabilityTestOriginField:     "return",
		"period_start":               liabilityTestPeriodStart,
		"period_end":                 liabilityTestPeriodEnd,
		"due_date":                   liabilityTestDueDate,
		liabilityTestSettlementField: "open",
		liabilityTestOpenField:       map[string]any{liabilityTestComponent: liabilityTestAmount},
		liabilityTestRevisionField:   1,
	}
}

func liabilityTestJSON(t *testing.T, mutate func(map[string]any)) []byte {
	t.Helper()
	payload := liabilityTestPayload()
	if mutate != nil {
		mutate(payload)
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestParseLiabilityFact(t *testing.T) {
	t.Parallel()
	fact, err := ParseLiabilityFact(liabilityTestJSON(t, nil), liabilityTestScale)
	if err != nil {
		t.Fatalf("ParseLiabilityFact: %v", err)
	}
	if fact.LiabilityReference != liabilityTestRef || fact.AccountReference != liabilityTestAccount ||
		fact.RegistrationReference != liabilityTestReg || fact.TaxType != liabilityTestTaxType ||
		fact.Currency != liabilityTestCurrency || fact.Origin != "return" ||
		fact.PeriodStart != liabilityTestPeriodStart || fact.PeriodEnd != liabilityTestPeriodEnd ||
		fact.DueDate != liabilityTestDueDate || fact.Settlement != "open" ||
		fact.Revision != 1 || fact.OpenByComponent[liabilityTestComponent] != liabilityTestAmount {
		t.Fatalf("parsed fact = %+v", fact)
	}
	empty, err := ParseLiabilityFact(liabilityTestJSON(t, func(m map[string]any) {
		m[liabilityTestOriginField] = "deemed"
		m[liabilityTestSettlementField] = "void"
		m[liabilityTestRevisionField] = 0
		m[liabilityTestOpenField] = map[string]any{}
	}), liabilityTestScale)
	if err != nil || empty.OpenByComponent == nil || len(empty.OpenByComponent) != 0 {
		t.Fatalf("empty open fact = %+v, %v", empty, err)
	}
}

func TestParseLiabilityFactRejectsMalformedPayload(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		mutate  func(map[string]any)
		wantErr error
	}{
		{"unknown version", func(m map[string]any) { m[liabilityTestVersionFld] = 2 }, domain.ErrUnknownVersion},
		{"wrong schema", func(m map[string]any) { m[liabilityTestSchemaField] = "Other" }, domain.ErrMalformedPayload},
		{"missing schema", func(m map[string]any) {
			delete(m, liabilityTestSchemaField)
			delete(m, liabilityTestVersionFld)
		}, domain.ErrMalformedPayload},
		{"missing liability", func(m map[string]any) { m["liability_reference"] = " " }, domain.ErrMalformedPayload},
		{"missing account", func(m map[string]any) { m["account_reference"] = "" }, domain.ErrMalformedPayload},
		{"missing registration", func(m map[string]any) { m["registration_reference"] = "" }, domain.ErrMalformedPayload},
		{"missing tax type", func(m map[string]any) { m["tax_type"] = "" }, domain.ErrMalformedPayload},
		{"missing currency", func(m map[string]any) { m["currency"] = "" }, domain.ErrMalformedPayload},
		{"unknown origin", func(m map[string]any) { m[liabilityTestOriginField] = "gift" }, domain.ErrMalformedPayload},
		{"unknown settlement", func(m map[string]any) { m[liabilityTestSettlementField] = "closed" }, domain.ErrMalformedPayload},
		{"negative revision", func(m map[string]any) { m[liabilityTestRevisionField] = -1 }, domain.ErrMalformedPayload},
		{"invalid period start", func(m map[string]any) { m["period_start"] = "2026-02-30" }, domain.ErrMalformedPayload},
		{"invalid period end", func(m map[string]any) { m["period_end"] = "31-03-2026" }, domain.ErrMalformedPayload},
		{"invalid due date", func(m map[string]any) { m["due_date"] = "" }, domain.ErrMalformedPayload},
		{"missing open", func(m map[string]any) { m[liabilityTestOpenField] = nil }, domain.ErrMalformedPayload},
		{"open not object", func(m map[string]any) {
			m[liabilityTestOpenField] = []any{}
		}, domain.ErrMalformedPayload},
		{"blank component", func(m map[string]any) {
			m[liabilityTestOpenField] = map[string]any{" ": liabilityTestAmount}
		}, domain.ErrMalformedPayload},
		{"negative amount", func(m map[string]any) {
			m[liabilityTestOpenField] = map[string]any{liabilityTestComponent: "-1.00"}
		}, domain.ErrMalformedPayload},
		{"excess precision", func(m map[string]any) {
			m[liabilityTestOpenField] = map[string]any{liabilityTestComponent: "1.001"}
		}, domain.ErrMalformedPayload},
		{"non-decimal amount", func(m map[string]any) {
			m[liabilityTestOpenField] = map[string]any{liabilityTestComponent: "amount"}
		}, domain.ErrMalformedPayload},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := ParseLiabilityFact(liabilityTestJSON(t, tc.mutate), liabilityTestScale); !errors.Is(err, tc.wantErr) {
				t.Fatalf("ParseLiabilityFact error = %v, want %v", err, tc.wantErr)
			}
		})
	}
	if _, err := ParseLiabilityFact([]byte(`{"`), liabilityTestScale); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("bad json error = %v, want malformed payload", err)
	}
}

func TestLiabilityFactReceiverRequiresStore(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	payload := json.RawMessage(`{}`)
	if err := NewLiabilityFactReceiver(nil, liabilityTestScale).Receive(ctx, payload); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("receiver without store = %v", err)
	}
	var receiver *LiabilityFactReceiver
	if err := receiver.Receive(ctx, payload); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("nil receiver = %v", err)
	}
}
