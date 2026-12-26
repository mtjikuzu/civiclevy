package e2e

import (
	"net/http"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
)

func TestJL45PrivateVoucherPostsDebitsFirst(t *testing.T) {
	t.Parallel()
	a := startApp(t, newTestDatabase(t, "jl45").url)
	const maker = "accounting-a"
	const supervisor = "accounting-supervisor-a"
	const body = `{"type":"payment","lines":[
    {"ledger_account":"1020","side":"credit","amount":"2.50"},
    {"ledger_account":"5100","side":"debit","amount":"2.00"},
    {"ledger_account":"4100","side":"debit","amount":"0.50"}]}`
	create := journeyCall(t, a, "draft", http.MethodPost, accounting.LedgerVouchersPath, maker, body)
	draft := journeyDecodeResponse[accounting.Request](t, "draft", create, http.StatusOK)
	work := journeyCall(t, a, "work", http.MethodGet, accounting.WorkPath, supervisor, "")
	if queue := journeyDecodeResponse[[]accounting.Request](t, "work", work, http.StatusOK); len(queue) != 0 {
		t.Fatalf("private draft visible to checker: %+v", queue)
	}
	path := accounting.RequestsPath + draft.Reference
	submit := journeyCall(t, a, "submit", http.MethodPost, path+"/submission", maker, `{"revision":1}`)
	journeyStatus(t, "submit", submit, http.StatusOK)
	approve := journeyCall(t, a, "approve", http.MethodPost, path+"/decision", supervisor, `{"revision":2,"decision":"approve"}`)
	journeyStatus(t, "approve", approve, http.StatusOK)
	read := journeyCall(t, a, "detail", http.MethodGet, path, maker, "")
	var detail struct {
		State   string
		Payload struct{ Lines []struct{ Side string } }
	}
	journeyStatus(t, "detail", read, http.StatusOK)
	journeyDecode(t, "detail", read, &detail)
	lines := detail.Payload.Lines
	if detail.State != "completed" || len(lines) != 3 || lines[0].Side != "debit" || lines[1].Side != "debit" || lines[2].Side != "credit" {
		t.Fatalf("completed voucher = %+v", detail)
	}
}
