package registration

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

// LegalReferralQueue lists open legal referrals for the legal officer's own
// office with the application state, holds and processing clock.
func (s *Service) LegalReferralQueue(ctx context.Context, actor auth.Principal, requestID string) ([]LegalReferral, error) {
	if actor.ID == "" || !actor.HasRole(auth.RoleLegalOfficer) || !s.assignmentMatches(actor, string(actor.Office), "") {
		if err := s.recordLegalQueueDenied(ctx, actor, requestID); err != nil {
			return nil, err
		}
		return nil, domain.ErrForbidden
	}
	now := s.clock.Now().UTC()
	var out []LegalReferral
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		items, err := listOpenLegalReferrals(ctx, tx, string(actor.Office), s.visibleSegments(actor))
		if err != nil {
			return err
		}
		if err := s.recordRead(ctx, tx, actor, auditReadInput{office: string(actor.Office), requestID: requestID, purpose: audit.PurposeReadSearch, targetKind: refusalTargetLegalQueue, target: refusalTargetLegalQueue, reason: "legal_queue_read"}); err != nil {
			return err
		}
		out = items
		return nil
	})
	if err != nil {
		return nil, err
	}
	for i := range out {
		if err := s.hydrateLegalReferral(ctx, &out[i], now); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (s *Service) recordLegalQueueDenied(ctx context.Context, actor auth.Principal, requestID string) error {
	return s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return s.recordReadDenied(ctx, tx, actor, auditReadInput{office: refusalOffice(actor), requestID: requestID, purpose: audit.PurposeReadSearch, targetKind: refusalTargetLegalQueue, reason: refusalReasonForbidden})
	})
}

func (s *Service) hydrateLegalReferral(ctx context.Context, referral *LegalReferral, now time.Time) error {
	if referral.Registration != "" {
		if referral.State == LegalReferralOpen {
			referral.Holds = []string{HoldLegalAdvice}
		}
		return nil
	}
	clockView, err := loadProcessingView(ctx, s.store, referral.Application, now, s.pack.Processing.DigitalVatDeadlineHours)
	if err != nil {
		return err
	}
	referral.ProcessingClock = clockView
	app, found, err := loadApplication(ctx, s.store, referral.Application, false)
	if err != nil {
		return err
	}
	if found {
		referral.ApplicationState = app.State
		referral.Holds = append([]string(nil), app.Holds...)
	}
	return nil
}

// ReferForLegalAdvice routes a submitted or held application to the legal
// officer queue, records the statutory question as append-only history, adds
// the legal_advice hold and pauses the processing clock until the written
// opinion and its evidence arrive.
func (s *Service) ReferForLegalAdvice(ctx context.Context, actor auth.Principal, requestID, reference string,
	req LegalReferralRequest) (Application, error) {
	if s.store == nil {
		return Application{}, fmt.Errorf("refer legal advice: store unavailable")
	}
	if err := s.requireReferralRole(actor); err != nil {
		return Application{}, err
	}
	now := s.clock.Now().UTC()
	var out Application
	var outcomeErr error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		app, found, err := loadApplication(ctx, tx, reference, true)
		if err != nil {
			return err
		}
		question, referral, err := s.prepareReferral(ctx, tx, actor, app, found, req, now)
		if err != nil {
			return err
		}
		out, err = s.persistReferral(ctx, tx, legalReferralInput{actor: actor, requestID: requestID, app: app, referral: referral, question: question, now: now})
		if errors.As(err, new(refusal)) {
			outcomeErr = err
			return nil
		}
		return err
	})
	if err != nil {
		return Application{}, err
	}
	if outcomeErr != nil {
		return Application{}, s.recordReferralRefusal(ctx, actor, requestID, outcomeErr)
	}
	if err := s.hydrate(ctx, actor, &out); err != nil {
		return Application{}, err
	}
	return out, nil
}

func (s *Service) requireReferralRole(actor auth.Principal) error {
	if actor.ID == "" || !actor.HasRole(auth.RoleSupervisor) || !s.assignmentMatches(actor, string(actor.Office), "") {
		return domain.ErrForbidden
	}
	return nil
}

func (s *Service) prepareReferral(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	app Application, found bool, req LegalReferralRequest, now time.Time) (string, LegalReferral, error) {
	if !found {
		return "", LegalReferral{}, refuse(refusalTargetApplication, "", domain.ErrNotFound)
	}
	if !s.assignmentMatches(actor, app.Office, app.segment) {
		return "", LegalReferral{}, refuse(refusalTargetApplication, app.Office, domain.ErrNotFound)
	}
	revision, question, parseErr := parseLegalReferralRequest(app, req)
	if parseErr != nil {
		return "", LegalReferral{}, refuse(app.Reference, app.Office, parseErr)
	}
	if err := checkReferralState(ctx, tx, app, revision); err != nil {
		return "", LegalReferral{}, refuse(app.Reference, app.Office, err)
	}
	referral := LegalReferral{
		Reference:           legalReferralReference(),
		Application:         app.Reference,
		ApplicationRevision: app.Revision,
		Question:            question,
		State:               LegalReferralOpen,
		ReferredBy:          string(actor.ID),
		Office:              app.Office,
		PackVersion:         s.referralPackVersion(app.PackVersion),
		CreatedAt:           now,
		UpdatedAt:           now,
	}
	return question, referral, nil
}

func (s *Service) referralPackVersion(version string) string {
	if version == "" {
		return s.pack.Edition
	}
	return version
}

func checkReferralState(ctx context.Context, tx pgx.Tx, app Application, revision int) error {
	if revision != app.Revision {
		return ErrStaleRevision
	}
	if app.State != StateSubmitted && app.State != StateHeld {
		return domain.NewConflict(domain.ReasonLegalReferralConflict, pointerState, "application state does not allow a legal referral")
	}
	open, err := hasOpenLegalReferral(ctx, tx, app.Reference)
	if err != nil {
		return err
	}
	if open {
		return domain.NewConflict(domain.ReasonLegalReferralConflict, pointerLegalReferral, "application already has an open legal referral")
	}
	return nil
}

// legalReferralInput carries the values shared by the legal referral
// persistence helpers.
type legalReferralInput struct {
	actor     auth.Principal
	requestID string
	app       Application
	referral  LegalReferral
	question  string
	now       time.Time
}

type legalOpinionInput struct {
	actor     auth.Principal
	requestID string
	app       Application
	referral  LegalReferral
	req       LegalOpinionRequest
	now       time.Time
}

type legalOpinionRecordInput struct {
	actor     auth.Principal
	requestID string
	app       Application
	referral  LegalReferral
	opinion   string
	evidence  []string
}

func (s *Service) persistReferral(ctx context.Context, tx pgx.Tx, in legalReferralInput) (Application, error) {
	if err := insertLegalReferral(ctx, tx, in.referral); err != nil {
		return Application{}, refuse(in.app.Reference, in.app.Office, err)
	}
	holds, nextState := referralState(in.app)
	if err := s.moveToLegalHold(ctx, tx, in, holds, nextState); err != nil {
		return Application{}, err
	}
	if err := addProcessingPause(ctx, tx, in.app.Reference, HoldLegalAdvice, in.now); err != nil {
		return Application{}, err
	}
	if err := s.notifyLegalReferral(ctx, tx, in, in.question); err != nil {
		return Application{}, err
	}
	app := in.app
	app.State = nextState
	app.Holds = holds
	app.UpdatedAt = in.now
	return app, nil
}

func referralState(app Application) ([]string, string) {
	holds := addHold(app.Holds, HoldLegalAdvice)
	nextState := app.State
	if nextState == StateSubmitted {
		nextState = StateHeld
	}
	return holds, nextState
}

func (s *Service) moveToLegalHold(ctx context.Context, tx pgx.Tx, in legalReferralInput, holds []string,
	nextState string) error {
	app, referral := in.app, in.referral
	updated, err := updateApplicationState(ctx, tx, applicationStateInput{reference: app.Reference, revision: app.Revision, fromState: app.State, toState: nextState, holds: holds, now: in.now})
	if err != nil {
		return err
	}
	if !updated {
		return refuse(app.Reference, app.Office, domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, detailApplicationStateChanged))
	}
	changed := []string{fieldHolds, fieldLegalReferral}
	if nextState != app.State {
		changed = append([]string{fieldState}, changed...)
	}
	metadata := map[string]any{fieldLegalReferral: referral.Reference, "question": in.question}
	return s.writeHistoryMetadata(ctx, tx, historyInput{target: app.Reference, revision: app.Revision, action: ActionLegalReferralOpened, actor: in.actor.ID, office: app.Office, previous: app.State, next: nextState, changed: changed, reason: in.question, purpose: purposeDecision, channel: channelStaff, requestID: in.requestID, metadata: metadata})
}

func (s *Service) notifyLegalReferral(ctx context.Context, tx pgx.Tx, in legalReferralInput, reason string) error {
	_, err := outbox.AppendSuspensionNotice(ctx, tx, outbox.SuspensionNotice{
		CaseReference: in.referral.Reference,
		Registration:  in.app.Reference,
		Recipient:     string(auth.RoleLegalOfficer),
		Kind:          outbox.ActionLegalAdviceReferred,
		Reason:        reason,
		Actor:         string(in.actor.ID),
		Office:        in.app.Office,
		RequestID:     in.requestID,
		Time:          in.now,
	})
	if err != nil {
		return fmt.Errorf("append legal referral notice: %w", err)
	}
	return nil
}

func (s *Service) recordReferralRefusal(ctx context.Context, actor auth.Principal, requestID string, err error) error {
	var ref refusal
	if !errors.As(err, &ref) {
		return err
	}
	auditErr := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return s.recordActionFailed(ctx, tx, actor, actionFailedInput{office: ref.office, requestID: requestID, purpose: purposeDecision, target: ref.target, reason: refusalReason(ref.cause)})
	})
	if auditErr != nil {
		return auditErr
	}
	return ref.cause
}

// RecordLegalOpinion records the legal officer's written opinion and evidence
// on an open referral, notifies the referring supervisor, clears only the legal
// hold and resumes the processing clock when no other requested material is
// outstanding.
func (s *Service) RecordLegalOpinion(ctx context.Context, actor auth.Principal, requestID, reference string,
	req LegalOpinionRequest) (LegalReferral, error) {
	if s.store == nil {
		return LegalReferral{}, fmt.Errorf("record legal opinion: store unavailable")
	}
	if err := s.requireLegalOfficerRole(actor); err != nil {
		return LegalReferral{}, err
	}
	now := s.clock.Now().UTC()
	var out LegalReferral
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		referral, app, err := s.loadOpenReferralTarget(ctx, tx, actor, reference)
		if err != nil {
			return err
		}
		answered, err := s.applyLegalOpinion(ctx, tx, legalOpinionInput{actor: actor, requestID: requestID, app: app, referral: referral, req: req, now: now})
		if err != nil {
			return err
		}
		out = answered
		return nil
	})
	if err != nil {
		if isRefusal(err) {
			return LegalReferral{}, s.recordReferralRefusal(ctx, actor, requestID, refuse(reference, refusalOffice(actor), err))
		}
		return LegalReferral{}, err
	}
	if err := s.hydrateLegalReferral(ctx, &out, now); err != nil {
		return LegalReferral{}, err
	}
	return out, nil
}

func (s *Service) requireLegalOfficerRole(actor auth.Principal) error {
	if actor.ID == "" || !actor.HasRole(auth.RoleLegalOfficer) || !s.assignmentMatches(actor, string(actor.Office), "") {
		return domain.ErrForbidden
	}
	return nil
}

func (s *Service) loadOpenReferralTarget(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	reference string) (LegalReferral, Application, error) {
	referral, found, err := loadLegalReferral(ctx, tx, reference, true)
	if err != nil {
		return LegalReferral{}, Application{}, err
	}
	if !found || !s.officeMatches(actor, referral.Office) {
		return LegalReferral{}, Application{}, ErrLegalReferralNotFound
	}
	if referral.State != LegalReferralOpen {
		return LegalReferral{}, Application{}, domain.NewConflict(domain.ReasonLegalReferralConflict, pointerLegalReferral, "legal referral is not open")
	}
	if referral.Registration != "" {
		target, err := s.typeOpinionTarget(ctx, tx, actor, referral)
		return referral, target, err
	}
	app, found, err := loadApplication(ctx, tx, referral.Application, true)
	if err != nil {
		return LegalReferral{}, Application{}, err
	}
	if !found {
		return LegalReferral{}, Application{}, domain.NewConflict(domain.ReasonLegalReferralConflict, pointerLegalReferral, "legal referral application is not available")
	}
	if !s.assignmentMatches(actor, app.Office, app.segment) {
		return LegalReferral{}, Application{}, ErrLegalReferralNotFound
	}
	if app.State != StateSubmitted && app.State != StateHeld && app.State != StateReturned {
		return LegalReferral{}, Application{}, domain.NewConflict(domain.ReasonLegalReferralConflict, pointerState, "application state does not allow a legal opinion")
	}
	return referral, app, nil
}

func (s *Service) applyLegalOpinion(ctx context.Context, tx pgx.Tx, in legalOpinionInput) (LegalReferral, error) {
	app, referral, req := in.app, in.referral, in.req
	if req.Revision != nil && *req.Revision != app.Revision {
		return LegalReferral{}, ErrStaleRevision
	}
	opinion, evidence, err := parseLegalOpinionRequest(app, req, func(v string) bool {
		return s.pack != nil && validEvidenceReference(v, s.pack)
	})
	if err != nil {
		return LegalReferral{}, err
	}
	evidenceApp := app
	if referral.Registration != "" {
		evidenceApp = Application{Reference: referral.Application, Revision: referral.ApplicationRevision}
	}
	if err := s.checkAttachments(ctx, tx, evidenceApp, evidence, req.AttachmentDigests); err != nil {
		return LegalReferral{}, err
	}
	answered, err := answerLegalReferral(ctx, tx, referral.Reference, legalAnswer{
		answeredBy: string(in.actor.ID), opinion: opinion, evidence: evidence, digests: req.AttachmentDigests, now: in.now,
	})
	if err != nil {
		return LegalReferral{}, err
	}
	if !answered {
		return LegalReferral{}, domain.NewConflict(domain.ReasonLegalReferralConflict, pointerLegalReferral, "legal referral was already answered")
	}
	referral = markAnsweredReferral(referral, string(in.actor.ID), opinion, evidence, in.now)
	referral.AttachmentDigests = req.AttachmentDigests
	if referral.Registration != "" {
		if err := s.typeReferralHistory(ctx, tx, app, in.actor, in.requestID, referral.Reference, ActionLegalOpinionRecorded); err != nil {
			return LegalReferral{}, err
		}
		return referral, s.notifySupervisor(ctx, tx, referral, app, in.actor, in.requestID, in.now)
	}
	return s.finishApplicationOpinion(ctx, tx, in, referral)
}

func (s *Service) finishApplicationOpinion(ctx context.Context, tx pgx.Tx, in legalOpinionInput, referral LegalReferral) (LegalReferral, error) {
	app := in.app
	if err := s.recordOpinionHistory(ctx, tx, legalOpinionRecordInput{actor: in.actor, requestID: in.requestID, app: app, referral: referral, opinion: referral.Opinion, evidence: referral.EvidenceReferences}); err != nil {
		return LegalReferral{}, err
	}
	if referral.ApplicationRevision == app.Revision {
		app.Holds = removeHold(app.Holds, holdOpinionRequired)
	}
	previous := app.State
	if err := releaseReferralHold(ctx, tx, &app, in.now); err != nil {
		return LegalReferral{}, err
	}
	if previous != app.State {
		if err := s.writeHistory(ctx, tx, historyInput{target: app.Reference, revision: app.Revision, action: ActionSubmitted, actor: in.actor.ID, office: app.Office, previous: previous, next: app.State, changed: []string{fieldState, fieldHolds}, reason: "legal advice received", purpose: purposeDecision, channel: channelStaff, requestID: in.requestID}); err != nil {
			return LegalReferral{}, err
		}
	}
	if err := s.notifySupervisor(ctx, tx, referral, app, in.actor, in.requestID, in.now); err != nil {
		return LegalReferral{}, err
	}
	return referral, s.checkDigitalDeadline(ctx, tx, app, string(in.actor.ID), in.requestID, in.now)
}

func markAnsweredReferral(referral LegalReferral, answeredBy, opinion string,
	evidence []string, now time.Time) LegalReferral {
	referral.State = LegalReferralAnswered
	referral.AnsweredBy = answeredBy
	referral.Opinion = opinion
	referral.EvidenceReferences = evidence
	referral.AnsweredAt = &now
	referral.UpdatedAt = now
	return referral
}

func (s *Service) recordOpinionHistory(ctx context.Context, tx pgx.Tx, in legalOpinionRecordInput) error {
	metadata := map[string]any{
		fieldLegalReferral:    in.referral.Reference,
		"question":            in.referral.Question,
		"opinion":             in.opinion,
		"evidence_references": in.evidence,
		"attachment_digests":  in.referral.AttachmentDigests,
		"answered_by":         in.referral.AnsweredBy,
	}
	return s.writeHistoryMetadata(ctx, tx, historyInput{target: in.app.Reference, revision: in.app.Revision, action: ActionLegalOpinionRecorded, actor: in.actor.ID, office: in.app.Office, previous: in.app.State, next: in.app.State, changed: []string{fieldLegalReferral, "legal_opinion"}, reason: in.opinion, purpose: purposeDecision, channel: channelStaff, requestID: in.requestID, metadata: metadata})
}

func (s *Service) notifySupervisor(ctx context.Context, tx pgx.Tx, referral LegalReferral,
	app Application, actor auth.Principal, requestID string, now time.Time) error {
	_, err := outbox.AppendSuspensionNotice(ctx, tx, outbox.SuspensionNotice{
		CaseReference: referral.Reference,
		Registration:  app.Reference,
		Recipient:     referral.ReferredBy,
		Kind:          outbox.ActionLegalAdviceReturned,
		Reason:        "legal_opinion_recorded",
		Actor:         string(actor.ID),
		Office:        referral.Office,
		RequestID:     requestID,
		Time:          now,
	})
	if err != nil {
		return fmt.Errorf("append legal advice notice: %w", err)
	}
	return nil
}

// clarificationsFromHistory derives the owner-visible evidence requests from
// the append-only return history. Each return opens an evidence request; the
// first later submission in the same lineage resolves it.
func clarificationsFromHistory(entries []audit.HistoryEntry, currentState string) []Clarification {
	clarifications := make([]Clarification, 0)
	for index, entry := range entries {
		if entry.Action != ActionReturned {
			continue
		}
		c := Clarification{
			Reference:   fmt.Sprintf("clarification-%d", entry.ID),
			Revision:    entry.TargetRevision,
			Reason:      entry.Reason,
			RequestedBy: entry.Actor,
			RequestedAt: entry.RecordedAt,
			Status:      ClarificationOpen,
		}
		if later, ok := firstClarificationResolution(entries[index+1:], entry.TargetRevision, currentState); ok {
			c.Status = ClarificationResolved
			c.ResolvedRevision = later.TargetRevision
			at := later.RecordedAt
			c.ResolvedAt = &at
		}
		clarifications = append(clarifications, c)
	}
	return clarifications
}

func firstClarificationResolution(entries []audit.HistoryEntry, returnedRevision int, currentState string) (audit.HistoryEntry, bool) {
	for _, later := range entries {
		if later.Action == ActionSubmitted && later.TargetRevision > returnedRevision {
			return later, true
		}
	}
	if currentState == StateReturned {
		return audit.HistoryEntry{}, false
	}
	for _, later := range entries {
		if later.Action == ActionSubmitted || later.Action == ActionRevision ||
			later.Action == ActionWithdrawn || later.Action == ActionRejected {
			return later, true
		}
	}
	return audit.HistoryEntry{}, false
}
