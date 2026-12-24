package registration

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

// persistSegmentation evaluates and stores the immutable segmentation decision
// for one party profile revision inside the caller's transaction, together with
// its explanation history event.
type segmentationPersistInput struct {
	taxpayer    string
	application string
	office      string
	partyRef    string
	kind        string
	profile     party.Profile
	revision    int
	temporary   bool
	actor       domain.PrincipalID
	now         time.Time
	requestID   string
}

func (s *Service) persistSegmentation(ctx context.Context, tx pgx.Tx, in segmentationPersistInput) error {
	application, office, partyRef := in.application, in.office, in.partyRef
	kind, profile, revision := in.kind, in.profile, in.revision
	temporary, actor, now, requestID := in.temporary, in.actor, in.now, in.requestID
	facts := party.SegmentationFacts(kind, profile, temporary)
	if !temporary {
		if err := loadSegmentationAssessment(ctx, tx, partyRef, &facts); err != nil {
			return err
		}
	}
	decision := s.pack.EvaluateSegmentation(facts)
	priorBoundary, err := assignedBoundaryOrEmpty(ctx, tx, partyRef)
	if err != nil {
		return err
	}
	record := SegmentationRecord{
		Party:                partyRef,
		ProfileRevision:      revision,
		Application:          application,
		SegmentationDecision: decision,
		RecordedAt:           now,
	}
	if err := insertSegmentationDecision(ctx, tx, record); err != nil {
		return err
	}
	if in.taxpayer != "" {
		if err := s.profileSegmentTransfer(ctx, tx, in, decision); err != nil {
			return err
		}
	}
	boundary := assignmentBoundary(decision)
	previous := priorBoundary
	if previous == "" {
		previous = "unassigned"
	}
	// The event reports the assigned boundary. A new classification reaches
	// access only when its transfer is accepted, which writes a new assignment.
	segment := priorBoundary
	if segment == "" {
		segment = boundary
	}
	return s.writeHistory(ctx, tx, historyInput{
		target: partyRef, revision: revision, action: ActionSegmentationRecorded,
		actor: actor, office: office, previous: previous, next: boundary,
		changed: []string{"segmentation"}, reason: strings.Join(decision.Reasons, ","),
		purpose: purposeSegmentation, channel: channelService, requestID: requestID,
		taxpayerReference: in.taxpayer, effectiveDate: localDay(s.pack, now),
		segment: segment, previousSegment: priorBoundary,
	})
}

func parseSegmentationRevision(raw string) (int, error) {
	issues := issueList{}
	revision, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || revision < 1 {
		issues.add(pointerRevision, "invalid", "revision must be a positive integer")
		return 0, validationError(issues)
	}
	return revision, nil
}

// CurrentSegmentation returns the current persisted result and protected
// explanation with every preserved prior result to scoped staff in the party's
// serving office.
func (s *Service) CurrentSegmentation(ctx context.Context, actor auth.Principal, requestID, tin string) (SegmentationView, error) {
	return readSegmentation(ctx, s, actor, requestID, tin, "segmentation_read",
		func(ctx context.Context, tx pgx.Tx, partyInfo partyRecord, taxpayer TaxpayerSummary) (SegmentationView, bool, error) {
			current, found, err := loadCurrentSegmentation(ctx, tx, partyInfo.Reference)
			if err != nil || !found {
				return SegmentationView{}, false, err
			}
			history, err := loadSegmentationHistory(ctx, tx, partyInfo.Reference)
			if err != nil {
				return SegmentationView{}, false, err
			}
			return SegmentationView{
				Party: partyInfo.Reference, Taxpayer: taxpayer,
				ProfileRevision: partyInfo.Revision, Current: current, History: history,
			}, true, nil
		})
}

// SegmentationAtRevision returns the preserved explanation for one exact party
// profile revision.
func (s *Service) SegmentationAtRevision(ctx context.Context, actor auth.Principal, requestID, tin string, revision int) (SegmentationRecord, error) {
	return readSegmentation(ctx, s, actor, requestID, tin, "segmentation_explanation_read",
		func(ctx context.Context, tx pgx.Tx, partyInfo partyRecord, _ TaxpayerSummary) (SegmentationRecord, bool, error) {
			return loadSegmentationByRevision(ctx, tx, partyInfo.Reference, revision)
		})
}

func (s *Service) segmentationReadTarget(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID, tin string) (partyRecord, TaxpayerSummary, error, bool, error) {
	if actor.ID == "" || !actor.HasAnyRole(auth.RoleMaker, auth.RoleChecker, auth.RoleAuditor) || !s.validStaffOffice(actor) {
		return partyRecord{}, TaxpayerSummary{}, domain.ErrForbidden, true,
			s.recordReadDenied(ctx, tx, actor, auditReadInput{office: refusalOffice(actor), requestID: requestID, purpose: audit.PurposeReadDetail, targetKind: refusalTargetSegmentation, reason: refusalReasonForbidden})
	}
	if !s.pack.TINRule().ValidTIN(tin) {
		return partyRecord{}, TaxpayerSummary{}, validationError(issueList{{Pointer: tinPointer, Reason: reasonInvalidFormat, Detail: detailInvalidTIN}}), true,
			s.recordReadDenied(ctx, tx, actor, auditReadInput{office: string(actor.Office), requestID: requestID, purpose: audit.PurposeReadDetail, targetKind: refusalTargetSegmentation, reason: refusalReasonValidationFailed})
	}
	partyInfo, taxpayer, found, err := loadPartyByTIN(ctx, tx, tin)
	if err != nil {
		return partyRecord{}, TaxpayerSummary{}, nil, false, err
	}
	if !found {
		return partyRecord{}, TaxpayerSummary{}, domain.ErrNotFound, true,
			s.recordReadDenied(ctx, tx, actor, auditReadInput{office: string(actor.Office), requestID: requestID, purpose: audit.PurposeReadDetail, targetKind: refusalTargetSegmentation, reason: refusalReasonNotFound})
	}
	if !s.assignmentMatches(actor, partyInfo.Office, partyInfo.segment) {
		allowed, accessErr := s.receivingDossierAccess(ctx, tx, actor, taxpayer.Reference, partyInfo.segment)
		if accessErr != nil {
			return partyRecord{}, TaxpayerSummary{}, nil, false, accessErr
		}
		if !allowed {
			return partyRecord{}, TaxpayerSummary{}, domain.ErrNotFound, true,
				s.recordReadDenied(ctx, tx, actor, auditReadInput{office: string(actor.Office), requestID: requestID, purpose: audit.PurposeReadDetail, targetKind: refusalTargetSegmentation, reason: refusalReasonNotFound})
		}
	}
	return partyInfo, taxpayer, nil, false, nil
}

func readSegmentation[T any](ctx context.Context, s *Service, actor auth.Principal, requestID, tin, auditReason string,
	load func(context.Context, pgx.Tx, partyRecord, TaxpayerSummary) (T, bool, error)) (T, error) {
	var zero T
	var out T
	var outcomeErr error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		partyInfo, taxpayer, resultErr, denied, txErr := s.segmentationReadTarget(ctx, tx, actor, requestID, tin)
		if txErr != nil {
			return txErr
		}
		if denied {
			outcomeErr = resultErr
			return nil
		}
		value, ok, err := load(ctx, tx, partyInfo, taxpayer)
		if err != nil {
			return err
		}
		if !ok {
			outcomeErr = domain.ErrNotFound
			return s.recordReadDenied(ctx, tx, actor, auditReadInput{office: partyInfo.Office, requestID: requestID, purpose: audit.PurposeReadDetail, targetKind: refusalTargetSegmentation, reason: refusalReasonNotFound})
		}
		if err := s.recordRead(ctx, tx, actor, auditReadInput{office: partyInfo.Office, requestID: requestID, purpose: audit.PurposeReadDetail, targetKind: refusalTargetSegmentation, target: partyInfo.Reference, reason: auditReason}); err != nil {
			return err
		}
		out = value
		return nil
	})
	if err != nil {
		return zero, err
	}
	if outcomeErr != nil {
		return zero, outcomeErr
	}
	return out, nil
}
