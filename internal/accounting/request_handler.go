package accounting

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
	"github.com/mtjikuzu/civiclevy/internal/idempotency"
)

// Shared officer request routes. Draft creation and editing belong to each kind.
const (
	RequestsPath = "/api/v1/accounting-requests/"
	WorkPath     = "/api/v1/accounting-work"
	staffScope   = "staff_scope"
	makerScope   = "maker"
)

// Handler exposes the common operations for registered kinds.
func (s *Requests) Handler() *httproute.Mux {
	read := httproute.GET(httproute.Access{
		Roles: s.pack.Permissions[readAccount], Ownership: "private_draft", Office: staffScope, RequiresPrincipal: true,
		Description: "Accounting staff see submitted work in their office and their own drafts.",
	})
	write := httproute.POST(httproute.Access{
		Roles: s.pack.Permissions[makeRequest], Ownership: makerScope, Office: staffScope, RequiresPrincipal: true,
		Description: "Only the maker with permission for the kind can change a draft in scope.",
	})
	decide := httproute.POST(httproute.Access{
		Roles: s.pack.Permissions[approveRequest], Ownership: "checker", Office: staffScope, RequiresPrincipal: true, SeparationOfDuty: true,
		Description: "A different officer in scope must hold the next approval role.",
	})
	mux := httproute.NewMux()
	const detail = RequestsPath + "{request}"
	if _, ok := s.kinds[extensionKind]; ok {
		mux.Handle(PaymentExtensionsPath, s.route(extensionKind), httproute.POST(s.extensionPolicy()))
	}
	if s.ledgerVouchers != nil {
		mux.Handle(LedgerVouchersPath, s.route(ledgerVoucherKind), write)
	}
	if s.penalties != nil {
		mux.Handle(PenaltiesPath, s.route(penaltyKind), write)
	}
	if s.waivers != nil {
		mux.Handle(WaiversPath, s.route(waiverKind), write)
	}
	if s.writeOffs != nil {
		mux.Handle(WriteOffsPath, s.route(writeOffKind), write)
	}
	if s.reinstatements != nil {
		mux.Handle(ReinstatementsPath, s.route(reinstatementKind), write)
	}
	if s.adjustments != nil {
		mux.Handle(AdjustmentsPath, s.route(draftState), write)
	}
	if s.reallocations != nil {
		mux.Handle(CreditReallocationsPath, s.route(creditReallocationKind), write)
	}
	if s.suspenseClearances != nil {
		mux.Handle(SuspenseClearancesPath, s.route(suspenseClearanceKind), write)
	}
	if s.reversals != nil {
		mux.Handle(ReversalsPath, s.route(reversalKind), write)
	}
	mux.Handle(detail, s.route(""), read)
	mux.Handle(WorkPath, s.route(""), read)
	maker := write
	maker.Access.Roles = slices.Concat(write.Access.Roles, s.pack.Permissions[reconcileBank], s.pack.Permissions[closePeriod])
	mux.Handle(detail+"/submission", s.route(pendingState), maker)
	mux.Handle(detail+"/decision", s.route(approveRequest), decide)
	mux.Handle(detail+"/cancellation", s.route(cancelledState), maker)
	mux.HandleUnattended("/", func(w http.ResponseWriter, r *http.Request) { api.WriteErrorProblem(w, r, domain.ErrNotFound) })
	return mux
}

func (s *Requests) route(next string) http.HandlerFunc {
	method := http.MethodGet
	var handler http.Handler = http.HandlerFunc(s.readHTTP)
	if next == ledgerVoucherKind {
		method = http.MethodPost
		handler = idempotency.New(s.store).WithReplayRefresh(s.replayVoucher).Handler(http.HandlerFunc(s.voucherHTTP))
	} else if next != "" {
		method = http.MethodPost
		handler = idempotency.New(s.store).Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			s.changeHTTP(w, r, next)
		}))
	}
	return s.protect(method, next, handler)
}

func (s *Requests) protect(method, next string, handler http.Handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		switch p, ok := auth.PrincipalFrom(r.Context()); {
		case r.Method != method:
			w.Header().Set("Allow", method)
			api.WriteProblem(w, r, api.Problem{Status: http.StatusMethodNotAllowed, Instance: api.RequestID(r.Context())})
		case !ok || p.ID == "":
			api.WriteErrorProblem(w, r, domain.ErrUnauthorized)
		case s.store == nil:
			api.WriteErrorProblem(w, r, domain.ErrUnavailable)
		default:
			if next != "" && next != ledgerVoucherKind && r.Header.Get(idempotency.HeaderKey) != "" {
				err := s.checkReplayAccess(r.Context(), routeChange(r, p, next))
				if err != nil {
					api.WriteErrorProblem(w, r, err)
					return
				}
			}
			handler.ServeHTTP(w, r)
		}
	}
}

func routeChange(r *http.Request, p auth.Principal, next string) requestChange {
	c := requestChange{actor: p, correlation: api.RequestID(r.Context()), reference: r.PathValue("request"), next: next}
	if next == waiverKind || next == writeOffKind || next == penaltyKind || next == extensionKind {
		c.kind, c.liability = next, r.PathValue("liability")
	}
	if next == reinstatementKind {
		c.kind, c.writeOff = next, r.PathValue("write_off")
	}
	if next == suspenseClearanceKind {
		c.kind, c.suspense = suspenseClearanceKind, r.PathValue("item")
	}
	if next == reversalKind {
		c.kind, c.journal = reversalKind, r.PathValue("journal_reference")
	}
	if next == draftState {
		c.kind, c.account = adjustmentKind, r.PathValue("account")
	}
	if next == creditReallocationKind {
		c.kind, c.account = creditReallocationKind, r.PathValue("account")
	}
	return c
}

func (s *Requests) readHTTP(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	ref := r.PathValue("request")
	var before int64
	if raw := r.URL.Query().Get("before"); ref == "" && raw != "" {
		var err error
		before, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || before < 1 {
			invalidRequestNumber(w, r, "/before")
			return
		}
	}
	result, err := s.read(ctx, p, api.RequestID(ctx), ref, before)
	writeRequestResult(w, r, result, err)
}

func (s *Requests) changeHTTP(w http.ResponseWriter, r *http.Request, next string) {
	if next == extensionKind {
		s.extensionHTTP(w, r)
		return
	}
	if next == penaltyKind {
		s.penaltyHTTP(w, r)
		return
	}
	if next == waiverKind {
		s.waiverHTTP(w, r)
		return
	}
	if next == writeOffKind || next == reinstatementKind {
		s.writeOffHTTP(w, r, next)
		return
	}
	if next == suspenseClearanceKind {
		s.suspenseClearanceHTTP(w, r)
		return
	}
	if next == reversalKind {
		s.reversalHTTP(w, r)
		return
	}
	if next == draftState {
		s.adjustmentHTTP(w, r)
		return
	}
	if next == creditReallocationKind {
		s.creditReallocationHTTP(w, r)
		return
	}
	if next == approveRequest {
		s.decisionHTTP(w, r)
		return
	}
	var body struct {
		Revision int `json:"revision"`
	}
	if err := api.DecodeJSON(r, &body); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	if body.Revision < 1 {
		invalidRequestNumber(w, r, "/revision")
		return
	}
	s.writeChange(w, r, requestChange{revision: body.Revision, next: next})
}

func (s *Requests) decisionHTTP(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Revision int    `json:"revision"`
		Decision string `json:"decision"`
		Reason   string `json:"reason"`
	}
	if err := api.DecodeJSON(r, &body); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	if body.Revision < 1 {
		invalidRequestNumber(w, r, "/revision")
		return
	}
	reason := strings.TrimSpace(body.Reason)
	var issue api.FieldError
	switch body.Decision {
	case voteApprove:
	case voteSendBack, voteReject:
		if reason == "" {
			issue = missingReason("Explain why the request cannot be approved.")
		}
	default:
		issue = api.FieldError{Pointer: "/decision", Reason: string(domain.CodeInvalid), Detail: "Choose approve, reject or send_back."}
	}
	if issue.Reason != "" {
		api.WriteProblem(w, r, api.Problem{Status: http.StatusUnprocessableEntity, Instance: api.RequestID(r.Context()), Errors: []api.FieldError{issue}})
		return
	}
	s.writeChange(w, r, requestChange{revision: body.Revision, next: approveRequest, decision: body.Decision, reason: reason})
}

func (s *Requests) writeChange(w http.ResponseWriter, r *http.Request, c requestChange) {
	ctx := r.Context()
	c.actor, _ = auth.PrincipalFrom(ctx)
	c.reference, c.correlation = r.PathValue("request"), api.RequestID(ctx)
	result, err := s.change(ctx, c)
	result.Payload = nil
	writeRequestResult(w, r, result, err)
}

func invalidRequestNumber(w http.ResponseWriter, r *http.Request, pointer string) {
	api.WriteProblem(w, r, api.Problem{Status: http.StatusUnprocessableEntity, Instance: api.RequestID(r.Context()),
		Errors: []api.FieldError{{Pointer: pointer, Reason: string(domain.CodeInvalid), Detail: "Supply a positive integer."}}})
}

func missingReason(detail string) api.FieldError {
	return api.FieldError{Pointer: "/reason", Reason: "reason_required", Detail: detail}
}

type requestIssues []api.FieldError

func (issues requestIssues) Error() string { return issues[0].Reason }

func writeRequestResult(w http.ResponseWriter, r *http.Request, result any, err error) {
	if issues, ok := errors.AsType[requestIssues](err); ok {
		api.WriteProblem(w, r, api.Problem{Status: http.StatusUnprocessableEntity, Instance: api.RequestID(r.Context()), Errors: issues})
		return
	}
	if err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(result)
}
