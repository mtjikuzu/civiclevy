package filing_test

import (
	"context"
	"errors"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	returnFactsTaxpayer = "taxpayer-000000911"
	returnFactsReturn   = "return-facts-1"
)

func seedReturnFactsFixture(t *testing.T, st *store.Store) {
	t.Helper()
	insertFilingView(t, st, "typereg-return-facts", "000000911", "principal-owner", "A", "vat")
	insertFilingObligation(t, st, f1eObligation{
		ref: "ob-return-facts", registration: "typereg-return-facts",
		periodStart: "2026-10-01", periodEnd: "2027-01-01",
		opensOn: "2026-10-01", statutory: "2027-01-20", effective: "2027-01-20",
		state: "filed", filedReturn: returnFactsReturn,
	})
	if _, err := st.Exec(t.Context(), `INSERT INTO tax_return
		(reference, obligation, registration_reference, return_type)
		VALUES ($1, 'ob-return-facts', 'typereg-return-facts', 'vat_quarterly')`,
		returnFactsReturn); err != nil {
		t.Fatalf("seed return facts tax return: %v", err)
	}
	seedReturnFactsVersion(t, st, 1, `{"fields":{"box_01_std_sales":1000000,
		"box_02_output_vat":100000,"box_03_input_vat":50000},"nil":false}`)
	seedReturnFactsVersion(t, st, 2, `{"fields":{"box_01_std_sales":2000000},"nil":false}`)
	seedReturnFactsVersion(t, st, 3, `{"fields":{"box_01_std_sales":"not-a-minor"}}`)
}

func seedReturnFactsVersion(t *testing.T, st *store.Store, version int, content string) {
	t.Helper()
	kind := "original"
	if version > 1 {
		kind = "taxpayer_amendment"
	}
	if _, err := st.Exec(t.Context(), `INSERT INTO return_version
		("return", version_no, kind, state, channel, definition_code, definition_version,
		 content, content_digest, submitted_by, filed_at, filed_on)
		VALUES ($1, $2, $4, 'posted', 'api', 'vat_quarterly', 1, $3::jsonb,
		        repeat('b', 64), 'principal-owner', '2027-01-05T09:00:00Z', '2027-01-05')`,
		returnFactsReturn, version, content, kind); err != nil {
		t.Fatalf("seed return facts version %d: %v", version, err)
	}
}

func TestReturnFactsQueryReadsPeriodFinancialFields(t *testing.T) {
	t.Parallel()
	st := openFilingTestStore(t)
	seedReturnFactsFixture(t, st)
	query := &filing.ReturnFactsQuery{Store: st}

	got, err := query.ReturnVersionFacts(t.Context(), returnFactsTaxpayer, "vat",
		returnFactsReturn, 1)
	if err != nil {
		t.Fatalf("ReturnVersionFacts: %v", err)
	}
	if got.PeriodStart != "2026-10-01" || got.PeriodEnd != "2027-01-01" ||
		!sameMinor(t, got.DeclaredTurnoverMinor, 1_000_000) ||
		!sameMinor(t, got.InputVATMinor, 50_000) ||
		!sameMinor(t, got.OutputVATMinor, 100_000) {
		t.Fatalf("return version facts = %+v", got)
	}
	partial, err := query.ReturnVersionFacts(t.Context(), returnFactsTaxpayer, "vat",
		returnFactsReturn, 2)
	if err != nil || !sameMinor(t, partial.DeclaredTurnoverMinor, 2_000_000) ||
		partial.InputVATMinor != nil || partial.OutputVATMinor != nil {
		t.Fatalf("partial return facts = %+v, %v", partial, err)
	}
}

func TestReturnFactsQueryRejectsUnknownAndMalformedInput(t *testing.T) {
	t.Parallel()
	st := openFilingTestStore(t)
	seedReturnFactsFixture(t, st)
	query := &filing.ReturnFactsQuery{Store: st}
	ctx := t.Context()
	if _, err := query.ReturnVersionFacts(ctx, returnFactsTaxpayer, "vat",
		returnFactsReturn, 9); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing return version = %v", err)
	}
	if _, err := query.ReturnVersionFacts(ctx, "other-taxpayer", "vat",
		returnFactsReturn, 1); err == nil {
		t.Fatal("other taxpayer return facts succeeded")
	}
	if _, err := query.ReturnVersionFacts(ctx, returnFactsTaxpayer, "payroll",
		returnFactsReturn, 1); err == nil {
		t.Fatal("other tax type return facts succeeded")
	}
	if _, err := (&filing.ReturnFactsQuery{}).ReturnVersionFacts(ctx, returnFactsTaxpayer,
		"vat", returnFactsReturn, 1); err == nil {
		t.Fatal("nil store return facts succeeded")
	}
	if _, err := query.ReturnVersionFacts(ctx, "", "vat", returnFactsReturn, 1); err == nil {
		t.Fatal("blank taxpayer return facts succeeded")
	}
	if _, err := query.ReturnVersionFacts(ctx, returnFactsTaxpayer, "vat", "", 1); err == nil {
		t.Fatal("blank return reference facts succeeded")
	}
	if _, err := query.ReturnVersionFacts(ctx, returnFactsTaxpayer, "vat",
		returnFactsReturn, 0); err == nil {
		t.Fatal("zero version return facts succeeded")
	}
	if _, err := query.ReturnVersionFacts(ctx, returnFactsTaxpayer, "vat",
		returnFactsReturn, 3); err == nil {
		t.Fatal("malformed return field succeeded")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := query.ReturnVersionFacts(cancelled, returnFactsTaxpayer, "vat",
		returnFactsReturn, 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled return facts = %v", err)
	}
}

func sameMinor(t *testing.T, got *int64, want int64) bool {
	t.Helper()
	return got != nil && *got == want
}
