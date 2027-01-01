package payments

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/approval"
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

	refundCacheControl        = "Cache-Control"
	refundCacheControlNoStore = "no-store"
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

var refundInformationRequestAccess = httproute.Access{
	Roles: []string{RoleRefundOfficer}, Ownership: accessNone, Office: accessNone, RequiresPrincipal: true,
	Description: "A refund officer asks the claimant for evidence, pausing the claim clock. A second request while one is open answers 409 information_outstanding and a caller without the role receives 403 role_missing.",
}

var refundInformationResponseAccess = httproute.Access{
	Roles: []string{string(auth.RoleApplicant), RoleRefundOfficer}, Ownership: accessOwnerOrStaff, Office: accessNone, RequiresPrincipal: true,
	Description: "The taxpayer owner or an agent with request_refund for the claim's tax type today answers an open information request, closing the pause. Another applicant receives 404 or 403.",
}

// NewRefundClaimHandler exposes refund intake, reads, information requests and closure before approval.
func NewRefundClaimHandler(db *Store, pack *countrypack.Pack, c clock.Clock, registry RegistryFacts, ledger LedgerFacts) http.Handler {
	s := refundClaims{db: db, pack: pack, clock: c, registry: registry, ledger: ledger, writer: audit.NewWriter(c)}
	access := refundClaimAccess
	listAccess := refundClaimListAccess
	withdrawalAccess := refundClaimWithdrawalAccess
	infoAccess := refundInformationRequestAccess
	responseAccess := refundInformationResponseAccess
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
		if len(roles) > 0 {
			infoAccess.Roles = append([]string(nil), roles...)
			responseAccess.Roles = append([]string{string(auth.RoleApplicant)}, roles...)
		}
	}
	mux := httproute.NewMux()
	mux.Handle(RefundClaimsPath, s.guard(http.MethodPost, access, s.create), httproute.POST(access))
	mux.Handle(RefundClaimPath, s.guard(http.MethodGet, access, s.get), httproute.GET(access))
	mux.Handle(TaxpayerRefundClaimsPath, s.guard(http.MethodGet, listAccess, s.list), httproute.GET(listAccess))
	statementAccess := s.statementAccess(pack)
	mux.Handle(RefundInterestStatementsPath,
		s.guard(http.MethodGet, statementAccess, s.interestStatementResponse),
		httproute.GET(statementAccess))
	mux.Handle(RefundRiskScorePath, s.guardRiskScore(s.getRiskScore), httproute.GET(refundRiskScoreAccess))
	mux.Handle(RefundClaimWithdrawalPath, s.guardWithdrawal(withdrawalAccess, s.withdraw), httproute.POST(withdrawalAccess))
	mux.Handle(RefundClaimRecommendationPath, s.commandGuard(s.handleRecommend),
		httproute.POST(refundRecommendationAccess(pack)))
	decision := idempotency.New(s.db).Handler(s.commandGuard(s.handleDecision))
	mux.Handle(RefundClaimDecisionPath, http.HandlerFunc(decision.ServeHTTP),
		httproute.POST(refundDecisionAccess(pack)))
	mux.Handle(RefundClaimInformationRequestsPath, s.guard(http.MethodPost, infoAccess, s.postInformationRequest),
		httproute.POST(infoAccess))
	mux.Handle(RefundClaimInformationRequestResponsePath,
		s.guard(http.MethodPost, responseAccess, s.submitInformationResponse),
		httproute.POST(responseAccess))
	s.verificationRoutes(mux)
	mux.Handle(RefundClaimVerificationOutcomePath,
		s.commandGuard(s.handleVerificationOutcome),
		httproute.POST(refundVerificationOutcomeAccess(pack)))
	mux.Handle(RefundClaimLaneOverridePath,
		s.commandGuard(s.handleLaneOverride),
		httproute.POST(refundLaneOverrideAccess(pack)))
	s.enrichmentAnswerRoutes(mux)
	return mux
}

func (s refundClaims) guardRiskScore(next refundEndpoint) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(refundCacheControl, refundCacheControlNoStore)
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
			if actor.HasRole(auth.RoleApplicant) {
				err = domain.ErrNotFound
			}
			api.WriteErrorProblem(w, r, s.refuse(r.Context(), actor, true, err))
		default:
			next(w, r, actor)
		}
	}
}

func refundOfficerRoles(pack *countrypack.Pack) []string {
	roles := []string{RoleRefundOfficer}
	if pack != nil && len(pack.Permissions[PermissionMakeRefundDecision]) > 0 {
		roles = append([]string(nil), pack.Permissions[PermissionMakeRefundDecision]...)
	}
	return roles
}

func refundRecommendationAccess(pack *countrypack.Pack) httproute.Access {
	return httproute.Access{
		Roles: refundOfficerRoles(pack), Ownership: accessNone, Office: accessNone, RequiresPrincipal: true,
		Description: "A refund officer records a recommendation on a reserved or pending approval claim and opens its banded approval review.",
	}
}

func refundVerificationOutcomeAccess(pack *countrypack.Pack) httproute.Access {
	return httproute.Access{
		Roles: refundOfficerRoles(pack), Ownership: accessNone, Office: accessNone, RequiresPrincipal: true,
		Description: "A refund officer records the outcome of verifying an amber or red claim with evidence and opens its banded approval review.",
	}
}

func refundLaneOverrideAccess(pack *countrypack.Pack) httproute.Access {
	return httproute.Access{
		Roles: refundOfficerRoles(pack), Ownership: accessNone, Office: accessNone,
		SeparationOfDuty: true, RequiresPrincipal: true,
		Description: "A refund officer proposes a lower risk lane for a verifying claim and a second refund officer agrees with a rationale.",
	}
}

func refundDecisionAccess(pack *countrypack.Pack) httproute.Access {
	return httproute.Access{
		Roles: refundApprovalRoles(pack), Ownership: accessNone, Office: accessNone,
		SeparationOfDuty: true, RequiresPrincipal: true,
		Description: "An officer whose role satisfies the current level of the pinned refund approval chain decides the claim. The maker receives 403 maker_is_approver.",
	}
}

func refundApprovalRoles(pack *countrypack.Pack) []string {
	if pack == nil {
		return nil
	}
	review, err := pack.PaymentsApproval(refundApprovalKind)
	if err != nil {
		return nil
	}
	var roles []string
	add := func(levels []approval.Level) {
		for _, level := range levels {
			if !slices.Contains(roles, level.Role) {
				roles = append(roles, level.Role)
			}
		}
	}
	if review.Schedule.Bands != nil {
		for _, band := range review.Schedule.Bands {
			add(band.Chain)
		}
	} else {
		add(review.Schedule.Chain)
	}
	slices.Sort(roles)
	return roles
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
		w.Header().Set(refundCacheControl, refundCacheControlNoStore)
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

func (s refundClaims) commandGuard(next refundEndpoint) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(refundCacheControl, refundCacheControlNoStore)
		actor, _ := auth.PrincipalFrom(r.Context())
		switch {
		case r.Method != http.MethodPost:
			w.Header().Set("Allow", http.MethodPost)
			api.WriteProblem(w, r, api.Problem{Status: http.StatusMethodNotAllowed})
		case actor.ID == "":
			api.WriteErrorProblem(w, r, domain.ErrUnauthorized)
		case s.db == nil || s.clock == nil || s.pack == nil || s.writer == nil:
			api.WriteErrorProblem(w, r, domain.ErrUnavailable)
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
	claim, err := s.read(r.Context(), actor, r.PathValue(refundClaimPathParam))
	if err != nil {
		api.WriteErrorProblem(w, r, s.refuse(r.Context(), actor, true, err))
		return
	}
	if claim.State == refundRefused && claim.RefusalReason == string(domain.ReasonJournalLockActive) {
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

func (s refundClaims) postInformationRequest(w http.ResponseWriter, r *http.Request, actor auth.Principal) {
	idempotency.New(s.db).Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req RefundInformationRequestInput
		if err := api.DecodeJSON(r, &req); err != nil {
			api.WriteErrorProblem(w, r, err)
			return
		}
		request, err := s.openInformationRequest(r.Context(), actor, r.PathValue("claim"), req)
		if err != nil {
			writePayoutError(w, r, s.refuse(r.Context(), actor, false, err))
			return
		}
		writePayoutJSON(w, http.StatusCreated, request)
	})).ServeHTTP(w, r)
}

func (s refundClaims) submitInformationResponse(w http.ResponseWriter, r *http.Request, actor auth.Principal) {
	idempotency.New(s.db).Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		number, err := strconv.Atoi(r.PathValue("number"))
		if err != nil {
			api.WriteErrorProblem(w, r, domain.ErrNotFound)
			return
		}
		var req RefundInformationRequestResponse
		if err := api.DecodeJSON(r, &req); err != nil {
			api.WriteErrorProblem(w, r, err)
			return
		}
		request, err := s.respondInformationRequest(r.Context(), actor, r.PathValue("claim"), number, req)
		if err != nil {
			writePayoutError(w, r, s.refuse(r.Context(), actor, false, err))
			return
		}
		writePayoutJSON(w, http.StatusOK, request)
	})).ServeHTTP(w, r)
}

func (s refundClaims) handleRecommend(w http.ResponseWriter, r *http.Request, actor auth.Principal) {
	var req RefundRecommendationRequest
	if err := api.DecodeJSON(r, &req); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	claim, err := s.recommend(r.Context(), actor, r.PathValue(refundClaimPathParam), req)
	if err != nil {
		writePayoutError(w, r, s.refuseDecision(r.Context(), actor,
			r.PathValue(refundClaimPathParam), refundClaimRecommendedAction, err))
		return
	}
	writePayoutJSON(w, http.StatusOK, claim)
}

func (s refundClaims) handleDecision(w http.ResponseWriter, r *http.Request, actor auth.Principal) {
	var req RefundDecisionRequest
	if err := api.DecodeJSON(r, &req); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	claim, err := s.decide(r.Context(), actor, r.PathValue(refundClaimPathParam), req)
	if err != nil {
		writePayoutError(w, r, s.refuseDecision(r.Context(), actor,
			r.PathValue(refundClaimPathParam), RefundClaimDecidedAction, err))
		return
	}
	writePayoutJSON(w, http.StatusOK, claim)
}

func (s refundClaims) handleVerificationOutcome(w http.ResponseWriter, r *http.Request, actor auth.Principal) {
	var req RefundVerificationOutcomeRequest
	if err := api.DecodeJSON(r, &req); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	reference := r.PathValue(refundClaimPathParam)
	claim, err := s.recordVerificationOutcome(r.Context(), actor, reference, req)
	if err != nil {
		writePayoutError(w, r, s.refuseDecision(r.Context(), actor,
			reference, refundVerificationOutcomePurpose, err))
		return
	}
	writePayoutJSON(w, http.StatusOK, claim)
}

func (s refundClaims) handleLaneOverride(w http.ResponseWriter, r *http.Request, actor auth.Principal) {
	var req RefundLaneOverrideRequest
	if err := api.DecodeJSON(r, &req); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	reference := r.PathValue(refundClaimPathParam)
	override, err := s.overrideRefundLane(r.Context(), actor, reference, req)
	if err != nil {
		writePayoutError(w, r, s.refuseDecision(r.Context(), actor,
			reference, refundLaneOverridePurpose, err))
		return
	}
	writePayoutJSON(w, http.StatusOK, override)
}

func (s refundClaims) refuseDecision(ctx context.Context, actor auth.Principal,
	target, purpose string, cause error,
) error {
	reason, err := refusalReason(cause)
	if err != nil {
		return err
	}
	event := refundEvent(ctx, actor)
	event.Target, event.Reason, event.Purpose = target, reason, purpose
	writeErr := s.db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return s.writer.RecordActionFailed(ctx, tx, event)
	})
	if writeErr != nil {
		return writeErr
	}
	return cause
}
