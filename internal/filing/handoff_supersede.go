package filing

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// ActionReturnVersionSuperseded is the Filing event published when the
// standing pointer moves forward to a newly standing version.
const ActionReturnVersionSuperseded = "return_version_superseded"

// ReturnVersionSupersededPayload is the typed payload of a
// return_version_superseded event.
type ReturnVersionSupersededPayload struct {
	SchemaID      string `json:"schema_id"`
	SchemaVersion int    `json:"schema_version"`
	Return        string `json:"return"`
	OldVersion    int    `json:"old_version"`
	NewVersion    int    `json:"new_version"`
}

// Schema names the version 1 return_version_superseded payload.
func (ReturnVersionSupersededPayload) Schema() domain.PayloadSchema {
	return domain.VersionOne("ReturnVersionSuperseded")
}

type standingHandoffPosting struct {
	businessReference string
	sequence          int
	amount            int64
	currency          string
}

type replacementHandoffPlan struct {
	prior      standingHandoffPosting
	reverseRef string
	postRef    string
	entries    []HandoffEntryInput
}

// handoffSupersede replaces the standing version's posting with the newly
// assessed version in one handoff: reverse the standing posting, then post the
// new version. The standing pointer moves in the same transaction and the old
// version is left untouched.
func (a *AssessmentService) handoffSupersede(ctx context.Context, tx pgx.Tx,
	record assessmentVersionRecord, input assessmentInput,
) error {
	plan, err := a.planReplacementHandoff(ctx, tx, record, input)
	if err != nil {
		return err
	}
	handoffRef := newHandoffReference()
	if err := writeReplacementHandoff(ctx, tx, handoffRef, record, input,
		HandoffCauseSupersede, plan); err != nil {
		return err
	}
	if err := publishLiabilityHandoffRequested(ctx, tx, handoffRef, record, input,
		HandoffCauseSupersede, plan.entries); err != nil {
		return err
	}
	if err := publishReturnVersionSuperseded(ctx, tx, record, input); err != nil {
		return err
	}
	return publishRefundClaimFlaggedIfNeeded(ctx, tx, record, input)
}

func (a *AssessmentService) planReplacementHandoff(ctx context.Context, tx pgx.Tx,
	record assessmentVersionRecord, input assessmentInput,
) (replacementHandoffPlan, error) {
	prior, err := loadOpenPosting(ctx, tx, record.returnRef, record.standingVersion)
	if err != nil {
		return replacementHandoffPlan{}, err
	}
	reverseRef, err := BusinessReference(record.returnRef, record.standingVersion,
		HandoffEntryReverse, prior.sequence)
	if err != nil {
		return replacementHandoffPlan{}, fmt.Errorf("build reverse business reference for %s/v%d: %w",
			record.returnRef, record.standingVersion, err)
	}
	postRef, err := BusinessReference(record.returnRef, record.versionNo,
		HandoffEntryPost, 1)
	if err != nil {
		return replacementHandoffPlan{}, fmt.Errorf("build handoff business reference for %s/v%d: %w",
			record.returnRef, record.versionNo, err)
	}
	if a.pack == nil {
		return replacementHandoffPlan{}, errors.New("filing assessment pack unavailable")
	}
	priorMoney, err := domain.NewMoney(prior.currency, a.pack.FractionalDigits, prior.amount)
	if err != nil {
		return replacementHandoffPlan{}, fmt.Errorf("format standing posting amount for %s/v%d: %w",
			record.returnRef, record.standingVersion, err)
	}
	return replacementHandoffPlan{
		prior:      prior,
		reverseRef: reverseRef,
		postRef:    postRef,
		entries: []HandoffEntryInput{
			{
				Kind:      HandoffEntryReverse,
				VersionNo: record.standingVersion,
				Sequence:  prior.sequence,
				Amount:    priorMoney.String(),
				Currency:  prior.currency,
				Reverses:  prior.businessReference,
			},
			{
				Kind:      HandoffEntryPost,
				VersionNo: record.versionNo,
				Sequence:  1,
				Amount:    input.view.AssessedTaxDue,
				Currency:  input.view.Currency,
			},
		},
	}, nil
}

func writeReplacementHandoff(ctx context.Context, tx pgx.Tx, handoffRef string,
	record assessmentVersionRecord, input assessmentInput, cause string,
	plan replacementHandoffPlan,
) error {
	if err := insertLiabilityHandoff(ctx, tx, handoffRef, record,
		cause, input.now, input.refundHold); err != nil {
		return err
	}
	if err := insertLiabilityHandoffEntry(ctx, tx, liabilityHandoffEntryInsert{
		handoff: handoffRef, sequence: 1, kind: HandoffEntryReverse,
		businessRef: plan.reverseRef, versionNo: record.standingVersion,
		amount: plan.prior.amount, currency: plan.prior.currency,
		reverses: plan.prior.businessReference,
	}); err != nil {
		return err
	}
	if err := insertLiabilityHandoffEntry(ctx, tx, liabilityHandoffEntryInsert{
		handoff: handoffRef, sequence: 2, kind: HandoffEntryPost,
		businessRef: plan.postRef, versionNo: record.versionNo,
		amount: input.assessedMinor, currency: input.view.Currency,
	}); err != nil {
		return err
	}
	if err := appendReturnStanding(ctx, tx, record, handoffRef,
		returnStandingCauseSupersede); err != nil {
		return err
	}
	if err := moveReturnStandingVersion(ctx, tx, record, record.standingVersion, input.now); err != nil {
		return err
	}
	return moveVersionToHandedOver(ctx, tx, record, input.now)
}

func loadOpenPosting(ctx context.Context, tx pgx.Tx,
	returnRef string, versionNo int,
) (standingHandoffPosting, error) {
	var posting standingHandoffPosting
	err := tx.QueryRow(ctx,
		`SELECT e.business_reference, e.amount, e.currency
		 FROM liability_handoff_entry e
		 JOIN liability_handoff h ON h.reference = e.handoff
		 WHERE h."return" = $1 AND e.kind = $2 AND e.version_no = $3
		   AND NOT EXISTS (
		       SELECT 1 FROM liability_handoff_entry r
		       WHERE r.kind = $4 AND r.reverses = e.business_reference)
		 ORDER BY split_part(e.business_reference, '/', 4)::bigint DESC
		 LIMIT 1`,
		returnRef, HandoffEntryPost, versionNo, HandoffEntryReverse).
		Scan(&posting.businessReference, &posting.amount, &posting.currency)
	if errors.Is(err, pgx.ErrNoRows) {
		return standingHandoffPosting{}, fmt.Errorf(
			"standing version %s/v%d has no posting entry", returnRef, versionNo)
	}
	if err != nil {
		return standingHandoffPosting{}, fmt.Errorf(
			"load standing posting for %s/v%d: %w", returnRef, versionNo, err)
	}
	parts, err := ParseBusinessReference(posting.businessReference)
	if err != nil {
		return standingHandoffPosting{}, fmt.Errorf(
			"parse standing posting %q for %s: %w",
			posting.businessReference, returnRef, err)
	}
	if parts.ReturnReference != returnRef || parts.VersionNo != versionNo ||
		parts.Kind != HandoffEntryPost {
		return standingHandoffPosting{}, fmt.Errorf(
			"standing posting %q for %s does not match version %d",
			posting.businessReference, returnRef, versionNo)
	}
	posting.sequence = parts.Sequence
	return posting, nil
}

func publishReturnVersionSuperseded(ctx context.Context, tx pgx.Tx,
	record assessmentVersionRecord, input assessmentInput,
) error {
	sequence, err := nextObligationEventSequence(ctx, tx,
		record.registrationReference, record.subjectRevision)
	if err != nil {
		return err
	}
	event, err := NewEvent(
		fmt.Sprintf("return-version-superseded:%s:v%d", record.returnRef, record.versionNo),
		ActionReturnVersionSuperseded, record.registrationReference,
		record.subjectRevision, sequence, input.now,
		ReturnVersionSupersededPayload{
			SchemaID:      "ReturnVersionSuperseded",
			SchemaVersion: LiabilityHandoffSchemaVersion,
			Return:        record.returnRef,
			OldVersion:    record.standingVersion,
			NewVersion:    record.versionNo,
		})
	if err != nil {
		return fmt.Errorf("build return_version_superseded event for %s: %w",
			record.returnRef, err)
	}
	if _, err := Append(ctx, tx, event); err != nil {
		return fmt.Errorf("append return_version_superseded event for %s: %w",
			record.returnRef, err)
	}
	return nil
}
