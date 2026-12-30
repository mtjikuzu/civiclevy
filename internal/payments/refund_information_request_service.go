package payments

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func (s refundClaims) informationRequestReady(respond bool) error {
	if s.db == nil || s.pack == nil || s.clock == nil || s.writer == nil {
		return domain.ErrUnavailable
	}
	if respond && s.registry == nil {
		return domain.ErrUnavailable
	}
	if !s.pack.HasRefundPauseReason(refundInformationRequestPauseReason) {
		return domain.ErrUnavailable
	}
	return nil
}

func (s refundClaims) openInformationRequest(ctx context.Context, actor auth.Principal,
	claimRef string, req RefundInformationRequestInput,
) (RefundInformationRequest, error) {
	reference, description, err := s.validateInformationRequest(actor, claimRef, req)
	if err != nil {
		return RefundInformationRequest{}, err
	}
	var view RefundInformationRequest
	err = s.db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		view, err = s.openInformationInTx(ctx, tx, actor, reference, description)
		return err
	})
	return view, err
}

func (s refundClaims) validateInformationRequest(actor auth.Principal, claimRef string,
	req RefundInformationRequestInput,
) (string, string, error) {
	if err := s.informationRequestReady(false); err != nil {
		return "", "", err
	}
	if !s.officer(actor) {
		return "", "", domain.NewForbidden(domain.ReasonRoleMissing,
			refundInformationRolePointer, refundInformationRoleDetail)
	}
	reference := strings.TrimSpace(claimRef)
	if reference == "" {
		return "", "", domain.ErrNotFound
	}
	description, err := validateRefundInformationRequestInput(req)
	if err != nil {
		return "", "", err
	}
	return reference, description, nil
}

func (s refundClaims) openInformationInTx(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, reference, description string,
) (RefundInformationRequest, error) {
	claim, err := lockRefundClaim(ctx, tx, reference)
	if err != nil {
		return RefundInformationRequest{}, err
	}
	if err := refundClaimOpenForInformation(claim); err != nil {
		return RefundInformationRequest{}, err
	}
	row, err := s.beginInformationRequest(ctx, tx, reference, description, actor.ID)
	if err != nil {
		return RefundInformationRequest{}, err
	}
	if err := insertRefundInformationRequest(ctx, tx, row); err != nil {
		return RefundInformationRequest{}, err
	}
	view := refundInformationRequestView(row)
	return view, s.recordInformationRequestOpened(ctx, tx, actor, claim, row, row.RequestedAt)
}

func (s refundClaims) beginInformationRequest(ctx context.Context, tx pgx.Tx,
	reference, description string, actor domain.PrincipalID,
) (storedRefundInformationRequest, error) {
	open, err := openRefundInformationRequestExists(ctx, tx, reference)
	if err != nil {
		return storedRefundInformationRequest{}, err
	}
	if open {
		return storedRefundInformationRequest{}, informationOutstandingError()
	}
	number, err := nextRefundInformationRequestNumber(ctx, tx, reference)
	if err != nil {
		return storedRefundInformationRequest{}, err
	}
	now := s.clock.Now().UTC().Truncate(time.Microsecond)
	pauseID, inserted, err := insertRefundClockPauseForRequest(ctx, tx, reference,
		refundInformationRequestPauseReason, now)
	if err != nil {
		return storedRefundInformationRequest{}, err
	}
	if !inserted {
		return storedRefundInformationRequest{}, informationOutstandingError()
	}
	return storedRefundInformationRequest{
		ClaimReference: reference, Number: number, Description: description, PauseID: pauseID,
		RequestedAt: now, RequestedBy: actor, PackVersion: s.pack.Edition,
	}, nil
}

func (s refundClaims) recordInformationRequestOpened(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, claim RefundClaim, row storedRefundInformationRequest, at time.Time,
) error {
	pause := RefundClockPause{Reason: refundInformationRequestPauseReason, OpenedAt: row.RequestedAt}
	if err := writeRefundClockPauseHistory(ctx, tx, refundClockHistoryChange{
		claim: claim.Reference, action: refundClockPauseOpenedAction, pause: pause,
		pack: s.pack.Edition, at: at,
	}); err != nil {
		return err
	}
	if err := s.writeInformationRequestHistory(ctx, tx,
		refundInformationHistory{actor: actor, claim: claim, request: refundInformationRequestView(row),
			action: refundInformationActionOpened, changed: refundInformationOpenFields(), at: at}); err != nil {
		return err
	}
	return s.publishRefundClaimDecided(ctx, tx, claim, row, at)
}

func (s refundClaims) respondInformationRequest(ctx context.Context, actor auth.Principal,
	claimRef string, number int, req RefundInformationRequestResponse,
) (RefundInformationRequest, error) {
	if err := s.informationRequestReady(true); err != nil {
		return RefundInformationRequest{}, err
	}
	reference := strings.TrimSpace(claimRef)
	if reference == "" || number < 1 {
		return RefundInformationRequest{}, domain.ErrNotFound
	}
	evidence, err := validateRefundInformationResponse(req)
	if err != nil {
		return RefundInformationRequest{}, err
	}
	var view RefundInformationRequest
	err = s.db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		view, err = s.respondInformationInTx(ctx, tx, actor, reference, number, evidence)
		return err
	})
	return view, err
}

func (s refundClaims) respondInformationInTx(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, reference string, number int, evidence string,
) (RefundInformationRequest, error) {
	claim, err := lockRefundClaim(ctx, tx, reference)
	if err != nil {
		return RefundInformationRequest{}, err
	}
	now := s.clock.Now().UTC().Truncate(time.Microsecond)
	if err := s.authorize(ctx, actor, claim, now); err != nil {
		return RefundInformationRequest{}, err
	}
	if err := refundClaimOpenForInformation(claim); err != nil {
		return RefundInformationRequest{}, err
	}
	row, err := loadRefundInformationRequestForUpdate(ctx, tx, reference, number)
	if err != nil {
		return RefundInformationRequest{}, err
	}
	if row.RespondedAt != nil {
		return RefundInformationRequest{}, refundInformationRespondedError()
	}
	if err := s.closeInformationPause(ctx, tx, claim, row, now); err != nil {
		return RefundInformationRequest{}, err
	}
	if err := markRefundInformationRequestResponded(ctx, tx, row.ID, evidence, actor.ID, now); err != nil {
		return RefundInformationRequest{}, err
	}
	before := refundInformationRequestView(row)
	row.EvidenceSHA256, row.RespondedAt, row.RespondedBy = evidence, &now, actor.ID
	view := refundInformationRequestView(row)
	err = s.writeInformationRequestHistory(ctx, tx,
		refundInformationHistory{actor: actor, claim: claim, request: view,
			before: &before, action: refundInformationActionResponded,
			changed: refundInformationResponseFields(), at: now})
	return view, err
}

func (s refundClaims) closeInformationPause(ctx context.Context, tx pgx.Tx,
	claim RefundClaim, row storedRefundInformationRequest, now time.Time,
) error {
	policy, ok, err := RefundPolicyFor(s.pack, claim.TaxType)
	if err != nil {
		return err
	}
	if !ok {
		return domain.ErrUnavailable
	}
	closing, err := informationRequestCloseInstant(s.pack, policy, row.RequestedAt, now)
	if err != nil {
		return err
	}
	pause, closed, err := closeRefundClockPause(ctx, tx, row.PauseID, closing)
	if err != nil || !closed {
		return err
	}
	previous := RefundClockPause{Reason: refundInformationRequestPauseReason, OpenedAt: row.RequestedAt}
	return writeRefundClockPauseHistory(ctx, tx, refundClockHistoryChange{
		claim: claim.Reference, action: refundClockPauseClosedAction, pause: pause,
		previous: &previous, pack: s.pack.Edition, at: now,
	})
}

type refundInformationHistory struct {
	actor   auth.Principal
	claim   RefundClaim
	request RefundInformationRequest
	before  *RefundInformationRequest
	action  string
	changed []string
	at      time.Time
}

func refundInformationOpenFields() []string {
	return []string{fieldState, "description", "requested_at"}
}

func refundInformationResponseFields() []string {
	return []string{fieldState, "evidence_sha256", "responded_at"}
}

func (s refundClaims) writeInformationRequestHistory(ctx context.Context, tx pgx.Tx,
	change refundInformationHistory,
) error {
	var before any
	if change.before != nil {
		before = *change.before
	}
	return WriteHistory(ctx, tx, s.writer, HistoryChange{
		Record: audit.HistoryRecord{
			Target: change.claim.Reference, TargetKind: refundClaimKind,
			TargetRevision: change.claim.Revision, Action: change.action,
			Actor: change.actor.ID, Office: string(change.actor.Office),
			Channel: channelForPaymentActor(change.actor), Outcome: audit.OutcomeSuccess,
			NextState: change.request.State, ChangedFields: change.changed,
			TaxpayerReference: change.claim.TaxpayerReference,
			BasisReference:    s.pack.Edition,
		},
		Before: before, After: change.request,
	})
}

func (s refundClaims) publishRefundClaimDecided(ctx context.Context, tx pgx.Tx,
	claim RefundClaim, row storedRefundInformationRequest, at time.Time,
) error {
	payload := RefundClaimDecided{
		PayloadSchema:     domain.VersionOne(SchemaRefundClaimDecided),
		ClaimReference:    claim.Reference,
		TaxpayerReference: claim.TaxpayerReference,
		State:             claim.State,
		Outcome:           RefundInformationRequestedOutcome,
		RequestNumber:     row.Number,
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encode refund claim decided payload: %w", err)
	}
	return appendPaymentEvent(ctx, tx, Event{
		ID:   refundInformationEventToken + claim.Reference + ":" + strconv.Itoa(row.Number),
		Type: RefundClaimDecidedType, Subject: claim.Reference, Time: at.UTC(), Data: data,
	}, claim.Revision)
}
