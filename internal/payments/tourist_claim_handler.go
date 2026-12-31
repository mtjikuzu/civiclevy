package payments

import (
	"context"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
	"github.com/mtjikuzu/civiclevy/internal/idempotency"
)

var touristAccess = httproute.Access{
	Roles:     []string{RolePaymentsOfficer, RoleRefundOfficer, RoleRefundOperator},
	Ownership: accessNone, Office: accessNone, RequiresPrincipal: true,
	Description: "Payments officers, refund officers and refund operators may issue and read tourist claims.",
}

type touristClaimHandler struct {
	db       *Store
	pack     *countrypack.Pack
	clock    clock.Clock
	registry RegistryFacts
	writer   *audit.Writer
}

// NewTouristClaimHandler checks access before replay and never caches a verification code.
func NewTouristClaimHandler(db *Store, pack *countrypack.Pack, c clock.Clock, registry RegistryFacts) http.Handler {
	h := touristClaimHandler{db: db, pack: pack, clock: c, registry: registry, writer: audit.NewWriter(c)}
	create := idempotency.New(db).WithoutReplayFields("verification_code").Handler(http.HandlerFunc(h.create))
	mux := httproute.NewMux()
	mux.Handle(TouristClaimsPath, h.authorize(http.MethodPost, create.ServeHTTP), httproute.POST(touristAccess))
	mux.Handle(TouristClaimPath, h.authorize(http.MethodGet, h.get), httproute.GET(touristAccess))
	return mux
}

func (h touristClaimHandler) authorize(method string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != method {
			w.Header().Set("Allow", method)
			api.WriteProblem(w, r, api.Problem{Status: http.StatusMethodNotAllowed})
			return
		}
		actor, ok := auth.PrincipalFrom(r.Context())
		if !ok || actor.ID == "" {
			api.WriteErrorProblem(w, r, domain.ErrUnauthorized)
			return
		}
		if h.db == nil || h.clock == nil || h.pack == nil || h.registry == nil {
			api.WriteErrorProblem(w, r, domain.ErrUnavailable)
			return
		}
		if !slices.ContainsFunc(touristAccess.Roles, func(role string) bool { return actor.HasRole(auth.Role(role)) }) {
			h.refuse(w, r, domain.NewForbidden(domain.ReasonRoleMissing, "/roles", touristAccess.Description), nil)
			return
		}
		next(w, r)
	}
}

func claimAuditEvent(r *http.Request) audit.Event {
	actor, _ := auth.PrincipalFrom(r.Context())
	event := audit.Event{Actor: actor.ID, Office: string(actor.Office), Channel: audit.ChannelStaff,
		Correlation: api.RequestID(r.Context()), TargetKind: touristClaimKind, Target: touristClaimKind, Purpose: TouristClaimIssuedAction}
	if r.Method == http.MethodGet {
		event.Target = r.PathValue("claim")
		event.Purpose = audit.PurposeReadDetail
	}
	return event
}

func (h touristClaimHandler) refuse(w http.ResponseWriter, r *http.Request, err error, issues []api.FieldError) {
	fields := issues
	if err != nil {
		var ok bool
		fields, ok = api.ConflictFields(err)
		if !ok {
			api.WriteErrorProblem(w, r, err)
			return
		}
	}
	event := claimAuditEvent(r)
	event.Reason = fields[0].Reason
	auditErr := h.db.WithTx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if r.Method == http.MethodGet {
			return h.writer.RecordReadDenied(ctx, tx, event)
		}
		return h.writer.RecordActionFailed(ctx, tx, event)
	})
	if auditErr != nil {
		api.WriteErrorProblem(w, r, auditErr)
		return
	}
	if err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	api.WriteProblem(w, r, api.Problem{Status: http.StatusUnprocessableEntity, Detail: api.SafeDetail(http.StatusUnprocessableEntity),
		Instance: api.RequestID(r.Context()), Errors: issues})
}

func (h touristClaimHandler) create(w http.ResponseWriter, r *http.Request) {
	actor, _ := auth.PrincipalFrom(r.Context())
	if err := refuseExpiredOperatorForPrincipal(r.Context(), h.db, h.pack, h.clock.Now(), actor.ID); err != nil {
		h.refuse(w, r, err, nil)
		return
	}
	var req TouristClaimRequest
	if err := api.DecodeJSON(r, &req); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	input, issues, err := validateTouristClaim(h.pack, req)
	if err == nil && len(issues) == 0 {
		issues, err = checkSellerRegistrations(r.Context(), h.registry, input.Invoices)
	}
	if err != nil || len(issues) > 0 {
		h.refuse(w, r, err, issues)
		return
	}
	claim, err := h.issue(r.Context(), input, actor)
	if err != nil {
		h.refuse(w, r, err, nil)
		return
	}
	w.Header().Set("Location", TouristClaimsPath+"/"+claim.Reference)
	writePaymentJSON(w, http.StatusCreated, claim)
}

func checkSellerRegistrations(ctx context.Context, registry RegistryFacts,
	lines []TouristInvoice,
) ([]api.FieldError, error) {
	checked := make(map[string]VATStatus)
	var issues []api.FieldError
	for i, line := range lines {
		seller := line.SellerRegistration
		if _, ok := checked[seller]; !ok {
			status, err := registry.SellerVATStatus(ctx, seller)
			if err != nil {
				return nil, err
			}
			checked[seller] = status
		}
		if checked[seller] != VATStatusActive {
			issues = append(issues, sellerIssue(i))
		}
	}
	return issues, nil
}

func (h touristClaimHandler) get(w http.ResponseWriter, r *http.Request) {
	claim, err := h.read(r.Context(), claimAuditEvent(r))
	if err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	writePaymentJSON(w, http.StatusOK, claim)
}
