package wiring

import (
	"log/slog"
	"strings"
	"testing"
)

func TestStartupRefusesChangedLedgerClassAndNamesCode(t *testing.T) {
	t.Parallel()
	_, registry, filing, accounting := openAccountingModuleStores(t)
	c, pack := wiringPack(t)
	env := fullEnvironment(t)
	start := func() error {
		_, err := BuildContext(t.Context(), registry, pack, c,
			func(key string) string { return env[key] }, slog.New(slog.DiscardHandler),
			WithFilingStore(filing), WithAccountingStore(accounting))
		return err
	}
	if err := start(); err != nil {
		t.Fatal(err)
	}
	schedule := pack.Accounting.Approvals["adjustment"]
	delete(pack.Accounting.Approvals, "adjustment")
	if err := start(); err == nil || !strings.Contains(err.Error(), "accounting.approvals") {
		t.Fatalf("missing adjustment schedule: %v", err)
	}
	pack.Accounting.Approvals["adjustment"] = schedule
	for i, account := range pack.Accounting.Chart {
		if account.Class == "revenue" && account.Leaf {
			pack.Accounting.Chart[i].Class = "expense"
			if err := start(); err == nil || !strings.Contains(err.Error(), account.Code) {
				t.Fatalf("restart with reclassified account %s returned %v", account.Code, err)
			}
			return
		}
	}
	t.Fatal("missing revenue leaf in reference chart")
}
