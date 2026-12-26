package filing

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	// ActionDeemedAssessmentReplaced is the Filing event published when an
	// actual return replaces a posted deemed assessment.
	ActionDeemedAssessmentReplaced = "deemed_assessment_replaced"
	// SchemaDeemedAssessmentReplaced names the replaced payload.
	SchemaDeemedAssessmentReplaced = "DeemedAssessmentReplaced"
)

// DeemedAssessmentReplacedPayload is the typed payload of a
// deemed_assessment_replaced event.
type DeemedAssessmentReplacedPayload struct {
	Obligation    string `json:"obligation"`
	DeemedVersion int    `json:"deemed_version"`
	ActualVersion int    `json:"actual_version"`
}

// Schema names the version 1 deemed_assessment_replaced payload.
func (DeemedAssessmentReplacedPayload) Schema() domain.PayloadSchema {
	return domain.VersionOne(SchemaDeemedAssessmentReplaced)
}

// handoffDeemedReplacement replaces a standing deemed posting with the actual
// return in one handoff: reverse the deemed entry, then post the actual one.
func (a *AssessmentService) handoffDeemedReplacement(ctx context.Context, tx pgx.Tx,
	record assessmentVersionRecord, input assessmentInput,
) error {
	plan, err := a.planReplacementHandoff(ctx, tx, record, input)
	if err != nil {
		return err
	}
	handoffRef := newHandoffReference()
	if err := writeReplacementHandoff(ctx, tx, handoffRef, record, input,
		HandoffCauseDeemedReplacement, plan); err != nil {
		return err
	}
	if err := ensureObligationFiledOnReplacement(ctx, tx, record, input.now); err != nil {
		return err
	}
	if err := publishLiabilityHandoffRequested(ctx, tx, handoffRef, record, input,
		HandoffCauseDeemedReplacement, plan.entries); err != nil {
		return err
	}
	if err := publishDeemedAssessmentReplaced(ctx, tx, record, input.now); err != nil {
		return err
	}
	return publishRefundClaimFlaggedIfNeeded(ctx, tx, record, input)
}

func ensureObligationFiledOnReplacement(ctx context.Context, tx pgx.Tx,
	record assessmentVersionRecord, now time.Time,
) error {
	var state string
	var revision int
	err := tx.QueryRow(ctx,
		`SELECT state, revision FROM obligation WHERE reference = $1 FOR UPDATE`,
		record.obligationRef).Scan(&state, &revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("obligation %s for deemed replacement is missing",
			record.obligationRef)
	}
	if err != nil {
		return fmt.Errorf("lock obligation %s for deemed replacement: %w",
			record.obligationRef, err)
	}
	if state == obligationStateFiled {
		return nil
	}
	tag, err := tx.Exec(ctx,
		`UPDATE obligation
		 SET state = $2, filed_return = $3,
		     first_filed_on = CASE WHEN first_filed_on = '' THEN $4 ELSE first_filed_on END,
		     revision = revision + 1
		 WHERE reference = $1 AND state = $5 AND revision = $6`,
		record.obligationRef, obligationStateFiled, record.returnRef,
		record.filedOn, state, revision)
	if err != nil {
		return fmt.Errorf("file obligation %s on deemed replacement: %w",
			record.obligationRef, err)
	}
	if tag.RowsAffected() != 1 {
		return domain.NewConflict(domain.ReasonInvalidState, returnVersionPointerObl,
			"the obligation changed while the deemed assessment was being replaced")
	}
	sequence, err := nextObligationHistorySequence(ctx, tx, record.obligationRef)
	if err != nil {
		return err
	}
	actor := record.submittedBy
	if actor == "" {
		actor = assessmentActor
	}
	return appendObligationHistoryRow(ctx, tx, obligationHistoryRow{
		reference: record.obligationRef, sequence: sequence,
		fromState: state, toState: obligationStateFiled,
		cause: obligationCauseFiled, sourceEvent: record.returnRef,
		actor: actor, now: now,
	})
}

func publishDeemedAssessmentReplaced(ctx context.Context, tx pgx.Tx,
	record assessmentVersionRecord, now time.Time,
) error {
	sequence, err := nextObligationEventSequence(ctx, tx,
		record.registrationReference, record.subjectRevision)
	if err != nil {
		return err
	}
	event, err := NewEvent(
		fmt.Sprintf("deemed-assessment-replaced:%s:v%d", record.returnRef, record.versionNo),
		ActionDeemedAssessmentReplaced, record.registrationReference,
		record.subjectRevision, sequence, now,
		DeemedAssessmentReplacedPayload{
			Obligation:    record.obligationRef,
			DeemedVersion: record.standingVersion,
			ActualVersion: record.versionNo,
		})
	if err != nil {
		return fmt.Errorf("build deemed_assessment_replaced event for %s: %w",
			record.returnRef, err)
	}
	if _, err := Append(ctx, tx, event); err != nil {
		return fmt.Errorf("append deemed_assessment_replaced event for %s: %w",
			record.returnRef, err)
	}
	return nil
}
