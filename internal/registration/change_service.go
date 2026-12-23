package registration

import (
	"context"
	"crypto/rand"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/protected"
)

const refusalTargetChanges = "profile-changes"

func (s *Service) captureProfileChangeSet(ctx context.Context, tx pgx.Tx, app Application, now time.Time) (string, error) {
	if app.Purpose != PurposeProfileAmendment || app.Party == "" || app.PriorPartyRevision < 1 {
		return "", domain.NewConflict(domain.ReasonChangeSetConflict, "/change_set", "profile change set requires a profile amendment application")
	}
	fromRevision := app.PriorPartyRevision
	toRevision := fromRevision + 1
	existing, found, err := loadChangeSetReference(ctx, tx, app.Reference, app.Revision, fromRevision, toRevision)
	if err != nil {
		return "", err
	}
	if found {
		return existing, nil
	}
	base, found, err := loadPartyProfile(ctx, tx, app.Party, fromRevision)
	if err != nil {
		return "", err
	}
	if !found {
		return "", fmt.Errorf("party profile missing for %s revision %d", app.Party, fromRevision)
	}
	changes, err := diffProfileValues(base, app.Profile)
	if err != nil {
		return "", err
	}
	evidence, err := s.loadChangeEvidence(ctx, tx, app)
	if err != nil {
		return "", err
	}
	reference := changeSetReferenceTag + strings.ToLower(rand.Text())
	inserted, err := insertChangeSet(ctx, tx, changeSetInsert{
		reference: reference, application: app.Reference, applicationRevision: app.Revision,
		partyRef: app.Party, fromRevision: fromRevision, toRevision: toRevision, capturedAt: now,
	})
	if err != nil {
		return "", err
	}
	if !inserted {
		return loadExistingChangeSetReference(ctx, tx, app, fromRevision, toRevision)
	}
	if err := s.storeChangeDiffs(ctx, tx, reference, changes, evidence); err != nil {
		return "", err
	}
	return reference, nil
}

func loadExistingChangeSetReference(ctx context.Context, tx pgx.Tx, app Application, fromRevision, toRevision int) (string, error) {
	existing, found, err := loadChangeSetReference(ctx, tx, app.Reference, app.Revision, fromRevision, toRevision)
	if err != nil {
		return "", err
	}
	if !found {
		return "", fmt.Errorf("profile change set missing after conflict for %s revision %d", app.Reference, app.Revision)
	}
	return existing, nil
}

func (s *Service) storeChangeDiffs(ctx context.Context, tx pgx.Tx, reference string,
	changes []fieldDifference, evidence changeEvidence) error {
	for _, change := range changes {
		before, err := s.protectedKey.Seal(change.Before)
		if err != nil {
			return fmt.Errorf("protect before value for %s: %w", change.FieldPath, err)
		}
		after, err := s.protectedKey.Seal(change.After)
		if err != nil {
			return fmt.Errorf("protect after value for %s: %w", change.FieldPath, err)
		}
		if err := insertFieldChange(ctx, tx, reference, change.FieldPath, before, after,
			evidenceForField(evidence, change.FieldPath)); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) captureSubmissionChanges(ctx context.Context, tx pgx.Tx, app Application, now time.Time) error {
	if app.Purpose != PurposeProfileAmendment {
		return nil
	}
	_, err := s.captureProfileChangeSet(ctx, tx, app, now)
	return err
}

type amendmentHistoryRecord struct {
	app          Application
	partyRef     string
	nextRevision int
	actor        domain.PrincipalID
	reason       string
	changeSetRef string
	changed      []string
	requestID    string
}

func (s *Service) writeProfileAmendmentHistory(ctx context.Context, tx pgx.Tx,
	h amendmentHistoryRecord) error {
	changed := h.changed
	if changed == nil {
		changed = []string{}
	}
	return s.audit.WriteHistory(ctx, tx, audit.HistoryRecord{
		Target:               h.partyRef,
		TargetRevision:       h.nextRevision,
		Action:               ActionProfileAmended,
		Actor:                h.actor,
		Office:               officeOr(h.app.Office, fallbackOffice),
		Outcome:              outcomeSuccess,
		ChangedFields:        changed,
		Reason:               h.reason,
		Purpose:              PurposeProfileAmendment,
		BasisReference:       h.changeSetRef,
		Channel:              channelStaff,
		CorrelationReference: h.requestID,
	})
}

func validateChangeReviewPair(fromRevision, toRevision int) error {
	if fromRevision == 0 && toRevision == 0 {
		return nil
	}
	issues := issueList{}
	if fromRevision < 1 {
		issues.add("/from_revision", reasonInvalidValue, "from_revision must be a positive integer")
	}
	if toRevision < 1 {
		issues.add("/to_revision", reasonInvalidValue, "to_revision must be a positive integer")
	}
	if len(issues) > 0 {
		return validationError(issues)
	}
	if toRevision <= fromRevision {
		issues.add("/to_revision", reasonInvalidValue, "to_revision must be greater than from_revision")
		return validationError(issues)
	}
	return nil
}

func (s *Service) authorizeChangeReview(actor auth.Principal, app Application) error {
	if actor.ID == "" || !actor.HasAnyRole(auth.RoleChecker, auth.RoleAuditor) {
		return domain.ErrNotFound
	}
	if app.Purpose != PurposeProfileAmendment {
		return domain.ErrNotFound
	}
	if !s.assignmentMatches(actor, app.Office, app.segment) {
		return domain.ErrNotFound
	}
	if !actor.HasFieldScope() {
		return domain.ErrNotFound
	}
	return nil
}

// ChangeReview returns the protected before/after differences for one proposal
// revision pair to a field-scoped checker or auditor in the serving office.
func (s *Service) ChangeReview(ctx context.Context, actor auth.Principal, requestID, reference string,
	fromRevision, toRevision int) (ChangeSetReview, error) {
	if err := validateChangeReviewPair(fromRevision, toRevision); err != nil {
		return ChangeSetReview{}, err
	}
	var out ChangeSetReview
	var outcomeErr error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		review, refused, txErr := s.buildChangeReviewTx(ctx, tx, actor, requestID, reference, fromRevision, toRevision)
		if txErr != nil {
			return txErr
		}
		if refused != nil {
			outcomeErr = refused.cause
			return nil
		}
		out = review
		return nil
	})
	if err != nil {
		return ChangeSetReview{}, err
	}
	if outcomeErr != nil {
		return ChangeSetReview{}, outcomeErr
	}
	return out, nil
}

// buildChangeReviewTx loads the stored changes for the requested revision pair,
// checks review authorization and records the protected read. A non-nil refused
// error is reported after the transaction commits.
func (s *Service) buildChangeReviewTx(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID, reference string, fromRevision, toRevision int,
) (ChangeSetReview, *changeReviewOutcome, error) {
	app, refused, txErr := s.loadChangeReviewApp(ctx, tx, actor, requestID, reference)
	if txErr != nil {
		return ChangeSetReview{}, nil, txErr
	}
	if refused != nil {
		return ChangeSetReview{}, refused, nil
	}
	from := app.PriorPartyRevision
	to := from + 1
	if fromRevision > 0 {
		from, to = fromRevision, toRevision
	}
	changeSetRef, found, err := loadLatestChangeSetForReview(ctx, tx, app.Reference, from, to)
	if err != nil {
		return ChangeSetReview{}, nil, err
	}
	if !found {
		return ChangeSetReview{}, &changeReviewOutcome{cause: domain.ErrNotFound}, s.recordReadDenied(ctx, tx, actor, auditReadInput{office: app.Office, requestID: requestID, purpose: audit.PurposeReadChanges, targetKind: refusalTargetChanges, reason: refusalReasonNotFound})
	}
	rows, err := loadStoredFieldChanges(ctx, tx, changeSetRef)
	if err != nil {
		return ChangeSetReview{}, nil, err
	}
	changes, err := s.scopedFieldChanges(actor, rows)
	if err != nil {
		return ChangeSetReview{}, nil, err
	}
	if err := s.recordRead(ctx, tx, actor, auditReadInput{office: app.Office, requestID: requestID, purpose: audit.PurposeReadChanges, targetKind: refusalTargetChanges, target: app.Reference, reason: "profile_changes_read"}); err != nil {
		return ChangeSetReview{}, nil, err
	}
	return ChangeSetReview{
		Request:      app.Reference,
		ChangeSet:    changeSetRef,
		FromRevision: from,
		ToRevision:   to,
		Changes:      changes,
	}, nil, nil
}

func (s *Service) loadChangeReviewApp(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID, reference string,
) (Application, *changeReviewOutcome, error) {
	app, found, err := loadApplication(ctx, tx, reference, false)
	if err != nil {
		return Application{}, nil, err
	}
	if !found {
		return Application{}, &changeReviewOutcome{cause: domain.ErrNotFound}, s.recordReadDenied(ctx, tx, actor, auditReadInput{office: refusalOffice(actor), requestID: requestID, purpose: audit.PurposeReadChanges, targetKind: refusalTargetChanges, reason: refusalReasonNotFound})
	}
	if err := s.authorizeChangeReview(actor, app); err != nil {
		return Application{}, &changeReviewOutcome{cause: domain.ErrNotFound}, s.recordReadDenied(ctx, tx, actor, auditReadInput{office: officeOr(app.Office, refusalOffice(actor)), requestID: requestID, purpose: audit.PurposeReadChanges, targetKind: refusalTargetChanges, reason: refusalReasonNotFound})
	}
	return app, nil, nil
}

// changeReviewOutcome carries a refusal cause from inside a transaction to the
// caller, which returns it after the transaction commits.
type changeReviewOutcome struct {
	cause error
}

func (s *Service) scopedFieldChanges(actor auth.Principal, rows []storedFieldChange) ([]FieldChange, error) {
	changes := make([]FieldChange, 0)
	for _, row := range rows {
		if !actor.FieldScoped(row.FieldPath) {
			continue
		}
		before, err := s.protectedKey.Open(row.BeforeCiphertext)
		if err != nil {
			return nil, fmt.Errorf("open before value for %s: %w", row.FieldPath, err)
		}
		after, err := s.protectedKey.Open(row.AfterCiphertext)
		if err != nil {
			return nil, fmt.Errorf("open after value for %s: %w", row.FieldPath, err)
		}
		prior, err := protected.MaskChange(row.FieldPath, before)
		if err != nil {
			return nil, err
		}
		next, err := protected.MaskChange(row.FieldPath, after)
		if err != nil {
			return nil, err
		}
		evidence := make([]string, len(row.EvidenceReferences))
		copy(evidence, row.EvidenceReferences)
		// Auditors can read proof references but cannot request officer download links.
		if !actor.HasAnyRole(auth.RoleChecker, auth.RoleMaker) {
			row.Attachments = nil
		}
		changes = append(changes, FieldChange{
			Attachments:        row.Attachments,
			FieldPath:          row.FieldPath,
			Before:             prior,
			After:              next,
			EvidenceReferences: evidence,
		})
	}
	return changes, nil
}
