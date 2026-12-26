package accounting

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
)

func TestCashOnHandInRecordingOrder(t *testing.T) {
	t.Parallel()
	f := voucherSetup(t)
	const payment = `{"type":"payment","lines":[
		{"ledger_account":"5100","side":"debit","amount":"0.60"},
		{"ledger_account":"5100","side":"debit","amount":"0.40"},
		{"ledger_account":"1030","side":"credit","amount":"0.50"},
		{"ledger_account":"1030","side":"credit","amount":"0.50"}]}`
	for _, body := range []string{receiptDraft, payment} {
		path := RequestsPath + voucherDraft(t, f, body).Reference
		f.call(t, f.maker, path+submitPath, revOne, 200, "")
		f.call(t, checker(firstSigner, supervisorRole), path+decisionPath, approveTwo, 200, "")
	}
	s := f.service
	f.handler = NewChartHandler(s.store, s.pack, audit.NewWriter(s.clock))
	const path = "/api/v1/cash-journals/"
	read := func(code string) cashJournal {
		t.Helper()
		var result cashJournal
		body := f.call(t, f.maker, path+code, "", 200, "")
		if err := json.Unmarshal([]byte(body), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	if empty := read("refunds"); empty.Lines == nil || len(empty.Lines) != 0 {
		t.Fatalf("unused bank = %+v", empty)
	}
	const cash = "cash"
	checkCashLines(t, read(cash), s)
	f.call(t, f.maker, path+"unknown", "", 422, "bank_account_unknown")
	f.call(t, checker("owner", auth.RoleApplicant), path+cash, "", 403, "role_missing")
	f.call(t, f.maker, path+cash, "{}", 405, "")
	s.pack.FractionalDigits = -1
	f.call(t, f.maker, path+cash, "", 500, "")
}

func checkCashLines(t *testing.T, got cashJournal, s *Requests) {
	t.Helper()
	if got.BankAccount != "cash" || got.LedgerAccount != "1030" || got.Currency != s.pack.Currency || len(got.Lines) != 3 {
		t.Fatalf("cash on hand = %+v", got)
	}
	first, second := got.Lines[0], got.Lines[1]
	if first.Reference == "" || first.Reference == second.Reference || first.Journal == second.Journal ||
		!first.RecordedAt.Equal(s.clock.Now()) || first.Side != debitSide || first.Amount != "1.00" ||
		!slices.Equal(first.Opposite, []voucherLine{{"4100", creditSide, "3.00"}, {"5100", creditSide, "2.00"}}) {
		t.Fatalf("cash receipt = %+v", first)
	}
	third := got.Lines[2]
	if second.Reference == third.Reference || second.Journal != third.Journal {
		t.Fatalf("expected two distinct cash lines for one payment: %+v", got.Lines)
	}
	want := []voucherLine{{"5100", debitSide, "0.60"}, {"5100", debitSide, "0.40"}}
	for _, line := range got.Lines[1:] {
		if line.Side != creditSide || line.Amount != "0.50" || !slices.Equal(line.Opposite, want) {
			t.Fatalf("cash payment = %+v", line)
		}
	}
}
