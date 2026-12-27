package accounting

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

const (
	noRouteScope   = "none"
	assignedOffice = "assigned"
)

// Shared ledger reads for officers.
const (
	PeriodPath         = "/api/v1/accounting-periods/{period}"
	TrialBalancePath   = PeriodPath + "/trial-balance"
	SuspenseItemsPath  = "/api/v1/suspense-items"
	SuspenseItemPath   = SuspenseItemsPath + "/{item}"
	LedgerAccountsPath = "/api/v1/ledger-accounts"
	LedgerAccountPath  = LedgerAccountsPath + "/{code}"
	LedgerInquiryPath  = LedgerAccountPath + "/ledger"
	CashJournalPath    = "/api/v1/cash-journals/{bank_account}"
)

// NewPeriodHandler reads an existing posting month without opening one.
func NewPeriodHandler(st *Store, pack *countrypack.Pack, writer *audit.Writer) http.Handler {
	reader := ledgerReader{store: st, pack: pack, writer: writer, kind: periodKind}
	mux := httproute.NewMux()
	mux.Handle(PeriodPath, reader.serve, reader.access("accounting periods"))
	trial := reader
	trial.kind = trialBalanceKind
	mux.Handle(TrialBalancePath, trial.serve, trial.access("trial balances"))
	year := reader
	year.kind = yearCloseKind
	mux.Handle(FiscalYearPath, year.serve, year.access("fiscal year closes"))
	statement := reader
	statement.kind = financialStatementKind
	mux.Handle(FinancialStatementsPath, statement.serve, statement.access("financial statements"))
	return mux
}

// NewChartHandler serves the chart and suspense queue for officers with account read permission.
func NewChartHandler(st *Store, pack *countrypack.Pack, writer *audit.Writer) http.Handler {
	reader := ledgerReader{store: st, pack: pack, writer: writer, kind: "ledger_account"}
	access := reader.access("the shared chart")
	mux := httproute.NewMux()
	mux.Handle(LedgerAccountsPath, reader.serve, access)
	mux.Handle(LedgerAccountPath, reader.serve, access)
	inquiry := reader
	inquiry.kind = inquiryKind
	mux.Handle(LedgerInquiryPath, inquiry.serve, inquiry.access("the ledger"))
	suspense := reader
	suspense.kind = suspenseKind
	queueAccess := suspense.access("the suspense queue")
	mux.Handle(SuspenseItemsPath, suspense.serve, queueAccess)
	mux.Handle(SuspenseItemPath, suspense.serve, queueAccess)
	cash := reader
	cash.kind = cashJournalKind
	mux.Handle(CashJournalPath, cash.serve, cash.access("cash journals"))
	references := cashReferenceHandler{store: st, pack: pack}
	mux.Handle(CashLineBankReferencePath, references.serve, httproute.POST(httproute.Access{
		Roles: pack.Permissions[reconcileBank], Ownership: noRouteScope, Office: assignedOffice,
		RequiresPrincipal: true, Description: reconcileBankDescription,
	}))
	return mux
}

func (s ledgerReader) access(resource string) httproute.MethodAccess {
	return httproute.GET(httproute.Access{
		Roles: s.pack.Permissions[readAccount], Ownership: noRouteScope, Office: assignedOffice, RequiresPrincipal: true,
		Description: "Officers with read_account permission and an assigned office can read " + resource + ".",
	})
}

func (s ledgerReader) pathKey(r *http.Request) string {
	switch s.kind {
	case suspenseKind:
		return r.PathValue("item")
	case cashJournalKind:
		return r.PathValue("bank_account")
	case chainKind:
		return r.PathValue("account")
	case journalKind:
		return r.PathValue("journal_reference")
	case yearCloseKind, financialStatementKind:
		return r.PathValue("year")
	case periodKind, trialBalanceKind:
		return r.PathValue("period")
	}
	return r.PathValue("code")
}

func (s ledgerReader) serve(w http.ResponseWriter, r *http.Request) {
	id := api.RequestID(r.Context())
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		api.WriteProblem(w, r, api.Problem{Status: http.StatusMethodNotAllowed, Instance: id})
		return
	}
	actor, _ := auth.PrincipalFrom(r.Context())
	key := s.pathKey(r)
	params := r.URL.Query()
	enabled := func(name string) bool { return params.Get(name) == "true" }
	result, err := s.read(r.Context(), ledgerRequest{
		actor: actor, requestID: id, key: key, final: enabled("final"),
		after: params.Get("after"), query: params.Get("q"), search: s.kind != suspenseKind && key == "" && params.Has("q"),
		statement: params.Get("kind"), period: params.Get("period"), subsidiary: enabled("subsidiary"), journals: enabled("journals"),
		voucher: params.Get("voucher_number"), reference: params.Get("journal_reference"),
	})
	switch {
	case errors.Is(err, errShortQuery):
		writeLedgerIssue(w, r, "/q", errShortQuery, "enter at least two characters")
	case errors.Is(err, errStatementKind):
		writeLedgerIssue(w, r, "/kind", errStatementKind, "choose performance, position or cash_flow")
	case errors.Is(err, errInvalidPeriod):
		writeLedgerIssue(w, r, "/period", errInvalidPeriod, "enter a posting month as YYYY-MM")
	case errors.Is(err, errUnknownBank):
		writeLedgerIssue(w, r, "/bank_account", errUnknownBank, "choose a bank account from the pack")
	case err != nil:
		api.WriteErrorProblem(w, r, err)
	default:
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(result)
	}
}

func writeLedgerIssue(w http.ResponseWriter, r *http.Request, pointer string, reason error, detail string) {
	api.WriteProblem(w, r, api.Problem{
		Status: http.StatusUnprocessableEntity, Instance: api.RequestID(r.Context()), Detail: api.SafeDetail(http.StatusUnprocessableEntity),
		Errors: []api.FieldError{{Pointer: pointer, Reason: reason.Error(), Detail: detail}},
	})
}
