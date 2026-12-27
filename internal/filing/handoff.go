package filing

import (
	"context"
	"crypto/rand"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Return state and handoff state introduced by the liability handoff.
const (
	// ReturnStateHandedOver is the processing state of an assessed version
	// whose liability handoff is requested from Accounting.
	ReturnStateHandedOver = "handed_over"
	// HandoffStateRequested is the initial state of a liability handoff.
	HandoffStateRequested = "requested"

	handoffReferencePrefix       = "handoff-"
	returnStandingCauseFirst     = "first"
	returnStandingCauseSupersede = "supersede"
	returnStandingCauseCancel    = "cancel"
	returnVersionCauseHandedOver = "handed_over"
)

// newHandoffReference builds the stable identity of one liability handoff.
func newHandoffReference() string {
	return handoffReferencePrefix + strings.ToLower(rand.Text())
}

func handoffRequestEventID(ref string, attempts int) string {
	id := "liability-handoff-requested:" + ref
	if attempts > 0 {
		id += fmt.Sprintf(":retry:%d", attempts)
	}
	return id
}

// handoffAssessedVersion writes the handoff for an assessed version in the
// assessment transaction. The first standing version posts alone; a version
// assessed while another stands reverses the standing posting and posts the
// new one in the same handoff.
func (a *AssessmentService) handoffAssessedVersion(ctx context.Context, tx pgx.Tx,
	record assessmentVersionRecord, input assessmentInput,
) error {
	if record.standingVersion != 0 {
		if record.standingKind == ReturnKindDeemed && record.kind != ReturnKindDeemed {
			return a.handoffDeemedReplacement(ctx, tx, record, input)
		}
		return a.handoffSupersede(ctx, tx, record, input)
	}
	handoffRef := newHandoffReference()
	businessRef, err := BusinessReference(record.returnRef, record.versionNo,
		HandoffEntryPost, 1)
	if err != nil {
		return fmt.Errorf("build handoff business reference for %s/v%d: %w",
			record.returnRef, record.versionNo, err)
	}
	if err := insertLiabilityHandoff(ctx, tx, handoffRef, record,
		HandoffCauseFirstPosting, input.now, input.refundHold); err != nil {
		return err
	}
	if err := insertLiabilityHandoffEntry(ctx, tx, liabilityHandoffEntryInsert{
		handoff: handoffRef, sequence: 1, kind: HandoffEntryPost,
		businessRef: businessRef, versionNo: record.versionNo,
		amount: input.assessedMinor, currency: input.view.Currency,
	}); err != nil {
		return err
	}
	if err := appendReturnStanding(ctx, tx, record, handoffRef,
		returnStandingCauseFirst); err != nil {
		return err
	}
	if err := moveReturnStandingVersion(ctx, tx, record, 0, input.now); err != nil {
		return err
	}
	if err := moveVersionToHandedOver(ctx, tx, record, input.now); err != nil {
		return err
	}
	entries := []HandoffEntryInput{{
		Kind:      HandoffEntryPost,
		VersionNo: record.versionNo,
		Sequence:  1,
		Amount:    input.view.AssessedTaxDue,
		Currency:  input.view.Currency,
	}}
	if err := publishLiabilityHandoffRequested(ctx, tx, handoffRef, record, input,
		HandoffCauseFirstPosting, entries); err != nil {
		return err
	}
	return publishRefundClaimFlaggedIfNeeded(ctx, tx, record, input)
}

func insertLiabilityHandoff(ctx context.Context, tx pgx.Tx, handoffRef string,
	record assessmentVersionRecord, cause string, requestedAt time.Time,
	refundHold bool,
) error {
	if _, err := tx.Exec(ctx,
		`INSERT INTO liability_handoff
		 (reference, "return", registration_reference, cause, state, revision,
		  requested_at, refund_verify_hold)
		 VALUES ($1, $2, $3, $4, $5, 1, $6, $7)`,
		handoffRef, record.returnRef, record.registrationReference,
		cause, HandoffStateRequested, requestedAt.UTC(), refundHold); err != nil {
		return fmt.Errorf("insert liability handoff %s for %s: %w",
			handoffRef, record.returnRef, err)
	}
	return nil
}

type liabilityHandoffEntryInsert struct {
	handoff     string
	sequence    int
	kind        string
	businessRef string
	versionNo   int
	amount      int64
	currency    string
	reverses    string
}

func insertLiabilityHandoffEntry(ctx context.Context, tx pgx.Tx,
	entry liabilityHandoffEntryInsert,
) error {
	if _, err := tx.Exec(ctx,
		`INSERT INTO liability_handoff_entry
		 (handoff, sequence, kind, business_reference, version_no, amount, currency, reverses)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		entry.handoff, entry.sequence, entry.kind, entry.businessRef,
		entry.versionNo, entry.amount, entry.currency, entry.reverses); err != nil {
		return fmt.Errorf("insert liability handoff entry %s for %s: %w",
			entry.businessRef, entry.handoff, err)
	}
	return nil
}

func appendReturnStanding(ctx context.Context, tx pgx.Tx,
	record assessmentVersionRecord, handoffRef, cause string,
) error {
	return appendReturnStandingVersion(ctx, tx, record.returnRef, record.versionNo,
		handoffRef, cause)
}

func appendReturnStandingVersion(ctx context.Context, tx pgx.Tx,
	returnRef string, versionNo int, handoffRef, cause string,
) error {
	sequence, err := nextReturnStandingSequence(ctx, tx, returnRef)
	if err != nil {
		return err
	}
	var storedVersion any
	if versionNo > 0 {
		storedVersion = versionNo
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO return_standing
		 ("return", sequence, version_no, cause, handoff)
		 VALUES ($1, $2, $3, $4, $5)`,
		returnRef, sequence, storedVersion, cause, handoffRef); err != nil {
		return fmt.Errorf("insert return standing %s/%d: %w",
			returnRef, sequence, err)
	}
	return nil
}

func nextReturnStandingSequence(ctx context.Context, tx pgx.Tx, returnRef string) (int, error) {
	var sequence int
	if err := tx.QueryRow(ctx,
		`SELECT COALESCE(MAX(sequence), 0) + 1 FROM return_standing WHERE "return" = $1`,
		returnRef).Scan(&sequence); err != nil {
		return 0, fmt.Errorf("next return standing sequence for %s: %w", returnRef, err)
	}
	return sequence, nil
}

func moveReturnStandingVersion(ctx context.Context, tx pgx.Tx,
	record assessmentVersionRecord, expectedVersion int, now time.Time,
) error {
	if err := moveReturnStandingPointer(ctx, tx, record.returnRef, record.versionNo,
		expectedVersion); err != nil {
		return err
	}
	return clearReviewFlagsOnNewVersion(ctx, tx, record, now)
}

func moveReturnStandingPointer(ctx context.Context, tx pgx.Tx,
	returnRef string, standingVersion, expectedVersion int,
) error {
	tag, err := tx.Exec(ctx,
		`UPDATE tax_return
		 SET standing_version = $2, revision = revision + 1
		 WHERE reference = $1 AND standing_version = $3`,
		returnRef, standingVersion, expectedVersion)
	if err != nil {
		return fmt.Errorf("set standing version for return %s: %w", returnRef, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("set standing version for return %s: standing pointer changed concurrently",
			returnRef)
	}
	return nil
}

func moveVersionToHandedOver(ctx context.Context, tx pgx.Tx,
	record assessmentVersionRecord, now time.Time,
) error {
	tag, err := tx.Exec(ctx,
		`UPDATE return_version SET state = $3, revision = revision + 1
		 WHERE "return" = $1 AND version_no = $2 AND state = $4`,
		record.returnRef, record.versionNo, ReturnStateHandedOver, ReturnStateAssessed)
	if err != nil {
		return fmt.Errorf("hand over return version %s/v%d: %w",
			record.returnRef, record.versionNo, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("hand over return version %s/v%d: state changed concurrently",
			record.returnRef, record.versionNo)
	}
	var sequence int
	if err := tx.QueryRow(ctx,
		`SELECT COALESCE(MAX(sequence), 0) + 1 FROM return_version_history
		 WHERE "return" = $1 AND version_no = $2`,
		record.returnRef, record.versionNo).Scan(&sequence); err != nil {
		return fmt.Errorf("next handoff history sequence for %s/v%d: %w",
			record.returnRef, record.versionNo, err)
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO return_version_history
		 ("return", version_no, sequence, from_state, to_state, cause, actor, recorded_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		record.returnRef, record.versionNo, sequence,
		ReturnStateAssessed, ReturnStateHandedOver, returnVersionCauseHandedOver,
		assessmentActor, now); err != nil {
		return fmt.Errorf("append handoff history for %s/v%d: %w",
			record.returnRef, record.versionNo, err)
	}
	return nil
}

func publishLiabilityHandoffRequested(ctx context.Context, tx pgx.Tx, handoffRef string,
	record assessmentVersionRecord, input assessmentInput, cause string,
	entries []HandoffEntryInput,
) error {
	firstFiledOn := record.firstFiledOn
	if firstFiledOn == "" {
		firstFiledOn = record.filedOn
	}
	payload, err := BuildLiabilityHandoffRequested(HandoffRequestInput{
		HandoffReference:      handoffRef,
		RegistrationReference: record.registrationReference,
		TaxpayerReference:     record.taxpayerReference,
		TaxType:               record.taxType,
		ReturnReference:       record.returnRef,
		ReturnType:            record.returnType,
		PeriodStart:           record.periodStart,
		PeriodEnd:             record.periodEnd,
		Cause:                 cause,
		Entries:               entries,
		DueDate:               record.effectiveDueDate,
		StatutoryDueDate:      record.statutoryDueDate,
		FiledAt:               record.filedAt.UTC(),
		FiledOn:               record.filedOn,
		FirstFiledOn:          firstFiledOn,
		Lateness:              input.view.Lateness,
		RefundVerifyHold:      input.refundHold,
	})
	if err != nil {
		return fmt.Errorf("build liability_handoff_requested for %s: %w",
			record.returnRef, err)
	}
	sequence, err := nextObligationEventSequence(ctx, tx,
		record.registrationReference, record.subjectRevision)
	if err != nil {
		return err
	}
	event, err := NewEvent(
		handoffRequestEventID(handoffRef, 0),
		ActionLiabilityHandoffRequested, record.registrationReference,
		record.subjectRevision, sequence, input.now, payload)
	if err != nil {
		return fmt.Errorf("build liability_handoff_requested event for %s: %w",
			record.returnRef, err)
	}
	if _, err := Append(ctx, tx, event); err != nil {
		return fmt.Errorf("append liability_handoff_requested event for %s: %w",
			record.returnRef, err)
	}
	return nil
}

func publishRefundClaimFlaggedIfNeeded(ctx context.Context, tx pgx.Tx,
	record assessmentVersionRecord, input assessmentInput,
) error {
	if !input.refundHold {
		return nil
	}
	return publishRefundClaimFlagged(ctx, tx, record, input)
}

func publishRefundClaimFlagged(ctx context.Context, tx pgx.Tx,
	record assessmentVersionRecord, input assessmentInput,
) error {
	sequence, err := nextObligationEventSequence(ctx, tx,
		record.registrationReference, record.subjectRevision)
	if err != nil {
		return err
	}
	event, err := NewEvent(
		fmt.Sprintf("refund-claim-flagged:%s:v%d", record.returnRef, record.versionNo),
		ActionRefundClaimFlagged, record.registrationReference,
		record.subjectRevision, sequence, input.now, RefundClaimFlagged{
			SchemaID:      SchemaRefundClaimFlagged,
			SchemaVersion: 1,
			Return:        record.returnRef,
			Version:       record.versionNo,
			Amount:        input.view.AssessedTaxDue,
		})
	if err != nil {
		return fmt.Errorf("build refund_claim_flagged event for %s/v%d: %w",
			record.returnRef, record.versionNo, err)
	}
	if _, err := Append(ctx, tx, event); err != nil {
		return fmt.Errorf("append refund_claim_flagged event for %s/v%d: %w",
			record.returnRef, record.versionNo, err)
	}
	return nil
}
