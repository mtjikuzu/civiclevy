package acctest_test

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func TestExampleInputs(t *testing.T) {
	t.Parallel()
	f := acctest.New(t)
	now := time.Date(2026, 2, 16, 12, 0, 0, 0, time.UTC)
	if !f.Clock.Now().Equal(now) || f.Pack.Name != "Republic of Example" {
		t.Fatalf("unexpected test clock or pack: %v, %s", f.Clock.Now(), f.Pack.Name)
	}
	raw, err := json.Marshal(f.Handoff("RET-000001", 12005))
	if err != nil {
		t.Fatal(err)
	}
	h, err := accounting.ReadLiabilityHandoffRequested(raw)
	if err != nil {
		t.Fatal(err)
	}
	entry := h.Entries[0]
	if !h.FiledAt.Equal(now) || h.PeriodEnd != "2026-02-01" || h.DueDate != "2026-02-20" ||
		entry.Amount != "120.05" || entry.Currency != f.Pack.Currency || entry.BusinessReference != "RET-000001/v1/post/1" {
		t.Errorf("unexpected handoff: %v", h)
	}
	p := f.ClearedPayment("PAY1", 405)
	target := p["target"].(acctest.Payload)
	if p["amount"] != "4.05" || p["currency"] != f.Pack.Currency || p["value_date"] != h.FiledOn ||
		target["registration_reference"] != h.RegistrationReference || target["tax_type"] != h.TaxType ||
		!slices.ContainsFunc(f.Pack.Accounting.BankAccounts, func(b countrypack.BankAccount) bool {
			return b.Purpose == "collection" && b.Code == p["bank_account"]
		}) {
		t.Errorf("unexpected cleared payment: %v", p)
	}
}

func TestOfficerRequestUsesManualLeaves(t *testing.T) {
	t.Parallel()
	f := acctest.New(t)
	request := f.OfficerRequest("L1", 7)
	lines := request["lines"].([]acctest.Payload)
	if len(lines) != 2 || lines[0]["side"] != acctest.Debit || lines[1]["side"] != acctest.Credit || lines[0]["liability_reference"] != "L1" {
		t.Fatalf("unexpected adjustment: %v", request)
	}
	for _, line := range lines {
		if line["amount"] != "0.07" || !slices.ContainsFunc(f.Pack.Accounting.Chart, func(a countrypack.ChartAccount) bool {
			return a.Code == line["ledger_account"] && a.Leaf && a.ManualAllowed
		}) {
			t.Errorf("invalid adjustment line: %v", line)
		}
	}
}

func TestDatabaseClonesSealedTemplate(t *testing.T) {
	t.Parallel()
	// A clone preserves the transaction that wrote the migration record.
	// Compare with a direct template clone so a replay cannot pass.
	const query = "SELECT xmin::text FROM accounting.goose_db_version ORDER BY version_id DESC LIMIT 1"
	reference := acctest.Database(t, storetest.AccountingURL)
	db := acctest.Database(t, storetest.AccountingURL)
	var want, got string
	if err := reference.QueryRow(t.Context(), query).Scan(&want); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(t.Context(), query).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("Accounting migration transaction = %s, want template transaction %s", got, want)
	}
}
