package accounting

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	handoffRequestedType = "io.civiclevy.filing." + handoffMessage
	handoffDestination   = "accounting"
)

// handoffRefusalErrors are the replay and reversal failures the receiver
// answers with a business refusal instead of retrying delivery.
var handoffRefusalErrors = []error{
	ErrBusinessReferenceConflict,
	errReversalTargetNotPosted,
	errReversalAlreadyApplied,
}

// HandoffRefusalReasons returns every refusal reason the real handoff receiver
// answers a handoff with, sorted by name.
func HandoffRefusalReasons() []string {
	reasons := []string{
		handoffRefusalAmountScaleInvalid,
		handoffRefusalHandoffReference,
		handoffRefusalPeriodInvalid,
		handoffRefusalTaxTypeUnknown,
		ErrCurrencyNotLedgerCurrency.Error(),
	}
	for _, err := range handoffRefusalErrors {
		reasons = append(reasons, err.Error())
	}
	slices.Sort(reasons)
	return reasons
}

// HandoffReceiver commits Filing's instruction and its reply together.
type HandoffReceiver struct {
	Store   *Store
	Intake  HandoffIntake
	Service *Service
	// RequireImport gates the live Accounting destination during cutover.
	RequireImport bool
}

// SendEvent returns delivery errors to the dispatcher. A business refusal is
// a successful delivery once both its evidence and reply have committed.
func (r HandoffReceiver) SendEvent(ctx context.Context, destination string, event delivery.Event) error {
	if event.Source != handoffSource {
		return ErrSourceNotAuthorised
	}
	if destination != handoffDestination || event.Type != handoffRequestedType {
		return domain.ErrMalformedPayload
	}
	return r.Store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := checkImport(ctx, tx, r.RequireImport); err != nil {
			return err
		}
		replied, err := handoffAlreadyAnswered(ctx, tx, event.ID)
		if err != nil || replied {
			return err
		}
		result, err := r.Intake.Apply(ctx, tx, event.Data, r.post)
		for _, reason := range handoffRefusalErrors {
			if errors.Is(err, reason) {
				result.Refusal = reason.Error()
				err = result.recordRefusal(ctx, tx, r.Intake.Clock.Now())
				break
			}
		}
		if err != nil {
			return err
		}
		return result.publishReply(ctx, tx, event.ID, r.Intake.Clock.Now().UTC())
	})
}

const handoffReplyPrefix = "handoff-reply:request:"

// Serialize copies of the same envelope before intake. Even a refusal must
// remain final for this delivery if configuration changes before replay.
// An explicit Filing retry has its own event ID.
func handoffAlreadyAnswered(ctx context.Context, tx pgx.Tx, requestID string) (bool, error) {
	if requestID == "" {
		return false, nil
	}
	id := handoffReplyPrefix + requestID
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, id); err != nil {
		return false, err
	}
	var replied bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM outbox WHERE event_id=$1)`, id).Scan(&replied)
	return replied, err
}

// A conflicting entry can be discovered after opening an account or a
// liability. Keep the instruction lock, but undo these writes before refusing.
func (r HandoffReceiver) post(ctx context.Context, tx pgx.Tx, request LiabilityHandoffRequested) (int64, error) {
	var id int64
	err := pgx.BeginFunc(ctx, tx, func(savepoint pgx.Tx) error {
		var err error
		id, err = r.Service.PostAssessment(ctx, savepoint, request)
		return err
	})
	return id, err
}

func (r HandoffResult) publishReply(ctx context.Context, tx pgx.Tx, requestID string, at time.Time) error {
	ref := r.Request.HandoffReference
	if r.Refusal != "" {
		refusal, err := BuildLiabilityHandoffRefused(ref, r.Refusal)
		if err != nil {
			return err
		}
		return appendHandoffReply(ctx, tx, requestID, ref, "liability_handoff_refused", at, refusal)
	}
	var journal string
	if err := tx.QueryRow(ctx, `SELECT journal_reference FROM ledger_journal WHERE id=$1`, r.JournalID).Scan(&journal); err != nil {
		return err
	}
	refs := make([]string, len(r.Request.Entries))
	for i, e := range r.Request.Entries {
		refs[i] = e.BusinessReference
	}
	ack, err := BuildLiabilityHandoffAcknowledged(ref, refs, journal, r.AppliedAt)
	if err != nil {
		return err
	}
	return appendHandoffReply(ctx, tx, requestID, ref, "liability_handoff_acknowledged", at, ack)
}

func appendHandoffReply[T any](ctx context.Context, tx pgx.Tx, requestID, ref, action string, at time.Time, payload T) error {
	var sequence int
	if err := tx.QueryRow(ctx, `SELECT nextval('outbox_sequence_seq')`).Scan(&sequence); err != nil {
		return err
	}
	id := handoffReplyPrefix + requestID
	if requestID == "" {
		id = fmt.Sprintf("handoff-reply:%d", sequence)
	}
	event := accountingEvent[T]{
		SpecVersion: cloudEventsVersion, ID: id,
		Source: accountingSource, Type: "io.civiclevy.accounting." + action,
		Subject: ref, Revision: 1, Sequence: sequence, Time: at, Data: payload,
	}
	var batch pgx.Batch
	event.enqueue(&batch)
	return tx.SendBatch(ctx, &batch).Close()
}
