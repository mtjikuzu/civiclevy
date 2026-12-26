package filing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Reattribution request kind and pointers fixed by F5i.
const (
	RequestKindReattribution = "reattribution"

	reattributionPointerTarget = "/target_obligation"
)

// ReattributionRequestInput is the body of POST
// /api/v1/returns/{return}/reattribution-requests.
type ReattributionRequestInput struct {
	TargetObligation string `json:"target_obligation"`
	Reason           string `json:"reason"`
}

// ReattributionPayload pins the standing version a re-attribution request asks
// to move and the target obligation that receives the copy.
type ReattributionPayload struct {
	Version          int    `json:"version"`
	VersionRevision  int    `json:"version_revision"`
	TargetObligation string `json:"target_obligation"`
}

type reattributionProposal struct {
	actor            auth.Principal
	returnRef        string
	reason           string
	targetObligation string
	now              time.Time
}

// CreateReattributionRequest proposes moving the standing version of a return
// to another period of the same taxpayer as a request of kind reattribution.
// Proposing it changes nothing on either return or obligation.
func (s *RequestService) CreateReattributionRequest(ctx context.Context,
	actor auth.Principal, returnRef string, in ReattributionRequestInput,
) (RequestView, error) {
	if err := requireRequestMaker(actor); err != nil {
		return RequestView{}, err
	}
	if s == nil || s.store == nil {
		return RequestView{}, errors.New("filing store unavailable")
	}
	if s.pack == nil {
		return RequestView{}, errors.New("filing pack unavailable")
	}
	reason, targetObligation, err := validateReattributionRequest(in)
	if err != nil {
		return RequestView{}, err
	}
	now := s.clock.Now().UTC()
	var out RequestView
	err = s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		view, err := s.proposeReattribution(ctx, tx, reattributionProposal{
			actor: actor, returnRef: returnRef, reason: reason,
			targetObligation: targetObligation, now: now,
		})
		if err != nil {
			return err
		}
		out = view
		return nil
	})
	if err != nil {
		return RequestView{}, err
	}
	return out, nil
}

func validateReattributionRequest(in ReattributionRequestInput) (string, string, error) {
	reason, issues := validateRequiredReason(in.Reason, "re-attribute a return")
	target := strings.TrimSpace(in.TargetObligation)
	if target == "" {
		issues = append(issues, RequestIssue{
			Pointer: reattributionPointerTarget, Reason: reasonFieldRequired,
			Detail: "a target obligation is required to re-attribute a return",
		})
	}
	if len(issues) > 0 {
		return "", "", &RequestValidationError{Issues: issues}
	}
	return reason, target, nil
}

func (s *RequestService) proposeReattribution(ctx context.Context, tx pgx.Tx,
	proposal reattributionProposal,
) (RequestView, error) {
	record, found, err := loadReturnForCancellation(ctx, tx, proposal.returnRef)
	if err != nil {
		return RequestView{}, err
	}
	if !found {
		return RequestView{}, domain.ErrNotFound
	}
	if record.viewState != ViewReady {
		return RequestView{}, registrationViewNotReady()
	}
	if err := checkCancellationScope(proposal.actor, record, s.pack); err != nil {
		return RequestView{}, err
	}
	source, err := checkCancellationSubject(ctx, tx, record)
	if err != nil {
		return RequestView{}, err
	}
	target, err := loadReattributionTarget(ctx, tx, record.taxpayerReference,
		record.returnType, proposal.targetObligation)
	if err != nil {
		return RequestView{}, err
	}
	schedule, err := pinFilingApproval(s.pack, RequestKindReattribution)
	if err != nil {
		return RequestView{}, fmt.Errorf("pin reattribution approval chain: %w", err)
	}
	payload, err := json.Marshal(ReattributionPayload{
		Version: source.Version, VersionRevision: source.VersionRevision,
		TargetObligation: target.Reference,
	})
	if err != nil {
		return RequestView{}, fmt.Errorf("encode reattribution payload: %w", err)
	}
	req := Request{
		Reference: newRequestReference(), Kind: RequestKindReattribution,
		SubjectKind: RequestSubjectReturn, SubjectReference: record.reference,
		SubjectRevision: record.revision, State: RequestStateProposed,
		ProposedBy: string(proposal.actor.ID), Office: record.office,
		Payload: payload, Schedule: schedule, Reason: proposal.reason, Revision: 1,
	}
	if err := insertRequest(ctx, tx, req); err != nil {
		return RequestView{}, err
	}
	if err := appendRequestHistory(ctx, tx, requestHistoryInsert{
		request: req.Reference, sequence: 1, toState: RequestStateProposed,
		cause: requestCauseProposed, actor: string(proposal.actor.ID), at: proposal.now,
	}); err != nil {
		return RequestView{}, err
	}
	history, err := loadRequestHistory(ctx, tx, req.Reference)
	if err != nil {
		return RequestView{}, err
	}
	return buildRequestView(req, history)
}

func loadReattributionDecisionRecord(ctx context.Context, tx pgx.Tx,
	req Request,
) (obligationRecord, *cancellationDecisionRecord, error) {
	record, subject, err := loadCancellationDecisionRecord(ctx, tx, req)
	if err != nil {
		return obligationRecord{}, nil, err
	}
	if _, err := decodeReattributionPayload(req); err != nil {
		return obligationRecord{}, nil, err
	}
	return record, subject, nil
}

func decodeReattributionPayload(req Request) (ReattributionPayload, error) {
	var payload ReattributionPayload
	if err := json.Unmarshal(req.Payload, &payload); err != nil {
		return ReattributionPayload{}, fmt.Errorf(
			"decode reattribution payload for %s: %w", req.Reference, err)
	}
	if payload.Version < 1 || strings.TrimSpace(payload.TargetObligation) == "" {
		return ReattributionPayload{}, fmt.Errorf(
			"reattribution request %s pins no source version or target obligation",
			req.Reference)
	}
	return payload, nil
}

func loadReattributionTarget(ctx context.Context, tx pgx.Tx,
	sourceTaxpayer, sourceReturnType, targetRef string,
) (obligationRecord, error) {
	target, found, err := loadObligationForRequest(ctx, tx, targetRef)
	if err != nil {
		return obligationRecord{}, err
	}
	if !found {
		return obligationRecord{}, targetObligationMissing(
			"the target obligation does not exist")
	}
	if target.ViewState != ViewReady {
		return obligationRecord{}, registrationViewNotReady()
	}
	if target.TaxpayerReference != sourceTaxpayer {
		return obligationRecord{}, domain.NewConflict(
			domain.ReasonTargetNotSameTaxpayer, reattributionPointerTarget,
			"the target obligation belongs to another taxpayer")
	}
	if target.ReturnType != sourceReturnType {
		return obligationRecord{}, targetObligationMissing(
			"the target obligation is not for the same return type")
	}
	if err := checkReattributionTargetState(ctx, tx, target); err != nil {
		return obligationRecord{}, err
	}
	return target, nil
}

func checkReattributionTargetState(ctx context.Context, tx pgx.Tx,
	target obligationRecord,
) error {
	if target.State == obligationStateFiled || target.FiledReturn != "" {
		return targetAlreadyFiled()
	}
	var existing string
	err := tx.QueryRow(ctx,
		`SELECT reference FROM tax_return WHERE obligation = $1`, target.Reference).
		Scan(&existing)
	if err == nil {
		return targetAlreadyFiled()
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("check existing return for target obligation %s: %w",
			target.Reference, err)
	}
	switch target.State {
	case obligationStateScheduled:
		return domain.NewConflict(domain.ReasonObligationNotOpen,
			reattributionPointerTarget,
			"the target obligation's filing window has not opened")
	case obligationStateCancelled, obligationStateWaived:
		return targetObligationMissing("the target obligation cannot be filed")
	}
	return nil
}

func targetObligationMissing(detail string) error {
	return domain.NewConflict(domain.ReasonTargetObligationMissing,
		reattributionPointerTarget, detail)
}

func targetAlreadyFiled() error {
	return domain.NewConflict(domain.ReasonReturnAlreadyFiled,
		reattributionPointerTarget, "the target obligation already has a return")
}
