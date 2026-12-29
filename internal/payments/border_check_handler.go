package payments

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const borderCheckAccessDescription = "Only a customs officer validates a claim's exit and records its inspection; " +
	"a refund operator receives 403 operator_cannot_validate and another caller receives 403 role_missing."

const rolesPointer = "/roles"

type borderCheckHandler struct {
	db     *Store
	pack   *countrypack.Pack
	clock  clock.Clock
	writer *audit.Writer
}

type borderCommand struct {
	actor     auth.Principal
	requestID string
	claim     string
}

type claimTransition struct {
	actor     auth.Principal
	requestID string
	before    storedTouristClaim
	after     storedTouristClaim
	action    string
	changed   []string
}

type borderCheckDraft struct {
	claim         string
	officer       string
	residencyRule string
	decision      exitDecision
	at            time.Time
}

// NewBorderCheckHandler exposes the border exit check and the inspection record.
func NewBorderCheckHandler(db *Store, pack *countrypack.Pack, c clock.Clock) http.Handler {
	h := borderCheckHandler{db: db, pack: pack, clock: c, writer: audit.NewWriter(c)}
	access := borderCheckAccess(pack)
	mux := httproute.NewMux()
	mux.Handle(TouristClaimExitChecksPath, h.authorize(http.MethodPost, h.exitCheck), httproute.POST(access))
	mux.Handle(TouristClaimInspectionPath, h.authorize(http.MethodPost, h.inspection), httproute.POST(access))
	return mux
}

func borderCheckAccess(pack *countrypack.Pack) httproute.Access {
	return httproute.Access{
		Roles: validateExitRoles(pack), Ownership: accessNone, Office: accessNone, RequiresPrincipal: true,
		Description: borderCheckAccessDescription,
	}
}

func validateExitRoles(pack *countrypack.Pack) []string {
	if pack != nil && len(pack.Permissions[PermissionValidateExit]) > 0 {
		return slices.Clone(pack.Permissions[PermissionValidateExit])
	}
	return []string{RoleCustomsOfficer}
}

func (h borderCheckHandler) authorize(method string, next http.HandlerFunc) http.HandlerFunc {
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
		if h.db == nil || h.clock == nil || h.pack == nil {
			api.WriteErrorProblem(w, r, domain.ErrUnavailable)
			return
		}
		if actor.HasRole(auth.Role(RoleRefundOperator)) {
			h.refuse(w, r, domain.NewForbidden(domain.ReasonOperatorCannotValidate, rolesPointer,
				"A refund operator cannot validate an exit."))
			return
		}
		if !hasAnyRole(actor, validateExitRoles(h.pack)) {
			h.refuse(w, r, domain.NewForbidden(domain.ReasonRoleMissing, rolesPointer, "A customs officer role is required."))
			return
		}
		next(w, r)
	}
}

func hasAnyRole(actor auth.Principal, roles []string) bool {
	return slices.ContainsFunc(roles, func(role string) bool { return actor.HasRole(auth.Role(role)) })
}

func (h borderCheckHandler) exitCheck(w http.ResponseWriter, r *http.Request) {
	var req TouristExitCheckRequest
	if !decodeBorderRequest(w, r, &req) {
		return
	}
	claim, err := h.checkExit(r.Context(), borderCommandFor(r), req)
	h.writeBorderClaim(w, r, claim, err)
}

func (h borderCheckHandler) inspection(w http.ResponseWriter, r *http.Request) {
	var req TouristInspectionRequest
	if !decodeBorderRequest(w, r, &req) {
		return
	}
	claim, err := h.recordInspection(r.Context(), borderCommandFor(r), req)
	h.writeBorderClaim(w, r, claim, err)
}

func decodeBorderRequest(w http.ResponseWriter, r *http.Request, req any) bool {
	if err := api.DecodeJSON(r, req); err != nil {
		api.WriteErrorProblem(w, r, err)
		return false
	}
	return true
}

func (h borderCheckHandler) writeBorderClaim(w http.ResponseWriter, r *http.Request, claim TouristClaim, err error) {
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	writePayoutJSON(w, http.StatusOK, claim)
}

func borderCommandFor(r *http.Request) borderCommand {
	actor, _ := auth.PrincipalFrom(r.Context())
	return borderCommand{actor: actor, requestID: api.RequestID(r.Context()), claim: r.PathValue("claim")}
}

type exitCheckOutcome struct {
	view    TouristClaim
	refusal error
}

type borderFinalize struct {
	atBorder      storedTouristClaim
	decision      exitDecision
	residencyRule string
	at            time.Time
}

func (h borderCheckHandler) checkExit(ctx context.Context, cmd borderCommand,
	req TouristExitCheckRequest,
) (TouristClaim, error) {
	normalized, issues := normalizeExitCheckRequest(req)
	if len(issues) > 0 {
		return TouristClaim{}, newBorderValidationError(issues...)
	}
	var outcome exitCheckOutcome
	err := h.db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		outcome, err = h.runExitCheck(ctx, tx, cmd, normalized, h.clock.Now().UTC())
		return err
	})
	if err != nil {
		return TouristClaim{}, err
	}
	if outcome.refusal != nil {
		return outcome.view, outcome.refusal
	}
	return outcome.view, nil
}

func (h borderCheckHandler) runExitCheck(ctx context.Context, tx pgx.Tx, cmd borderCommand,
	req TouristExitCheckRequest, now time.Time,
) (exitCheckOutcome, error) {
	row, err := lockTouristClaim(ctx, tx, cmd.claim)
	if err != nil {
		return exitCheckOutcome{}, err
	}
	if !h.verificationCodeMatches(tx, row.CodeHash, req.VerificationCode) {
		return exitCheckOutcome{}, newBorderValidationError(verificationCodeFieldError())
	}
	if err := claimReadyForCheck(row); err != nil {
		return exitCheckOutcome{}, err
	}
	decision, err := h.decideCheck(ctx, tx, row, req, now)
	if err != nil {
		return exitCheckOutcome{}, err
	}
	atBorder, err := h.moveToBorder(ctx, tx, cmd, row)
	if err != nil {
		return exitCheckOutcome{}, err
	}
	view, err := h.finishBorderCheck(ctx, tx, cmd, borderFinalize{
		atBorder: atBorder, decision: decision, residencyRule: req.ResidencyRule, at: now,
	})
	if err != nil {
		return exitCheckOutcome{}, err
	}
	return exitCheckOutcome{view: view, refusal: decision.refusal()}, nil
}

func (h borderCheckHandler) moveToBorder(ctx context.Context, tx pgx.Tx, cmd borderCommand,
	row storedTouristClaim,
) (storedTouristClaim, error) {
	atBorder, err := updateTouristClaim(ctx, tx, row, TouristClaimStateAtBorder, "")
	if err != nil {
		return storedTouristClaim{}, err
	}
	err = h.writeClaimTransition(ctx, tx, claimTransition{
		actor: cmd.actor, requestID: cmd.requestID, before: row, after: atBorder,
		action: touristClaimAtBorderAction, changed: []string{fieldState},
	})
	return atBorder, err
}

func (h borderCheckHandler) finishBorderCheck(ctx context.Context, tx pgx.Tx, cmd borderCommand,
	input borderFinalize,
) (TouristClaim, error) {
	final, err := updateTouristClaim(ctx, tx, input.atBorder, input.decision.State, input.decision.Reason)
	if err != nil {
		return TouristClaim{}, err
	}
	if err := h.insertExitCheck(ctx, tx, borderCheckDraft{
		claim: final.Reference, officer: string(cmd.actor.ID), residencyRule: input.residencyRule,
		decision: input.decision, at: input.at,
	}); err != nil {
		return TouristClaim{}, err
	}
	changed := []string{fieldState}
	if input.decision.Reason != "" {
		changed = append(changed, fieldReason)
	}
	if err := h.writeClaimTransition(ctx, tx, claimTransition{
		actor: cmd.actor, requestID: cmd.requestID, before: input.atBorder, after: final,
		action: touristClaimExitCheckedAction, changed: changed,
	}); err != nil {
		return TouristClaim{}, err
	}
	return touristClaimView(ctx, tx, final)
}

func (h borderCheckHandler) verificationCodeMatches(tx pgx.Tx, expected, provided string) bool {
	computed := store.ProfileKey(tx).BlindIndex(touristCodeIndex, provided)
	return subtle.ConstantTimeCompare([]byte(computed), []byte(expected)) == 1
}

func claimReadyForCheck(row storedTouristClaim) error {
	switch row.State {
	case TouristClaimStateIssued:
		return nil
	case TouristClaimStateInspectionRequired:
		return domain.NewConflict(domain.ReasonInspectionPending, borderStatePointer,
			"The claim waits for a customs inspection before its exit can be validated.")
	default:
		return domain.NewConflict(domain.ReasonInvalidState, borderStatePointer,
			"The claim has already left the issued state.")
	}
}

func (h borderCheckHandler) decideCheck(ctx context.Context, tx pgx.Tx, row storedTouristClaim,
	req TouristExitCheckRequest, now time.Time,
) (exitDecision, error) {
	totals, err := readClaimInvoiceTotals(ctx, tx, row.Reference)
	if err != nil {
		return exitDecision{}, err
	}
	policy := h.pack.Payments.TouristRefunds
	inspectionValue, err := h.pack.MoneyMinor(policy.InspectionValue)
	if err != nil {
		return exitDecision{}, err
	}
	return decideExitCheck(exitCheckFacts{
		TotalSpendMinor: totals.TotalSpendMinor, InspectionValueMinor: inspectionValue,
		EarliestInvoiceDay: totals.EarliestInvoiceDay,
		DepartureDay:       countrypack.StatutoryDay(h.pack, now),
		WindowDays:         policy.ExitWindowDays, ResidencyRule: req.ResidencyRule,
		ResidencyRuleKinds: policy.ResidencyRuleKinds,
	}), nil
}

func (h borderCheckHandler) insertExitCheck(ctx context.Context, tx pgx.Tx, draft borderCheckDraft) error {
	check := storedBorderCheck{
		Reference: newBorderCheckReference(), Claim: draft.claim, Officer: draft.officer,
		ResidencyRule: draft.residencyRule, State: draft.decision.State,
		Reason: draft.decision.Reason, OpenedAt: draft.at, Revision: 1,
	}
	if draft.decision.State != TouristClaimStateInspectionRequired {
		decided := draft.at
		check.DecidedAt = &decided
	}
	return insertBorderCheck(ctx, tx, check)
}

func (h borderCheckHandler) recordInspection(ctx context.Context, cmd borderCommand,
	req TouristInspectionRequest,
) (TouristClaim, error) {
	input, issues := normalizeInspectionRequest(req)
	if len(issues) > 0 {
		return TouristClaim{}, newBorderValidationError(issues...)
	}
	var view TouristClaim
	err := h.db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		view, err = h.runInspection(ctx, tx, cmd, input, h.clock.Now().UTC())
		return err
	})
	if err != nil {
		return TouristClaim{}, err
	}
	return view, nil
}

func (h borderCheckHandler) runInspection(ctx context.Context, tx pgx.Tx, cmd borderCommand,
	input inspectionInput, now time.Time,
) (TouristClaim, error) {
	row, err := lockTouristClaim(ctx, tx, cmd.claim)
	if err != nil {
		return TouristClaim{}, err
	}
	if row.State != TouristClaimStateInspectionRequired {
		return TouristClaim{}, domain.NewConflict(domain.ReasonInvalidState, borderStatePointer,
			"The claim is not waiting for an inspection.")
	}
	check, err := lockBorderCheck(ctx, tx, row.Reference)
	if err != nil {
		return TouristClaim{}, err
	}
	if check.State != TouristClaimStateInspectionRequired {
		return TouristClaim{}, domain.NewConflict(domain.ReasonInvalidState, borderStatePointer,
			"The border check is not waiting for an inspection.")
	}
	next, reason := inspectionOutcome(input)
	final, err := updateTouristClaim(ctx, tx, row, next, reason)
	if err != nil {
		return TouristClaim{}, err
	}
	if err := decideBorderCheck(ctx, tx, check, next, reason, string(cmd.actor.ID), now); err != nil {
		return TouristClaim{}, err
	}
	if err := h.writeInspectionTransition(ctx, tx, cmd, row, final, reason); err != nil {
		return TouristClaim{}, err
	}
	return touristClaimView(ctx, tx, final)
}

func (h borderCheckHandler) writeInspectionTransition(ctx context.Context, tx pgx.Tx,
	cmd borderCommand, before, after storedTouristClaim, reason string,
) error {
	changed := []string{fieldState}
	if reason != "" {
		changed = append(changed, fieldReason)
	}
	return h.writeClaimTransition(ctx, tx, claimTransition{
		actor: cmd.actor, requestID: cmd.requestID, before: before, after: after,
		action: touristClaimInspectionRecordedAction, changed: changed,
	})
}

func inspectionOutcome(input inspectionInput) (string, string) {
	if input.Decision == InspectionDecisionPassed {
		return TouristClaimStateExitValidated, ""
	}
	return TouristClaimStateRejectedBorder, input.Reason
}

func (h borderCheckHandler) writeClaimTransition(ctx context.Context, tx pgx.Tx, t claimTransition) error {
	return WriteHistory(ctx, tx, h.writer, HistoryChange{
		Record: audit.HistoryRecord{
			Target: t.after.Reference, TargetKind: touristClaimKind,
			TargetRevision: t.after.Revision, PreviousRevision: t.before.Revision,
			Action: t.action, Actor: t.actor.ID, Office: string(t.actor.Office),
			Outcome: audit.OutcomeSuccess, PreviousState: t.before.State, NextState: t.after.State,
			ChangedFields: t.changed, Purpose: borderCheckPurpose,
			BasisReference: h.pack.Edition, Channel: audit.ChannelStaff,
			CorrelationReference: t.requestID,
		},
		Before: t.before, After: t.after,
	})
}

func (h borderCheckHandler) refuse(w http.ResponseWriter, r *http.Request, err error) {
	var validation *borderValidationError
	var fields []api.FieldError
	if errors.As(err, &validation) {
		fields = validation.Issues
	} else {
		var ok bool
		fields, ok = api.ConflictFields(err)
		if !ok {
			api.WriteErrorProblem(w, r, err)
			return
		}
	}
	if auditErr := h.recordRefusal(r, fields); auditErr != nil {
		api.WriteErrorProblem(w, r, auditErr)
		return
	}
	if validation != nil {
		api.WriteProblem(w, r, api.Problem{
			Status: http.StatusUnprocessableEntity, Title: http.StatusText(http.StatusUnprocessableEntity),
			Detail: api.SafeDetail(http.StatusUnprocessableEntity), Instance: api.RequestID(r.Context()),
			Errors: fields,
		})
		return
	}
	api.WriteErrorProblem(w, r, err)
}

func (h borderCheckHandler) recordRefusal(r *http.Request, fields []api.FieldError) error {
	cmd := borderCommandFor(r)
	event := audit.Event{
		Actor: cmd.actor.ID, Office: string(cmd.actor.Office), Channel: audit.ChannelStaff,
		Correlation: cmd.requestID, TargetKind: touristClaimKind,
		Target: cmd.claim, Purpose: borderCheckPurpose,
	}
	if len(fields) > 0 {
		event.Reason = fields[0].Reason
	}
	return h.db.WithTx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return h.writer.RecordActionFailed(ctx, tx, event)
	})
}
