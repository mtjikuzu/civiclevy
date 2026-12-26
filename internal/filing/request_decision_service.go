package filing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/approval"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

var decisionStaffRoles = []auth.Role{
	auth.RoleAuditor, auth.RoleChecker, auth.RoleCommissioner,
	auth.RoleEnforcementManager, auth.RoleEnforcementOfficer,
	auth.RoleMaker, auth.RoleService, auth.RoleSupervisor,
}

// DecideRequest records one vote on a proposed filing request and applies the
// completing decision in the same transaction.
func (s *RequestService) DecideRequest(ctx context.Context, actor auth.Principal,
	ref string, in RequestDecisionInput,
) (RequestView, error) {
	if err := requireVoteActor(actor); err != nil {
		return RequestView{}, err
	}
	decision, reason, err := validateDecisionInput(in)
	if err != nil {
		return RequestView{}, err
	}
	if s == nil || s.store == nil {
		return RequestView{}, errors.New("filing store unavailable")
	}
	if s.pack == nil {
		return RequestView{}, errors.New("filing pack unavailable")
	}
	now := s.clock.Now().UTC()
	day, err := s.pack.LocalDay(now)
	if err != nil {
		return RequestView{}, fmt.Errorf("filing decision local day: %w", err)
	}
	var out RequestView
	var effect decisionEffect
	cmd := decisionRequest{
		actor: actor, ref: ref, decision: decision, reason: reason,
		expected: in.Revision, day: day, now: now,
	}
	err = s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		view, applied, err := s.decideRequestTx(ctx, tx, cmd)
		if err != nil {
			return err
		}
		out = view
		effect = applied
		return nil
	})
	if err != nil {
		return RequestView{}, err
	}
	if effect.versionNo > 0 {
		assessment := s.assessment
		if assessment == nil {
			assessment = NewAssessmentService(s.store, s.pack, s.clock)
		}
		assessment.AfterSubmission(ctx, effect.returnRef, effect.versionNo)
	}
	return out, nil
}

type decisionEffect struct {
	returnRef string
	versionNo int
}

type decisionContext struct {
	req          Request
	record       obligationRecord
	cancellation *cancellationDecisionRecord
	now          time.Time
	day          string
	actor        auth.Principal
}

type decisionRequest struct {
	actor    auth.Principal
	ref      string
	decision string
	reason   string
	expected *int
	day      string
	now      time.Time
}

func (s *RequestService) decideRequestTx(ctx context.Context, tx pgx.Tx,
	cmd decisionRequest,
) (RequestView, decisionEffect, error) {
	actor, ref, decision, reason := cmd.actor, cmd.ref, cmd.decision, cmd.reason
	expected, day, now := cmd.expected, cmd.day, cmd.now
	if err := lockDeemedObligationFirst(ctx, tx, ref); err != nil {
		return RequestView{}, decisionEffect{}, err
	}
	req, found, err := loadRequest(ctx, tx, ref, true)
	if err != nil {
		return RequestView{}, decisionEffect{}, err
	}
	if !found {
		return RequestView{}, decisionEffect{}, domain.ErrNotFound
	}
	if err := checkDeciderSeparation(ctx, tx, actor, req); err != nil {
		return RequestView{}, decisionEffect{}, err
	}
	if err := requireDecisionActor(actor); err != nil {
		return RequestView{}, decisionEffect{}, err
	}
	record, cancellation, err := s.loadDecisionRecord(ctx, tx, actor, req)
	if err != nil {
		return RequestView{}, decisionEffect{}, err
	}
	if err := checkDecisionState(req, expected); err != nil {
		return RequestView{}, decisionEffect{}, err
	}
	review, err := approvalReviewFor(ctx, tx, req, s.pack)
	if err != nil {
		return RequestView{}, decisionEffect{}, err
	}
	stored, err := loadStoredVotes(ctx, tx, req.Reference, req.VoteRound)
	if err != nil {
		return RequestView{}, decisionEffect{}, err
	}
	next, err := nextDecisionLevel(review, stored, actor)
	if err != nil {
		return RequestView{}, decisionEffect{}, err
	}
	d := decisionContext{req: req, record: record, cancellation: cancellation,
		now: now, day: day, actor: actor}
	if err := validateReviewDecision(req.Kind, decision, reason); err != nil {
		return RequestView{}, decisionEffect{}, err
	}
	switch decision {
	case RequestDecisionApprove:
		return s.approveRequest(ctx, tx, d, review, stored, next, reason)
	case RequestDecisionReject, RequestDecisionSendBack:
		view, err := s.endRequest(ctx, tx, d, next.level, decision, reason)
		return view, decisionEffect{}, err
	default:
		return RequestView{}, decisionEffect{},
			fmt.Errorf("unsupported decision %q", decision)
	}
}

func (s *RequestService) loadDecisionRecord(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, req Request,
) (obligationRecord, *cancellationDecisionRecord, error) {
	if req.Kind == RequestKindGroupExtension {
		return obligationRecord{}, nil, checkGroupDecisionScope(actor, req)
	}
	record, cancellation, err := loadDecisionSubject(ctx, tx, req)
	if err != nil {
		return obligationRecord{}, nil, err
	}
	if err := checkDecisionScope(actor, req, record, s.pack); err != nil {
		return obligationRecord{}, nil, err
	}
	return record, cancellation, nil
}

// Capture staff reach the separation check before the pinned role check.
func requireVoteActor(actor auth.Principal) error {
	if actor.ID != "" && actor.HasAnyRole("capture_officer", "capture_supervisor", "intake_officer") {
		return nil
	}
	return requireDecisionActor(actor)
}

func requireDecisionActor(actor auth.Principal) error {
	if actor.ID == "" || !actor.HasAnyRole(decisionStaffRoles...) {
		return domain.NewForbidden(domain.ReasonRoleMissing, "/roles",
			"caller lacks a role that may decide filing requests")
	}
	return nil
}

func checkDeciderSeparation(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, req Request,
) error {
	if req.ProposedBy == string(actor.ID) {
		return separationForbidden()
	}
	var contributor bool
	if err := tx.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM request_contributor
		 WHERE request = $1 AND principal = $2)`,
		req.Reference, string(actor.ID)).Scan(&contributor); err != nil {
		return fmt.Errorf("check request contributor for %s: %w", req.Reference, err)
	}
	if contributor {
		return separationForbidden()
	}
	return nil
}

func separationForbidden() error {
	return domain.NewForbidden(domain.ReasonSeparationOfDuties, requestPointerDecider,
		"the caller proposed or contributed to this request and may not decide it")
}

func loadDecisionSubject(ctx context.Context, tx pgx.Tx,
	req Request,
) (obligationRecord, *cancellationDecisionRecord, error) {
	if req.SubjectKind == RequestSubjectReturn {
		return loadReturnSubjectDecisionRecord(ctx, tx, req)
	}
	if req.Kind == RequestKindIntakeCorrection &&
		req.SubjectKind == RequestSubjectPaperDocument {
		record, err := loadPaperDocumentDecisionRecord(ctx, tx, req.SubjectReference)
		return record, nil, err
	}
	if !obligationRequestKind(req.Kind) || req.SubjectKind != RequestSubjectObligation {
		return obligationRecord{}, nil,
			fmt.Errorf("unsupported request %s kind %q", req.Reference, req.Kind)
	}
	record, found, err := loadObligationForRequest(ctx, tx, req.SubjectReference)
	if err != nil {
		return obligationRecord{}, nil, err
	}
	if !found {
		return obligationRecord{}, nil, domain.ErrNotFound
	}
	return record, nil, nil
}

func loadReturnSubjectDecisionRecord(ctx context.Context, tx pgx.Tx,
	req Request,
) (obligationRecord, *cancellationDecisionRecord, error) {
	switch req.Kind {
	case RequestKindReattribution:
		return loadReattributionDecisionRecord(ctx, tx, req)
	case RequestKindCancellation:
		return loadCancellationDecisionRecord(ctx, tx, req)
	case RequestKindOfficerRevision, RequestKindAmendmentReview, RequestKindRejectionReview:
		record, err := loadReturnDecisionRecord(ctx, tx, req.SubjectReference)
		return record, nil, err
	default:
		return obligationRecord{}, nil,
			fmt.Errorf("unsupported request %s kind %q", req.Reference, req.Kind)
	}
}

func obligationRequestKind(kind string) bool {
	switch kind {
	case RequestKindExtension, RequestKindExtensionOverride, RequestKindWaiver,
		RequestKindDeemedAssessment, RequestKindElectronicFilingWaiver:
		return true
	default:
		return false
	}
}

func checkDecisionScope(actor auth.Principal, req Request,
	record obligationRecord, pack *countrypack.Pack,
) error {
	office := string(actor.Office)
	if office == "" || !actor.OfficeScoped(actor.Office) ||
		!RequestDecidableBy(req.Office, record.Office, office, true) ||
		!StaffScopeAllows(actor, Assignment{Office: office, Segment: record.Segment}, pack) {
		return domain.NewForbidden(domain.ReasonOfficeScope, "/office",
			"the request is outside the caller's office or segment scope")
	}
	return nil
}

func checkDecisionState(req Request, expected *int) error {
	if req.State != RequestStateProposed {
		return domain.NewConflict(domain.ReasonInvalidState, requestPointerRequest,
			"only a proposed request can be decided")
	}
	if expected != nil && *expected != req.Revision {
		return domain.NewConflict(domain.ReasonStaleRevision, "/revision",
			"revision does not match the current request revision")
	}
	return nil
}

func approvalReviewFor(ctx context.Context, tx pgx.Tx, req Request,
	pack *countrypack.Pack,
) (approval.Review, error) {
	review, err := loadPinnedApproval(req, pack)
	if err != nil {
		return approval.Review{}, err
	}
	review.Maker = domain.PrincipalID(req.ProposedBy)
	review.Contributors, err = loadRequestContributors(ctx, tx, req.Reference)
	if err != nil {
		return approval.Review{}, err
	}
	return review, nil
}

func loadRequestContributors(ctx context.Context, tx pgx.Tx,
	ref string,
) ([]domain.PrincipalID, error) {
	rows, err := tx.Query(ctx,
		`SELECT principal FROM request_contributor WHERE request = $1 ORDER BY principal`, ref)
	if err != nil {
		return nil, fmt.Errorf("list contributors for %s: %w", ref, err)
	}
	defer rows.Close()
	var out []domain.PrincipalID
	for rows.Next() {
		var principal string
		if err := rows.Scan(&principal); err != nil {
			return nil, fmt.Errorf("scan contributor for %s: %w", ref, err)
		}
		out = append(out, domain.PrincipalID(principal))
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate contributors for %s: %w", ref, err)
	}
	return out, nil
}

type storedVote struct {
	level    int
	voter    string
	decision string
	reason   string
}

func loadStoredVotes(ctx context.Context, tx pgx.Tx,
	ref string, round int,
) ([]storedVote, error) {
	rows, err := tx.Query(ctx,
		`SELECT level, voter, decision, reason FROM request_vote
		 WHERE request = $1 AND vote_round = $2 ORDER BY id`, ref, round)
	if err != nil {
		return nil, fmt.Errorf("list votes for %s: %w", ref, err)
	}
	defer rows.Close()
	var votes []storedVote
	for rows.Next() {
		var vote storedVote
		if err := rows.Scan(&vote.level, &vote.voter, &vote.decision, &vote.reason); err != nil {
			return nil, fmt.Errorf("scan vote for %s: %w", ref, err)
		}
		votes = append(votes, vote)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate votes for %s: %w", ref, err)
	}
	return votes, nil
}

type nextLevel struct {
	level int
	role  string
}

func nextDecisionLevel(review approval.Review, votes []storedVote,
	actor auth.Principal,
) (nextLevel, error) {
	chain := review.Schedule.Chain
	existing, err := approvalVotes(chain, votes)
	if err != nil {
		return nextLevel{}, err
	}
	progress, err := review.Evaluate(existing)
	if err != nil {
		return nextLevel{}, decisionApprovalError(err)
	}
	if progress.Complete {
		return nextLevel{}, domain.NewConflict(domain.ReasonInvalidState, requestPointerRequest,
			"the request approval chain is already complete")
	}
	level := nextLevelIndex(chain, votes)
	if level == 0 {
		return nextLevel{}, domain.NewConflict(domain.ReasonInvalidState, requestPointerRequest,
			"the request approval chain has no outstanding level")
	}
	if !actor.HasRole(auth.Role(progress.NextRole)) {
		return nextLevel{}, domain.NewForbidden(domain.ReasonRoleMissing, "/roles",
			"caller lacks the role required by the next approval level")
	}
	for _, vote := range votes {
		if vote.voter == string(actor.ID) {
			return nextLevel{}, domain.NewConflict(domain.ReasonInvalidState, requestPointerRequest,
				"the caller has already voted on this request")
		}
	}
	return nextLevel{level: level, role: progress.NextRole}, nil
}

func approvalVotes(chain []approval.Level, votes []storedVote) ([]approval.Vote, error) {
	out := make([]approval.Vote, 0, len(votes))
	for _, vote := range votes {
		if vote.decision != RequestDecisionApprove || vote.level < 1 || vote.level > len(chain) {
			return nil, fmt.Errorf("stored vote at level %d has decision %q", vote.level, vote.decision)
		}
		out = append(out, approval.Vote{
			Signer: domain.PrincipalID(vote.voter), Role: chain[vote.level-1].Role,
		})
	}
	return out, nil
}

func nextLevelIndex(chain []approval.Level, votes []storedVote) int {
	counts := make(map[int]int, len(chain))
	for _, vote := range votes {
		counts[vote.level]++
	}
	for index, level := range chain {
		number := index + 1
		if counts[number] < level.Minimum {
			return number
		}
	}
	return 0
}

func decisionApprovalError(err error) error {
	if errors.Is(err, approval.ErrParticipant) {
		return separationForbidden()
	}
	return domain.NewConflict(domain.ReasonInvalidState, requestPointerRequest,
		"the approval votes do not fit the pinned chain")
}

func (s *RequestService) approveRequest(ctx context.Context, tx pgx.Tx,
	d decisionContext, review approval.Review, stored []storedVote, next nextLevel,
	reason string,
) (RequestView, decisionEffect, error) {
	existing, err := approvalVotes(review.Schedule.Chain, stored)
	if err != nil {
		return RequestView{}, decisionEffect{}, err
	}
	progress, err := review.Evaluate(append(existing, approval.Vote{
		Signer: actorID(d.actor), Role: next.role,
	}))
	if err != nil {
		return RequestView{}, decisionEffect{}, decisionApprovalError(err)
	}
	var subject completingSubject
	if progress.Complete {
		subject, err = s.checkCompletingSubject(ctx, tx, d)
		if err != nil {
			return RequestView{}, decisionEffect{}, err
		}
	}
	if err := insertVote(ctx, tx, d, next.level, RequestDecisionApprove, reason); err != nil {
		return RequestView{}, decisionEffect{}, err
	}
	if !progress.Complete {
		if err := moveRequestState(ctx, tx, &d.req, RequestStateProposed,
			requestCauseVoted, d.actor, d.now); err != nil {
			return RequestView{}, decisionEffect{}, err
		}
		view, err := s.requestViewAfter(ctx, tx, d.req)
		return view, decisionEffect{}, err
	}
	effect, err := s.applyCompletingApproval(ctx, tx, &d, subject, reason)
	if err != nil {
		return RequestView{}, decisionEffect{}, err
	}
	view, err := s.requestViewAfter(ctx, tx, d.req)
	return view, effect, err
}

type completingSubject struct {
	extension       ExtensionPayload
	groupExtension  GroupExtensionPayload
	officerRevision officerRevisionSubject
	reattribution   reattributionSubject
}

func (s *RequestService) checkCompletingSubject(ctx context.Context, tx pgx.Tx,
	d decisionContext,
) (completingSubject, error) {
	switch d.req.Kind {
	case RequestKindExtension, RequestKindExtensionOverride:
		payload, err := decodeExtensionPayload(d.req)
		if err != nil {
			return completingSubject{}, err
		}
		if err := checkExtensionSubjectChanged(ctx, tx, d.req, payload, d.record); err != nil {
			return completingSubject{}, err
		}
		return completingSubject{extension: payload}, nil
	case RequestKindGroupExtension:
		groupPayload, err := decodeGroupExtensionPayload(d.req)
		if err != nil {
			return completingSubject{}, err
		}
		return completingSubject{groupExtension: groupPayload}, nil
	case RequestKindWaiver, RequestKindElectronicFilingWaiver:
		return completingSubject{}, checkWaiverSubjectChanged(ctx, tx, d.req, d.record)
	case RequestKindIntakeCorrection:
		return completingSubject{}, checkIntakeCorrectionSubject(ctx, tx, d.req)
	case RequestKindAmendmentReview:
		return completingSubject{}, checkAmendmentReviewSubject(ctx, tx, &d)
	case RequestKindDeemedAssessment:
		return s.deemedCompletingSubject(ctx, tx, d)
	case RequestKindOfficerRevision:
		return officerRevisionCompletingSubject(ctx, tx, d.req)
	case RequestKindCancellation, RequestKindReattribution:
		return returnChangeCompletingSubject(ctx, tx, d)
	default:
		return completingSubject{},
			fmt.Errorf("unsupported request %s kind %q", d.req.Reference, d.req.Kind)
	}
}

func returnChangeCompletingSubject(ctx context.Context, tx pgx.Tx,
	d decisionContext,
) (completingSubject, error) {
	if d.req.Kind == RequestKindReattribution {
		subject, err := checkReattributionSubjectChanged(ctx, tx, d)
		if err != nil {
			return completingSubject{}, err
		}
		return completingSubject{reattribution: subject}, nil
	}
	if err := checkCancellationSubjectChanged(ctx, tx, d.req, d.cancellation); err != nil {
		return completingSubject{}, err
	}
	return completingSubject{}, nil
}

func officerRevisionCompletingSubject(ctx context.Context, tx pgx.Tx,
	req Request,
) (completingSubject, error) {
	payload, err := decodeOfficerRevisionPayload(req)
	if err != nil {
		return completingSubject{}, err
	}
	subject, err := loadOfficerRevisionSubject(ctx, tx, req, payload)
	if err != nil {
		return completingSubject{}, err
	}
	return completingSubject{officerRevision: subject}, nil
}

func (s *RequestService) applyCompletingApproval(ctx context.Context, tx pgx.Tx,
	d *decisionContext, subject completingSubject, reason string,
) (decisionEffect, error) {
	switch d.req.Kind {
	case RequestKindExtension, RequestKindExtensionOverride:
		return s.applyExtensionDecision(ctx, tx, d, subject.extension, reason)
	case RequestKindGroupExtension:
		return s.applyGroupExtensionDecision(ctx, tx, d, subject.groupExtension, reason)
	case RequestKindWaiver:
		return applyWaiverDecision(ctx, tx, d)
	case RequestKindElectronicFilingWaiver:
		if err := applyElectronicFilingWaiverApproval(ctx, tx, *d); err != nil {
			return decisionEffect{}, err
		}
		return decisionEffect{}, moveRequestState(ctx, tx, &d.req, RequestStateApproved,
			requestCauseApproved, d.actor, d.now)
	case RequestKindIntakeCorrection:
		return s.applyIntakeCorrectionDecision(ctx, tx, d)
	case RequestKindAmendmentReview:
		return s.approveAmendmentReviewVersion(ctx, tx, d)
	case RequestKindDeemedAssessment:
		if err := s.applyDeemedAssessmentApproval(ctx, tx, d); err != nil {
			return decisionEffect{}, err
		}
		if err := moveRequestState(ctx, tx, &d.req, RequestStateApproved,
			requestCauseApproved, d.actor, d.now); err != nil {
			return decisionEffect{}, err
		}
		return decisionEffect{}, nil
	case RequestKindOfficerRevision:
		return s.applyOfficerRevisionDecision(ctx, tx, d, subject.officerRevision)
	case RequestKindCancellation:
		return s.applyCancellationDecision(ctx, tx, d)
	case RequestKindReattribution:
		return s.applyReattributionDecision(ctx, tx, d, subject.reattribution)
	default:
		return decisionEffect{},
			fmt.Errorf("unsupported request %s kind %q", d.req.Reference, d.req.Kind)
	}
}

func (s *RequestService) applyCancellationDecision(ctx context.Context, tx pgx.Tx,
	d *decisionContext,
) (decisionEffect, error) {
	cancellation, err := decodeCancellationPayload(d.req)
	if err != nil {
		return decisionEffect{}, err
	}
	if err := s.applyCancellationApproval(ctx, tx, *d, cancellation); err != nil {
		return decisionEffect{}, err
	}
	if err := moveRequestState(ctx, tx, &d.req, RequestStateApproved,
		requestCauseApproved, d.actor, d.now); err != nil {
		return decisionEffect{}, err
	}
	return decisionEffect{}, nil
}

func (s *RequestService) applyExtensionDecision(ctx context.Context, tx pgx.Tx,
	d *decisionContext, payload ExtensionPayload, reason string,
) (decisionEffect, error) {
	effect, err := applyExtensionApproval(ctx, tx, *d, payload)
	if err != nil {
		return decisionEffect{}, err
	}
	if err := moveRequestState(ctx, tx, &d.req, RequestStateApproved,
		requestCauseApproved, d.actor, d.now); err != nil {
		return decisionEffect{}, err
	}
	return decisionEffect{}, publishExtensionDecision(ctx, tx, *d, decisionEvent{
		decision: RequestStateApproved, reason: reason,
		previous: effect.previousDue, next: effect.newDue,
	})
}

func (s *RequestService) applyGroupExtensionDecision(ctx context.Context, tx pgx.Tx,
	d *decisionContext, payload GroupExtensionPayload, reason string,
) (decisionEffect, error) {
	moved, err := s.applyGroupExtensionApproval(ctx, tx, *d, payload)
	if err != nil {
		return decisionEffect{}, err
	}
	if err := moveRequestState(ctx, tx, &d.req, RequestStateApproved,
		requestCauseApproved, d.actor, d.now); err != nil {
		return decisionEffect{}, err
	}
	return decisionEffect{}, s.publishGroupExtensionApproved(ctx, tx, *d, moved, reason)
}

func applyWaiverDecision(ctx context.Context, tx pgx.Tx,
	d *decisionContext,
) (decisionEffect, error) {
	if err := applyWaiverApproval(ctx, tx, *d); err != nil {
		return decisionEffect{}, err
	}
	return decisionEffect{}, moveRequestState(ctx, tx, &d.req, RequestStateApproved,
		requestCauseApproved, d.actor, d.now)
}

func (s *RequestService) applyIntakeCorrectionDecision(ctx context.Context, tx pgx.Tx,
	d *decisionContext,
) (decisionEffect, error) {
	payload, err := decodeIntakeCorrectionPayload(d.req)
	if err != nil {
		return decisionEffect{}, err
	}
	return decisionEffect{}, s.applyIntakeCorrectionApproval(ctx, tx, d, payload)
}

func (s *RequestService) applyOfficerRevisionDecision(ctx context.Context, tx pgx.Tx,
	d *decisionContext, subject officerRevisionSubject,
) (decisionEffect, error) {
	versionNo, err := s.applyOfficerRevisionApproval(ctx, tx, d, subject)
	if err != nil {
		return decisionEffect{}, err
	}
	if err := moveRequestState(ctx, tx, &d.req, RequestStateApproved,
		requestCauseApproved, d.actor, d.now); err != nil {
		return decisionEffect{}, err
	}
	return decisionEffect{returnRef: d.req.SubjectReference, versionNo: versionNo}, nil
}

func (s *RequestService) endRequest(ctx context.Context, tx pgx.Tx,
	d decisionContext, level int, decision, reason string,
) (RequestView, error) {
	if err := insertVote(ctx, tx, d, level, decision, reason); err != nil {
		return RequestView{}, err
	}
	toState, cause := RequestStateRejected, requestCauseRejected
	if decision == RequestDecisionSendBack {
		toState, cause = RequestStateSentBack, requestCauseSentBack
	}
	if err := moveRequestState(ctx, tx, &d.req, toState, cause, d.actor, d.now); err != nil {
		return RequestView{}, err
	}
	ev := decisionEvent{decision: toState, reason: reason}
	switch d.req.Kind {
	case RequestKindGroupExtension:
		if err := s.publishGroupExtensionDecision(ctx, tx, d, ev); err != nil {
			return RequestView{}, err
		}
	case RequestKindExtension, RequestKindExtensionOverride:
		if err := publishExtensionDecision(ctx, tx, d, ev); err != nil {
			return RequestView{}, err
		}
	case RequestKindRejectionReview:
		if err := s.finishRejectionReview(ctx, tx, d, reason); err != nil {
			return RequestView{}, err
		}
	case RequestKindAmendmentReview:
		if decision == RequestDecisionReject {
			if err := s.rejectAmendmentReviewVersion(ctx, tx, d, reason); err != nil {
				return RequestView{}, err
			}
		}
	}
	return s.requestViewAfter(ctx, tx, d.req)
}

func actorID(actor auth.Principal) domain.PrincipalID {
	return actor.ID
}

func decodeExtensionPayload(req Request) (ExtensionPayload, error) {
	var payload ExtensionPayload
	if err := json.Unmarshal(req.Payload, &payload); err != nil {
		return ExtensionPayload{}, fmt.Errorf("decode extension payload for %s: %w", req.Reference, err)
	}
	return payload, nil
}

func insertVote(ctx context.Context, tx pgx.Tx, d decisionContext, level int,
	decision, reason string,
) error {
	round := d.req.VoteRound
	if round < 1 {
		round = 1
	}
	_, err := tx.Exec(ctx,
		`INSERT INTO request_vote
		 (request, level, voter, decision, reason, recorded_at, vote_round)
		 VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		d.req.Reference, level, string(d.actor.ID), decision, reason, d.now.UTC(), round)
	if err != nil {
		return fmt.Errorf("insert request vote for %s: %w", d.req.Reference, err)
	}
	return nil
}

func moveRequestState(ctx context.Context, tx pgx.Tx, req *Request,
	toState, cause string, actor auth.Principal, now time.Time,
) error {
	fromState := req.State
	tag, err := tx.Exec(ctx,
		`UPDATE request SET state = $2, revision = revision + 1
		 WHERE reference = $1 AND revision = $3 AND state = $4`,
		req.Reference, toState, req.Revision, fromState)
	if err != nil {
		return fmt.Errorf("move request %s to %s: %w", req.Reference, toState, err)
	}
	if tag.RowsAffected() != 1 {
		return domain.NewConflict(domain.ReasonStaleRevision, "/revision",
			"request changed before the decision committed")
	}
	sequence, err := nextRequestHistorySequence(ctx, tx, req.Reference)
	if err != nil {
		return err
	}
	if err := appendRequestHistory(ctx, tx, requestHistoryInsert{
		request: req.Reference, sequence: sequence, fromState: fromState,
		toState: toState, cause: cause, actor: string(actor.ID), at: now,
	}); err != nil {
		return err
	}
	req.State = toState
	req.Revision++
	return nil
}

func (s *RequestService) requestViewAfter(ctx context.Context, tx pgx.Tx,
	req Request,
) (RequestView, error) {
	history, err := loadRequestHistory(ctx, tx, req.Reference)
	if err != nil {
		return RequestView{}, err
	}
	view, err := buildRequestView(req, history)
	if err != nil {
		return RequestView{}, err
	}
	if req.Kind == RequestKindOfficerRevision {
		return s.withOfficerRevisionDifferences(ctx, tx, req, view)
	}
	return view, nil
}
