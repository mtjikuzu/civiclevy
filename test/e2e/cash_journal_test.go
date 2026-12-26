package e2e

import (
	"net/http"
	"slices"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
)

func TestJL45CashJournal(t *testing.T) {
	t.Parallel()
	a := startApp(t, newTestDatabase(t, "jl45cash").url)
	const receiptStep = "receipt"
	const maker = "accounting-a"
	const path = "/api/v1/cash-journals/"
	get := func(t *testing.T, code string) httpResult {
		t.Helper()
		return journeyCall(t, a, "cash journal", http.MethodGet, path+code, maker, "")
	}

	t.Run("chart code is not a bank account code", func(t *testing.T) {
		t.Parallel()
		journeyRequireProblemIssue(t, "unknown bank", get(t, "1010"), http.StatusUnprocessableEntity,
			"/bank_account", "bank_account_unknown")
	})

	t.Run("receipt shows all three credits in entry order", func(t *testing.T) {
		t.Parallel()
		const receipt = `{"type":"receipt","lines":[
			{"ledger_account":"1010","side":"debit","amount":"8.75"},
			{"ledger_account":"5100","side":"credit","amount":"1.25"},
			{"ledger_account":"4100","side":"credit","amount":"5.00"},
			{"ledger_account":"1030","side":"credit","amount":"2.50"}]}`
		create := journeyCall(t, a, receiptStep, http.MethodPost, accounting.LedgerVouchersPath, maker, receipt)
		draft := journeyDecodeResponse[accounting.Request](t, receiptStep, create, http.StatusOK)
		request := accounting.RequestsPath + draft.Reference
		submit := journeyCall(t, a, "submit", http.MethodPost, request+"/submission", maker, `{"revision":1}`)
		journeyStatus(t, "submit", submit, http.StatusOK)
		approve := journeyCall(t, a, "approve", http.MethodPost, request+"/decision", "accounting-supervisor-a",
			`{"revision":2,"decision":"approve"}`)
		journeyStatus(t, "approve", approve, http.StatusOK)

		type opposite struct {
			Account string `json:"ledger_account"`
			Side    string
			Amount  string
		}
		var journal struct {
			Lines []struct {
				Side     string
				Amount   string
				Opposite []opposite `json:"opposite_accounts"`
			}
		}
		read := get(t, "collections")
		journeyStatus(t, "collections", read, http.StatusOK)
		journeyDecode(t, "collections", read, &journal)
		want := []opposite{{"5100", "credit", "1.25"}, {"4100", "credit", "5.00"}, {"1030", "credit", "2.50"}}
		if len(journal.Lines) != 1 || journal.Lines[0].Side != "debit" || journal.Lines[0].Amount != "8.75" ||
			!slices.Equal(journal.Lines[0].Opposite, want) {
			t.Fatalf("cash journal = %+v", journal)
		}
	})
}
