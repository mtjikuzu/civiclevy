package payments

import (
	"bytes"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
	"github.com/mtjikuzu/civiclevy/internal/idempotency"
)

// Refund claim API paths.
const (
	RefundClaimsPath         = "/api/v1/taxpayer-accounts/{account}/refund-claims"
	RefundClaimPath          = "/api/v1/refund-claims/{claim}"
	TaxpayerRefundClaimsPath = "/api/v1/taxpayers/{taxpayer_reference}/refund-claims"
)

var refundClaimAccess = httproute.Access{
	Roles: []string{string(auth.RoleApplicant), RoleRefundOfficer}, Ownership: accessOwnerOrStaff, Office: accessNone, RequiresPrincipal: true,
	Description: "The taxpayer owner, an agent with request_refund for this tax type today, or a refund officer may open and read claims.",
}

var refundClaimListAccess = httproute.Access{
	Roles: []string{string(auth.RoleApplicant), RoleRefundOfficer}, Ownership: "owner_or_staff_scoped", Office: "staff_scope", RequiresPrincipal: true,
	Description: "The taxpayer owner, an agent with request_refund for the claim's tax type today, or a refund officer in the account's office may read refund claims. Another applicant or an officer of another office receives 404.",
}

var refundRiskScoreAccess = httproute.Access{
	Roles: []string{RolePaymentsOfficer, RoleRefundOfficer, RoleRefundApprover}, Ownership: accessNone, Office: accessNone, RequiresPrincipal: true,
	Description: "Payments, refund and refund approver officers read a recorded refund risk score and every rule fact used.",
}

var refundClaimWithdrawalAccess = httproute.Access{
	Roles: []string{string(auth.RoleApplicant), RoleRefundOfficer, RoleRefundApprover}, Ownership: accessOwnerOrStaff, Office: accessNone, RequiresPrincipal: true,
	Description: "The taxpayer owner, an agent with request_refund for this tax type today, or a refund checker may withdraw or reject an unapproved claim.",
}

// NewRefundClaimHandler exposes refund intake, reads and closure before approval.
func NewRefundClaimHandler(db *Store, pack *countrypack.Pack, c clock.Clock, registry RegistryFacts, ledger LedgerFacts) http.Handler {
	s := refundClaims{db: db, pack: pack, clock: c, registry: registry, ledger: ledger, writer: audit.NewWriter(c)}
	access := refundClaimAccess
	listAccess := refundClaimListAccess
	withdrawalAccess := refundClaimWithdrawalAccess
	if pack != nil {
		roles := pack.Permissions[PermissionMakeRefundDecision]
		access.Roles = append([]string{string(auth.RoleApplicant)}, roles...)
		listAccess.Roles = append([]string{string(auth.RoleApplicant)}, roles...)
		withdrawalAccess.Roles = append([]string{string(auth.RoleApplicant)}, roles...)
		for _, role := range pack.Permissions[PermissionApproveRefund] {
			if !slices.Contains(withdrawalAccess.Roles, role) {
				withdrawalAccess.Roles = append(withdrawalAccess.Roles, role)
			}
		}
	}
	mux := httproute.NewMux()
	mux.Handle(RefundClaimsPath, s.guard(http.MethodPost, access, s.create), httproute.POST(access))
	mux.Handle(RefundClaimPath, s.guard(http.MethodGet, access, s.get), httproute.GET(access))
	mux.Handle(TaxpayerRefundClaimsPath, s.guard(http.MethodGet, listAccess, s.list), httproute.GET(listAccess))
	mux.Handle(RefundRiskScorePath, s.guardRiskScore(s.getRiskScore), httproute.GET(refundRiskScoreAccess))
	mux.Handle(RefundClaimWithdrawalPath, s.guardWithdrawal(withdrawalAccess, s.withdraw), httproute.POST(withdrawalAccess))
	return mux
}

func (s refundClaims) guardRiskScore(next refundEndpoint) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		actor, _ := auth.PrincipalFrom(r.Context())
		switch {
		case r.Method != http.MethodGet:
			w.Header().Set("Allow", http.MethodGet)
			api.WriteProblem(w, r, api.Problem{Status: http.StatusMethodNotAllowed})
		case actor.ID == "":
			api.WriteErrorProblem(w, r, domain.ErrUnauthorized)
		case !s.riskScoreAvailable():
			api.WriteErrorProblem(w, r, domain.ErrUnavailable)
		case !refundRiskReader(actor):
			err := domain.NewForbidden(domain.ReasonRoleMissing, "/roles", refundRiskScoreAccess.Description)
			api.WriteErrorProblem(w, r, s.refuse(r.Context(), actor, true, err))
		default:
			next(w, r, actor)
		}
	}
}

type refundEndpoint func(http.ResponseWriter, *http.Request, auth.Principal)

func (s refundClaims) guard(method string, access httproute.Access, next refundEndpoint) http.HandlerFunc {
	return s.guardWith(method, access, func(actor auth.Principal) bool {
		return actor.HasRole(auth.RoleApplicant) || s.officer(actor)
	}, next)
}

func (s refundClaims) guardWithdrawal(access httproute.Access, next refundEndpoint) http.HandlerFunc {
	return s.guardWith(http.MethodPost, access, func(actor auth.Principal) bool {
		return actor.HasRole(auth.RoleApplicant) || s.checker(actor)
	}, next)
}

func (s refundClaims) guardWith(method string, access httproute.Access,
	allowed func(auth.Principal) bool, next refundEndpoint,
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		actor, _ := auth.PrincipalFrom(r.Context())
		switch {
		case r.Method != method:
			w.Header().Set("Allow", method)
			api.WriteProblem(w, r, api.Problem{Status: http.StatusMethodNotAllowed})
		case actor.ID == "":
			api.WriteErrorProblem(w, r, domain.ErrUnauthorized)
		case s.db == nil || s.clock == nil || s.pack == nil || s.registry == nil || s.ledger == nil:
			api.WriteErrorProblem(w, r, domain.ErrUnavailable)
		case !allowed(actor):
			err := domain.NewForbidden(domain.ReasonRoleMissing, "/roles", access.Description)
			api.WriteErrorProblem(w, r, s.refuse(r.Context(), actor, method == http.MethodGet, err))
		default:
			next(w, r, actor)
		}
	}
}

func (s refundClaims) create(w http.ResponseWriter, r *http.Request, actor auth.Principal) {
	var req RefundClaimRequest
	var body bytes.Buffer
	keyed := r.Header.Get(idempotency.HeaderKey) != ""
	if keyed {
		r.Body = io.NopCloser(io.TeeReader(r.Body, &body))
	}
	if err := api.DecodeJSON(r, &req); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	input := RefundClaim{Amount: req.Amount, Currency: s.pack.Currency, AccountReference: r.PathValue("account"),
		PayoutAccountReference: strings.TrimSpace(req.PayoutAccountReference)}
	if keyed {
		if err := s.checkReplayScope(r.Context(), actor, input); err != nil {
			writePayoutError(w, r, s.refuse(r.Context(), actor, false, err))
			return
		}
		r.Body = io.NopCloser(&body)
	}
	idempotency.New(s.db).Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		claim, err := s.open(r.Context(), actor, input)
		if err != nil {
			writePayoutError(w, r, s.refuse(r.Context(), actor, false, err))
			return
		}
		w.Header().Set("Location", strings.Replace(RefundClaimPath, "{claim}", claim.Reference, 1))
		writePayoutJSON(w, http.StatusCreated, claim)
	})).ServeHTTP(w, r)
}

func (s refundClaims) get(w http.ResponseWriter, r *http.Request, actor auth.Principal) {
	claim, err := s.read(r.Context(), actor, r.PathValue("claim"))
	if err != nil {
		api.WriteErrorProblem(w, r, s.refuse(r.Context(), actor, true, err))
		return
	}
	if claim.RefusalReason == string(domain.ReasonJournalLockActive) {
		detail := "An accounting request blocked this refund."
		if claim.JournalLockRequest != "" {
			detail = "Request " + claim.JournalLockRequest + " blocked this refund."
		}
		api.WriteErrorProblem(w, r, domain.NewConflict(domain.ReasonJournalLockActive, "/taxpayer_reference", detail))
		return
	}
	writePayoutJSON(w, http.StatusOK, claim)
}

func (s refundClaims) list(w http.ResponseWriter, r *http.Request, actor auth.Principal) {
	claims, err := s.listByTaxpayer(r.Context(), actor, r.PathValue("taxpayer_reference"))
	if err != nil {
		api.WriteErrorProblem(w, r, s.refuse(r.Context(), actor, true, err))
		return
	}
	writePayoutJSON(w, http.StatusOK, claims)
}

func (s refundClaims) withdraw(w http.ResponseWriter, r *http.Request, actor auth.Principal) {
	idempotency.New(s.db).Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		claim, err := s.withdrawClaim(r.Context(), actor, r.PathValue("claim"))
		if err != nil {
			writePayoutError(w, r, s.refuse(r.Context(), actor, false, err))
			return
		}
		writePayoutJSON(w, http.StatusOK, claim)
	})).ServeHTTP(w, r)
}
