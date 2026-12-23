package registration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

const (
	// RefundSettlementPath is the inbound route the simulated Accounting
	// module uses to confirm it has paid the refund a closure case asked for.
	RefundSettlementPath = "/api/v1/registrations/{registration_reference}/refund-settlements"

	actionRefundSettlementRecorded = "refund_settlement_recorded"
	deregistrationRefundKind       = "deregistration_refund"
)

// RefundSettlementRequest is Accounting's confirmation that it settled the
// refund named in a refund clearance task. The registration comes from the
// path. Delivery status is deliberately absent: receiving the task is not
// settling it.
type RefundSettlementRequest struct {
	CaseReference   string `json:"case_reference"`
	RefundReference string `json:"refund_reference"`
}

// ConfirmRefundSettlement records Accounting's settlement of one closure
// refund. The settlement must name the refund, case and registration of the
// refund clearance task the registry sent; anything else is not found.
// Confirming an already confirmed refund returns it unchanged, so later daily
// rechecks pass the balance gate exactly once. Each confirmation and each
// refusal is audited.
func (s *Service) ConfirmRefundSettlement(ctx context.Context, actor auth.Principal, requestID, registration string,
	req RefundSettlementRequest) (DeregistrationRefundRequest, error) {
	if s.store == nil {
		return DeregistrationRefundRequest{}, errors.New("confirm refund settlement: store unavailable")
	}
	ctx = api.WithRequestID(auth.WithPrincipal(ctx, actor), requestID)
	var out DeregistrationRefundRequest
	var denied error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		err := pgx.BeginFunc(ctx, tx, func(inner pgx.Tx) error {
			var err error
			out, err = s.confirmRefundSettlementTx(ctx, inner, actor, requestID, registration, req)
			return err
		})
		if err == nil {
			return nil
		}
		if isRefusal(err) {
			err = refuse(refusalTargetTypeRegistration, refusalOffice(actor), err)
		}
		return s.handleExecuteRefusal(ctx, tx, actor, requestID, actionRefundSettlementRecorded, err, &denied)
	})
	if err != nil {
		return DeregistrationRefundRequest{}, err
	}
	return out, denied
}

func (s *Service) confirmRefundSettlementTx(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID, registration string,
	req RefundSettlementRequest) (DeregistrationRefundRequest, error) {
	office, err := s.authorizeRefundSettlement(ctx, tx, actor, registration)
	if err != nil {
		return DeregistrationRefundRequest{}, err
	}
	evidence, err := parseRefundSettlement(registration, req)
	if err != nil {
		return DeregistrationRefundRequest{}, err
	}
	refund, err := lockTaskedRefund(ctx, tx, evidence)
	if err != nil {
		return DeregistrationRefundRequest{}, err
	}
	confirmed, err := confirmDeregistrationRefund(ctx, tx, evidence, s.clock.Now().UTC())
	if err != nil || refund.State == DeregistrationRefundStateConfirmed {
		return confirmed, err
	}
	return confirmed, s.audit.Write(ctx, tx, audit.Record{
		Actor: actor.ID, Office: office, RequestID: requestID, Action: actionRefundSettlementRecorded,
		Target: refund.Reference, TargetKind: deregistrationRefundKind, Outcome: audit.OutcomeSuccess,
		Reason: actionRefundSettlementRecorded, Channel: audit.ChannelService,
	})
}

// authorizeRefundSettlement admits a service assigned to the registration's
// office and segment and returns that office. An unknown or out-of-scope
// registration is not found.
func (s *Service) authorizeRefundSettlement(ctx context.Context, tx pgx.Tx, actor auth.Principal, registration string) (string, error) {
	if actor.ID == "" || !actor.HasRole(auth.RoleService) || !s.validStaffOffice(actor) {
		return "", domain.ErrForbidden
	}
	_, office, segment, err := snapshotScope(ctx, tx, registration)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !s.assignmentMatches(actor, office, segment)) {
		return "", domain.ErrNotFound
	}
	return office, err
}

// lockTaskedRefund locks the refund the settlement names, provided the
// registry sent a matching refund clearance task for it.
func lockTaskedRefund(ctx context.Context, tx pgx.Tx, evidence RefundSettlement) (DeregistrationRefundRequest, error) {
	refund, err := scanDeregistrationRefund(tx.QueryRow(ctx, deregistrationRefundSelect+
		` WHERE reference = $1 AND case_ref = $2 AND registration = $3 FOR UPDATE`,
		evidence.RefundReference, evidence.CaseReference, evidence.Registration))
	if errors.Is(err, pgx.ErrNoRows) {
		return DeregistrationRefundRequest{}, ErrDeregistrationRefundNotFound
	}
	if err != nil {
		return DeregistrationRefundRequest{}, fmt.Errorf("load refund for settlement: %w", err)
	}
	task, err := loadRefundClearanceTask(ctx, tx, refund)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !refundTaskMatches(task, evidence)) {
		return DeregistrationRefundRequest{}, ErrDeregistrationRefundNotFound
	}
	return refund, err
}

func parseRefundSettlement(registration string, req RefundSettlementRequest) (RefundSettlement, error) {
	evidence := RefundSettlement{
		CaseReference:   strings.TrimSpace(req.CaseReference),
		Registration:    registration,
		RefundReference: strings.TrimSpace(req.RefundReference),
	}
	issues := issueList{}
	if evidence.CaseReference == "" {
		issues.add("/case_reference", reasonMissing, "case reference is required")
	}
	if evidence.RefundReference == "" {
		issues.add("/refund_reference", reasonMissing, "refund reference is required")
	}
	if len(issues) > 0 {
		return RefundSettlement{}, validationError(issues)
	}
	return evidence, nil
}

// loadRefundClearanceTask reads the refund clearance task the registry queued
// to Accounting for this refund, by the event id its stable key derives.
func loadRefundClearanceTask(ctx context.Context, tx pgx.Tx, refund DeregistrationRefundRequest) (outbox.Event, error) {
	key := RefundClearanceIdempotencyKey(refund.CaseReference, refund.TaxType)
	var raw []byte
	if err := tx.QueryRow(ctx, `SELECT envelope FROM domain_events_outbox WHERE event_id = $1`,
		outbox.TaskEventID(key)).Scan(&raw); err != nil {
		return outbox.Event{}, err
	}
	var event outbox.Event
	if err := json.Unmarshal(raw, &event); err != nil {
		return outbox.Event{}, fmt.Errorf("decode refund clearance task: %w", err)
	}
	return event, nil
}

// refundTaskMatches checks the stored task against the settlement: it must be
// the Accounting refund task for this case, registration and refund.
func refundTaskMatches(event outbox.Event, evidence RefundSettlement) bool {
	task, err := outbox.ReadTaskEvent(event)
	p := task.Payload
	return err == nil && event.Type == outbox.RefundClearanceEventType &&
		task.Destination == DeregistrationTaskDestinationAccounting && p.Action == DeregistrationTaskActionRefund &&
		p.CaseReference == evidence.CaseReference && p.Registration == evidence.Registration &&
		p.RefundReference == evidence.RefundReference &&
		task.IdempotencyKey == RefundClearanceIdempotencyKey(p.CaseReference, p.TaxType)
}

func (h handler) handleRefundSettlement(w http.ResponseWriter, r *http.Request) {
	preventResponseStorage(w)
	if rejectUnexpectedQuery(w, r) {
		return
	}
	actor, req, ok := decodeAction[RefundSettlementRequest](w, r)
	if !ok {
		return
	}
	out, err := h.svc.ConfirmRefundSettlement(r.Context(), actor, api.RequestID(r.Context()),
		r.PathValue("registration_reference"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, out)
}
