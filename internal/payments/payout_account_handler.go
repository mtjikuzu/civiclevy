package payments

import (
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
	"github.com/mtjikuzu/civiclevy/internal/idempotency"
)

const (
	accessNone         = "none"
	accessOwnerOrStaff = "owner_or_staff"
)

var payoutAccountCreateAccess = httproute.Access{
	Roles:     []string{string(auth.RoleApplicant), RolePaymentsOfficer},
	Ownership: "owner_or_branch_staff", Office: accessNone,
	RequiresPrincipal: true,
	Description:       "The taxpayer applicant owner registers online, or a payments officer with an active office records a third-party account at a branch. An agent holding a mandate or another applicant receives 403 owner_only.",
}

var payoutAccountReadAccess = httproute.Access{
	Roles: []string{}, Ownership: accessOwnerOrStaff, Office: accessNone,
	RequiresPrincipal: true,
	Description:       "The taxpayer owner, an applicant with a current mandate for the taxpayer, or staff reads payout accounts with only the last four identifier characters. Another applicant receives 404.",
}

var payoutAccountVerifyAccess = httproute.Access{
	Roles:     []string{string(auth.RoleApplicant), RolePaymentsOfficer},
	Ownership: "owner_or_staff", Office: accessNone,
	SeparationOfDuty: true, RequiresPrincipal: true,
	Description: "A payments officer records a bank letter and a different payments officer confirms it, or starts and decides a provider check. The taxpayer owner or a payments officer starts a micro-deposit challenge and enters its code. A caller without an allowed role or ownership receives 403 role_missing or owner_only.",
}

var payoutAccountThirdPartyApprovalAccess = httproute.Access{
	Roles: []string{RolePaymentsOfficer}, Ownership: accessNone, Office: accessNone,
	SeparationOfDuty: true, RequiresPrincipal: true,
	Description: "Two different payments officers approve a third-party payout account recorded at a branch with a pack basis and evidence. The maker receives 403 maker_is_approver; a caller without the role receives 403 role_missing.",
}

var payoutAccountLinkRecordAccess = httproute.Access{
	Roles: []string{RolePaymentsOfficer}, Ownership: accessNone, Office: accessNone,
	RequiresPrincipal: true,
	Description:       "A payments officer with an active office records named taxpayers who may share one payout account blind index; a second payments officer approves the link. A caller without the role receives 403 role_missing.",
}

var payoutAccountLinkApprovalAccess = httproute.Access{
	Roles: []string{RolePaymentsOfficer}, Ownership: accessNone, Office: accessNone,
	SeparationOfDuty: true, RequiresPrincipal: true,
	Description: "A different payments officer approves a payout account link recorded by another officer. The recording maker receives 403 maker_is_approver; a caller without the role receives 403 role_missing.",
}

type payoutAccountHandler struct {
	svc *PayoutAccountService
}

// NewPayoutAccountHandler exposes payout account registration, verification and reads.
func NewPayoutAccountHandler(svc *PayoutAccountService) http.Handler {
	h := payoutAccountHandler{svc: svc}
	mux := httproute.NewMux()
	var create http.Handler = http.HandlerFunc(h.handleCreate)
	if svc != nil && svc.store != nil {
		create = idempotency.New(svc.store).Handler(create)
	}
	mux.Handle(PayoutAccountsPath, create.ServeHTTP, httproute.POST(payoutAccountCreateAccess))
	mux.Handle(PayoutAccountPath, h.handleGet, httproute.GET(payoutAccountReadAccess))
	verifyAccess := payoutAccountVerifyAccess
	if svc != nil && svc.pack != nil {
		verifyAccess.Roles = append([]string{string(auth.RoleApplicant)},
			svc.pack.Permissions[PermissionManagePayments]...)
	}
	mux.Handle(PayoutAccountVerificationPath, h.handleVerification, httproute.POST(verifyAccess))
	thirdPartyAccess := payoutAccountThirdPartyApprovalAccess
	if svc != nil && svc.pack != nil {
		thirdPartyAccess.Roles = svc.pack.Permissions[PermissionManagePayments]
	}
	mux.Handle(PayoutAccountThirdPartyApprovalPath, h.handleThirdPartyApproval, httproute.POST(thirdPartyAccess))
	linkRecordAccess := payoutAccountLinkRecordAccess
	linkApprovalAccess := payoutAccountLinkApprovalAccess
	if svc != nil && svc.pack != nil {
		linkRecordAccess.Roles = svc.pack.Permissions[PermissionManagePayments]
		linkApprovalAccess.Roles = svc.pack.Permissions[PermissionManagePayments]
	}
	mux.Handle(PayoutAccountLinksPath, h.handleRecordLink, httproute.POST(linkRecordAccess))
	mux.Handle(PayoutAccountLinkApprovalPath, h.handleLinkApproval, httproute.POST(linkApprovalAccess))
	disputeAccess := httproute.Access{Roles: []string{string(auth.RoleApplicant)}, Ownership: "owner", Office: accessNone, RequiresPrincipal: true}
	disputeAccess.Description = "Only the taxpayer owner may dispute a cooling payout account."
	liftAccess := verifyAccess
	if svc != nil && svc.pack != nil {
		liftAccess.Roles = append([]string(nil), svc.pack.Permissions[PermissionManagePayments]...)
	}
	liftAccess.Ownership = accessNone
	liftAccess.SeparationOfDuty = false
	liftAccess.Description = "Only a payments officer may lift a payout account suspension."
	mux.Handle(PayoutAccountDisputePath, h.change(payoutDisputed), httproute.POST(disputeAccess))
	mux.Handle(PayoutAccountSuspensionLiftPath, h.change(payoutLifted), httproute.POST(liftAccess))
	mux.Handle(TaxpayerPayoutAccountsPath, h.handleList, httproute.GET(payoutAccountReadAccess))
	mux.HandleUnattended("/", func(w http.ResponseWriter, r *http.Request) {
		api.WriteErrorProblem(w, r, domain.ErrNotFound)
	})
	return mux
}

func (h payoutAccountHandler) change(action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, ok := payoutPostPrincipal(w, r)
		if !ok {
			return
		}
		account, err := h.svc.resolvePayoutChange(r.Context(), actor, api.RequestID(r.Context()), r.PathValue("account"), action)
		if err != nil {
			writePayoutError(w, r, err)
			return
		}
		writePayoutJSON(w, http.StatusOK, account)
	}
}

func payoutPostPrincipal(w http.ResponseWriter, r *http.Request) (auth.Principal, bool) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		api.WriteProblem(w, r, api.Problem{Status: http.StatusMethodNotAllowed})
		return auth.Principal{}, false
	}
	return payoutAccountPrincipal(w, r)
}

func decodePayoutPost(w http.ResponseWriter, r *http.Request, req any) (auth.Principal, bool) {
	actor, ok := payoutPostPrincipal(w, r)
	if !ok {
		return auth.Principal{}, false
	}
	if err := api.DecodeJSON(r, req); err != nil {
		api.WriteErrorProblem(w, r, err)
		return auth.Principal{}, false
	}
	return actor, true
}

func (h payoutAccountHandler) handleCreate(w http.ResponseWriter, r *http.Request) {
	var req CreatePayoutAccountRequest
	actor, ok := decodePayoutPost(w, r, &req)
	if !ok {
		return
	}
	account, err := h.svc.Create(r.Context(), actor, api.RequestID(r.Context()), req)
	if err != nil {
		writePaymentError(w, r, err)
		return
	}
	writePaymentJSON(w, http.StatusCreated, account)
}

func (h payoutAccountHandler) handleGet(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		api.WriteProblem(w, r, api.Problem{Status: http.StatusMethodNotAllowed})
		return
	}
	actor, ok := paymentPrincipal(w, r)
	if !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	account, err := h.svc.Get(r.Context(), actor, api.RequestID(r.Context()), r.PathValue("account"))
	if err != nil {
		writePaymentError(w, r, err)
		return
	}
	writePaymentJSON(w, http.StatusOK, account)
}

func (h payoutAccountHandler) handleVerification(w http.ResponseWriter, r *http.Request) {
	var req PayoutAccountVerificationRequest
	actor, ok := decodePayoutPost(w, r, &req)
	if !ok {
		return
	}
	account, err := h.svc.Verify(r.Context(), actor, api.RequestID(r.Context()),
		r.PathValue("account"), req)
	if err != nil {
		writePaymentError(w, r, err)
		return
	}
	writePaymentJSON(w, http.StatusOK, account)
}

func (h payoutAccountHandler) handleThirdPartyApproval(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		api.WriteProblem(w, r, api.Problem{Status: http.StatusMethodNotAllowed})
		return
	}
	actor, ok := payoutAccountPrincipal(w, r)
	if !ok {
		return
	}
	account, err := h.svc.ApproveThirdParty(r.Context(), actor, api.RequestID(r.Context()),
		r.PathValue("account"))
	if err != nil {
		writePayoutError(w, r, err)
		return
	}
	writePayoutJSON(w, http.StatusOK, account)
}

func (h payoutAccountHandler) handleRecordLink(w http.ResponseWriter, r *http.Request) {
	var req CreatePayoutAccountLinkRequest
	actor, ok := decodePayoutPost(w, r, &req)
	if !ok {
		return
	}
	link, err := h.svc.RecordPayoutAccountLink(r.Context(), actor,
		api.RequestID(r.Context()), req)
	if err != nil {
		writePayoutError(w, r, err)
		return
	}
	writePaymentJSON(w, http.StatusCreated, link)
}

func (h payoutAccountHandler) handleLinkApproval(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		api.WriteProblem(w, r, api.Problem{Status: http.StatusMethodNotAllowed})
		return
	}
	actor, ok := payoutAccountPrincipal(w, r)
	if !ok {
		return
	}
	link, err := h.svc.ApprovePayoutAccountLink(r.Context(), actor,
		api.RequestID(r.Context()), r.PathValue("link"))
	if err != nil {
		writePayoutError(w, r, err)
		return
	}
	writePaymentJSON(w, http.StatusOK, link)
}

func (h payoutAccountHandler) handleList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		api.WriteProblem(w, r, api.Problem{Status: http.StatusMethodNotAllowed})
		return
	}
	actor, ok := paymentPrincipal(w, r)
	if !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	accounts, err := h.svc.ListByTaxpayer(r.Context(), actor, api.RequestID(r.Context()),
		r.PathValue("taxpayer_reference"))
	if err != nil {
		writePaymentError(w, r, err)
		return
	}
	writePaymentJSON(w, http.StatusOK, accounts)
}
