package accounting

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

// Account and journal inquiry routes.
const (
	RegistrationAccountsPath     = "/api/v1/registrations/{registration_reference}/taxpayer-accounts"
	TaxpayerAccountPath          = "/api/v1/taxpayer-accounts/{account}"
	TaxpayerAccountStatementPath = "/api/v1/taxpayer-accounts/{account}/statement"
	JournalPath                  = "/api/v1/journals/{journal_reference}"
	ChainVerificationPath        = "/api/v1/account-chains/{account}/verification"
)

// ScopeLookup returns current registry authority for a self-service read.
type ScopeLookup func(context.Context, string, domain.PrincipalID) (domain.PrincipalID, []AccountMandate, error)

// NewAccountHandler exposes the taxpayer subledger, liability inquiry and officer journal drill-down.
func NewAccountHandler(st *Store, pack *countrypack.Pack, c clock.Clock, lookup ScopeLookup, office OfficeLookup) http.Handler {
	accounts := accountReader{st, pack, c, lookup, office}
	liabilities := liabilityReader{accounts}
	journals := ledgerReader{store: st, pack: pack, writer: audit.NewWriter(c), kind: journalKind, office: office}
	roles := pack.Permissions[readAccount]
	access := httproute.GET(httproute.Access{
		Roles: append([]string{string(auth.RoleApplicant)}, roles...), Ownership: "owner_or_staff_scoped", Office: staffScope, RequiresPrincipal: true,
		Description: "The owner, an agent with read_account for this tax type today, or an officer with read_account in the registration office.",
	})
	mux := httproute.NewMux()
	mux.Handle(RegistrationAccountsPath, accounts.serve, access)
	mux.Handle(TaxpayerAccountPath, accounts.serve, access)
	mux.Handle(AccountLiabilitiesPath, liabilities.serveAccount, access)
	mux.Handle(LiabilityPath, liabilities.serve, access)
	mux.Handle(TaxpayerAccountStatementPath, accounts.serveStatement, access)
	receipts := receiptReader{accounts}
	mux.Handle(AccountReceiptsPath, receipts.serveAccountReceipts, access)
	mux.Handle(ReceiptPath, receipts.serveReceipt, access)
	mux.Handle(AccountCreditsPath, receipts.serveAccountCredits, access)
	access.Access.Description = "The owner, an agent with read_account for every tax type today, or an officer with read_account in every account's office."
	mux.Handle(AccountBalancePath, accounts.serve, access)
	mux.Handle(RefundableBalancesPath, accounts.serveRefundableBalances, httproute.GET(httproute.Access{
		Roles: roles, Ownership: noRouteScope, Office: assignedOffice, RequiresPrincipal: true,
		Description: "Officers with read_account permission and an assigned office can search accounts by refundable balance.",
	}))
	mux.Handle(ConsolidatedStatementPath, accounts.serveConsolidatedStatement, access)
	chains := journals
	chains.kind = chainKind
	mux.Handle(ChainVerificationPath, chains.serve, httproute.GET(httproute.Access{
		Roles: roles, Ownership: noRouteScope, Office: staffScope, RequiresPrincipal: true,
		Description: "Officers with read_account in the account's registration office.",
	}))
	mux.Handle(JournalPath, journals.serve, httproute.GET(httproute.Access{
		Roles: roles, Ownership: noRouteScope, Office: staffScope, RequiresPrincipal: true,
		Description: "Officers with read_account and an assigned office covering every taxpayer account in the journal.",
	}))
	return mux
}

func (s accountReader) serve(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		api.WriteProblem(w, r, api.Problem{Status: http.StatusMethodNotAllowed, Instance: api.RequestID(ctx)})
		return
	}
	actor, _ := auth.PrincipalFrom(ctx)
	request := AccountRead{Actor: actor, RequestID: api.RequestID(ctx), Account: r.PathValue("account")}
	if request.Taxpayer = r.PathValue("taxpayer_reference"); request.Taxpayer != "" {
		s.serveBalance(w, r, request)
		return
	}
	result, err := s.read(ctx, request, r.PathValue("registration_reference"))
	if err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(result)
}
