package filing

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

// RequestKindRejectionReview routes blocking capture issues to a checker.
const RequestKindRejectionReview = "rejection_review"

type rejectionReviewPayload struct {
	Version         int               `json:"version"`
	VersionRevision int               `json:"version_revision"`
	Issues          []AssessmentIssue `json:"issues"`
}

func openRejectionReview(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack,
	r assessmentVersionRecord, in assessmentInput) error {
	if err := insertAssessmentIssues(ctx, tx, in.view); err != nil {
		return err
	}
	record, found, err := loadAmendmentReviewVersion(ctx, tx, r.returnRef, r.versionNo)
	if err != nil {
		return err
	}
	if !found {
		return requestChanged()
	}
	revision, err := transitionAmendmentReviewVersion(ctx, tx, amendmentVersionTransition{
		record: record, fromState: ReturnStateSubmitted, toState: ReturnStateAwaitingApproval,
		cause: RequestKindRejectionReview, actor: assessmentActor, at: in.now,
	})
	if err != nil {
		return err
	}
	payload := rejectionReviewPayload{Version: r.versionNo, VersionRevision: revision, Issues: in.view.Issues}
	ref, err := openVersionReviewRequest(ctx, tx, pack, record, RequestKindRejectionReview, payload, in.now)
	if err != nil {
		return err
	}
	// The submitter is the proposer. Include the other keying pass and anyone
	// who chose a value when the two passes disagreed.
	_, err = tx.Exec(ctx, `WITH documents AS (
  SELECT reference FROM paper_document WHERE resulting_return=$2 AND resulting_version=$3
 )
 INSERT INTO request_contributor (request,principal)
 SELECT $1,officer FROM capture_attempt WHERE document IN (SELECT reference FROM documents)
 UNION
 SELECT $1,resolved_by FROM capture_discrepancy WHERE resolved_by IS NOT NULL
 AND document IN (SELECT reference FROM documents)`, ref, r.returnRef, r.versionNo)
	if err != nil {
		return fmt.Errorf("record capture contributors: %w", err)
	}
	return nil
}

func validateReviewDecision(kind, decision, reason string) error {
	if kind != RequestKindRejectionReview {
		return nil
	}
	if decision == RequestDecisionApprove {
		return &RequestValidationError{Issues: []RequestIssue{{Pointer: requestPointerDecision, Reason: reasonObligationUnknownCode, Detail: "reject the captured version or send it back for correction"}}}
	}
	if decision == RequestDecisionSendBack && reason == "" {
		return &RequestValidationError{Issues: []RequestIssue{{Pointer: requestPointerReason, Reason: reasonFieldReasonRequired, Detail: "explain the correction needed"}}}
	}
	return nil
}

func (s *RequestService) finishRejectionReview(ctx context.Context, tx pgx.Tx, d decisionContext, reason string) error {
	record, err := lockReturnForSubmission(ctx, tx, d.req.SubjectReference)
	if err != nil {
		return err
	}
	if record.taxReturn.Revision != d.req.SubjectRevision {
		return requestChanged()
	}
	view, err := buildRequestView(d.req, nil)
	if err != nil {
		return err
	}
	v, err := loadReturnVersion(ctx, tx, s.pack, d.req.SubjectReference, view.Version, false)
	if err != nil {
		return err
	}
	if v.Revision != view.VersionRevision || v.State != ReturnStateAwaitingApproval {
		return requestChanged()
	}
	if d.req.State == RequestStateSentBack {
		_, err := createVersionDraft(ctx, tx, s.pack.Currency, record, v, d.actor, reason)
		return err
	}
	reviewed := amendmentReviewVersionRecord{returnRef: v.Return, versionNo: v.Version, revision: v.Revision, kind: v.Kind}
	if _, err := transitionAmendmentReviewVersion(ctx, tx, amendmentVersionTransition{
		record: reviewed, fromState: ReturnStateAwaitingApproval, toState: ReturnStateRejected,
		cause: ActionReturnVersionRejected, actor: d.actor.ID.String(), at: d.now,
	}); err != nil {
		return err
	}
	if record.taxReturn.StandingVersion == 0 && record.obligation.State == obligationStateFiled {
		if err := s.restoreFilingClock(ctx, tx, d, ActionReturnVersionRejected); err != nil {
			return err
		}
	}
	if err := publishVersionRejection(ctx, tx, d, reviewed, reason); err != nil {
		return err
	}
	return s.releaseAfterAmendmentRejection(ctx, tx, d)
}

// The shared notice template renders the reason. Keep the structured issues
// alongside it for receivers that render their own layout.
func rejectionNoticeReason(reason string, issues []AssessmentIssue) string {
	var text strings.Builder
	text.WriteString(reason)
	for _, issue := range issues {
		fmt.Fprintf(&text, "\n%s: %s", issue.Pointer, issue.Reason)
	}
	return text.String()
}

// A corrected draft goes through ordinary submission validation first. Retire
// its failed predecessor and the request atomically with storing the new version.
// The original content and the failed assessment remain available for replay.
func replaceSentBackCapture(ctx context.Context, tx pgx.Tx, record returnSubmissionRecord, actor auth.Principal, cmd returnSubmissionCommand) (bool, error) {
	if !isAmendmentDraft(record) {
		return false, nil
	}
	// Editing the draft advances the return revision. Check the immutable
	// version's revision and the review state instead of the pre-edit revision.
	req := Request{State: RequestStateSentBack}
	var versionRevision int
	err := tx.QueryRow(ctx, `SELECT reference, revision, (payload->>'version_revision')::integer
  FROM request WHERE subject_reference=$1 AND subject_kind=$2 AND kind=$3 AND state=$4
  AND (payload->>'version')::integer=$5 FOR UPDATE`,
		cmd.ref, RequestSubjectReturn, RequestKindRejectionReview, req.State, record.draft.BasedOnVersion).
		Scan(&req.Reference, &req.Revision, &versionRevision)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("lock sent-back review: %w", err)
	}
	transition := amendmentVersionTransition{
		record:    amendmentReviewVersionRecord{returnRef: cmd.ref, versionNo: record.draft.BasedOnVersion, revision: versionRevision},
		fromState: ReturnStateAwaitingApproval, toState: ReturnStateSubmitted,
		cause: "capture_corrected", actor: actor.ID.String(), at: cmd.now,
	}
	revision, err := transitionAmendmentReviewVersion(ctx, tx, transition)
	if err != nil {
		return false, err
	}
	transition.record.revision = revision
	transition.fromState, transition.toState = ReturnStateSubmitted, ReturnStateReplaced
	if _, err := transitionAmendmentReviewVersion(ctx, tx, transition); err != nil {
		return false, err
	}
	return true, moveRequestState(ctx, tx, &req, RequestStateWithdrawn, transition.cause, actor, cmd.now)
}
