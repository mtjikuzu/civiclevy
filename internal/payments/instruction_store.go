package payments

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	instructionTable   = "payments.instruction"
	instructionColumns = `id, source, message, reference, content_sha256, state, sent_at,
		answered_at, refused_at, COALESCE(reason, ''), alerted_at, COALESCE(alert_run_id, 0),
		parked, revision`
	instructionLockSQL = `SELECT pg_advisory_xact_lock(hashtextextended(
		'payments.instruction:' || $1 || ':' || $2 || ':' || $3, 0))`
)

type rowScanner interface {
	Scan(dest ...any) error
}

func scanInstruction(scanner rowScanner) (instructionRecord, error) {
	var record instructionRecord
	var parked []byte
	err := scanner.Scan(&record.ID, &record.Source, &record.Message, &record.Reference,
		&record.ContentSHA256, &record.State, &record.SentAt, &record.AnsweredAt,
		&record.RefusedAt, &record.Reason, &record.AlertedAt, &record.AlertRunID,
		&parked, &record.Revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return instructionRecord{}, domain.ErrNotFound
	}
	if err != nil {
		return instructionRecord{}, err
	}
	record.Parked = parked
	return record, nil
}

func lockInstructionKey(ctx context.Context, tx pgx.Tx, source, message, reference string) error {
	_, err := tx.Exec(ctx, instructionLockSQL, source, message, reference)
	return err
}

func lockInstruction(ctx context.Context, tx pgx.Tx, source, message, reference string) (instructionRecord, bool, error) {
	record, err := scanInstruction(tx.QueryRow(ctx, `SELECT `+instructionColumns+` FROM `+instructionTable+`
		WHERE source = $1 AND message = $2 AND reference = $3 FOR UPDATE`,
		source, message, reference))
	if errors.Is(err, domain.ErrNotFound) {
		return instructionRecord{}, false, nil
	}
	if err != nil {
		return instructionRecord{}, false, err
	}
	return record, true, nil
}

func lockAnsweredInstruction(ctx context.Context, tx pgx.Tx, answer InstructionAnswer) (instructionRecord, bool, error) {
	if answer.Message == paymentcontract.RefundInterestAction {
		return lockInterestInstruction(ctx, tx, answer)
	}
	key := answer.Reference
	var err error
	switch answer.Message {
	case reservationRequested, reservationReduced:
		answer.Message, key, err = refundReservationKey(ctx, tx, answer)
	case instructionRefundApproved:
		key, err = approvalInstructionKey(ctx, tx, answer.Reference, answer.EventID)
	}
	if err != nil {
		return instructionRecord{}, false, err
	}
	return lockInstruction(ctx, tx, answer.Source, answer.Message, key)
}

// A refund interest instruction is keyed by claim and notice day, while the
// ledger answer names only the claim. Prefer the original instruction key
// echoed in the reply event id and fall back to the latest open notice.
func lockInterestInstruction(ctx context.Context, tx pgx.Tx, answer InstructionAnswer) (instructionRecord, bool, error) {
	key := answer.InstructionReference
	if key == "" {
		err := tx.QueryRow(ctx, `SELECT reference FROM `+instructionTable+`
			WHERE source=$1 AND message=$2 AND state=$3
			  AND (reference = $4 OR reference LIKE $4 || ':%')
			ORDER BY id DESC LIMIT 1 FOR UPDATE`,
			answer.Source, answer.Message, InstructionStateSent, answer.Reference).Scan(&key)
		if errors.Is(err, pgx.ErrNoRows) {
			return instructionRecord{}, false, nil
		}
		if err != nil {
			return instructionRecord{}, false, err
		}
	}
	return lockInstruction(ctx, tx, answer.Source, answer.Message, key)
}

func insertInstruction(ctx context.Context, tx pgx.Tx, prepared preparedMessage,
	parked json.RawMessage, at time.Time,
) (instructionRecord, error) {
	var parkedValue any
	if len(parked) > 0 {
		parkedValue = []byte(parked)
	}
	record, err := scanInstruction(tx.QueryRow(ctx, `INSERT INTO `+instructionTable+`
		(source, message, reference, content_sha256, state, sent_at, parked, revision)
		VALUES ($1, $2, $3, $4, $5, $6, $7, 1)
		RETURNING `+instructionColumns,
		Source, prepared.message, prepared.reference, prepared.contentSHA256,
		InstructionStateSent, at, parkedValue))
	if err != nil {
		return instructionRecord{}, fmt.Errorf("insert Payments instruction: %w", err)
	}
	return record, nil
}

func appendInstructionEvent(ctx context.Context, tx pgx.Tx, at time.Time, prepared preparedMessage) error {
	return appendPaymentEvent(ctx, tx, Event{
		ID: prepared.eventID, Type: paymentcontractType(prepared.message),
		Subject: prepared.subject, Time: at.UTC(), Data: prepared.data,
	}, 0)
}

func appendPaymentEvent(ctx context.Context, tx pgx.Tx, event Event, revision int) error {
	event.SpecVersion = "1.0"
	event.Source = Source
	if err := tx.QueryRow(ctx, `SELECT nextval('payments.outbox_sequence_seq')`).Scan(&event.Sequence); err != nil {
		return fmt.Errorf("next Payments outbox sequence: %w", err)
	}
	envelope, err := json.Marshal(event)
	if err != nil {
		return fmt.Errorf("encode Payments envelope: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO payments.outbox
		(event_id, specversion, event_type, source, subject, revision, sequence,
		 event_time, data, envelope)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
		event.ID, event.SpecVersion, event.Type, event.Source, event.Subject,
		revision, event.Sequence, event.Time, []byte(event.Data), envelope); err != nil {
		return fmt.Errorf("append Payments event: %w", err)
	}
	return nil
}

func paymentcontractType(message string) string {
	return paymentcontract.TypePrefix + message
}

type instructionHistory struct {
	Record        instructionRecord
	Before        *instructionRecord
	Action        string
	PreviousState string
	NextState     string
	ChangedFields []string
	Reason        string
	Correlation   string
	JobRun        string
	Actor         domain.PrincipalID
	Channel       string
}

func writeInstructionHistory(ctx context.Context, tx pgx.Tx, at time.Time, change instructionHistory) error {
	previousRevision := 0
	var before any
	if change.Before != nil {
		previousRevision = change.Before.Revision
		before = *change.Before
	}
	record := audit.HistoryRecord{
		Target:               instructionTarget(change.Record.Message, change.Record.Reference),
		TargetKind:           instructionTargetKind,
		TargetRevision:       change.Record.Revision,
		PreviousRevision:     previousRevision,
		Action:               change.Action,
		Actor:                change.Actor,
		Channel:              change.Channel,
		PreviousState:        change.PreviousState,
		NextState:            change.NextState,
		ChangedFields:        change.ChangedFields,
		Reason:               change.Reason,
		CorrelationReference: change.Correlation,
	}
	if record.Actor == "" {
		if _, ok := auth.PrincipalFrom(ctx); !ok {
			record.Actor = domain.PrincipalID(Source)
		}
	}
	if record.Channel == "" {
		if _, ok := auth.PrincipalFrom(ctx); !ok {
			record.Channel = audit.ChannelService
		}
	}
	return WriteHistory(ctx, tx, audit.NewWriter(clock.NewFixedClock(at)), HistoryChange{
		Record: record, Before: before, After: change.Record, JobRun: change.JobRun,
	})
}

func encodeParkedInstruction(parked *ParkedInstruction) (json.RawMessage, error) {
	if parked == nil {
		return nil, nil
	}
	prepared, err := prepareParkedMessage(*parked)
	if err != nil {
		return nil, err
	}
	return json.Marshal(prepared)
}

// AppendInstruction appends one instruction message to the Payments outbox and
// writes its instruction row and history in tx. It neither starts nor commits
// the transaction, so the message and row survive only when the caller commits.
func AppendInstruction(ctx context.Context, tx pgx.Tx, at time.Time, request InstructionRequest) (Instruction, error) {
	if tx == nil {
		return Instruction{}, errors.New("payments instruction requires a transaction")
	}
	prepared, err := prepareInstructionMessage(request.Message, request.Reference, request.Payload)
	if err != nil {
		return Instruction{}, err
	}
	if err := parkWaitingRefund(ctx, tx, &request); err != nil {
		return Instruction{}, err
	}
	parked, err := encodeParkedInstruction(request.Parked)
	if err != nil {
		return Instruction{}, err
	}
	if err := lockInstructionKey(ctx, tx, Source, prepared.message, prepared.reference); err != nil {
		return Instruction{}, err
	}
	existing, found, err := lockInstruction(ctx, tx, Source, prepared.message, prepared.reference)
	if err != nil {
		return Instruction{}, err
	}
	if found {
		if existing.ContentSHA256 != prepared.contentSHA256 {
			return Instruction{}, domain.NewConflict(domain.ReasonConflict, "/reference",
				"Instruction reference already used with different content.")
		}
		return existing.view(), nil
	}
	record, err := insertInstruction(ctx, tx, prepared, parked, at.UTC())
	if err != nil {
		return Instruction{}, err
	}
	if err := appendInstructionEvent(ctx, tx, at.UTC(), prepared); err != nil {
		return Instruction{}, err
	}
	if err := writeInstructionHistory(ctx, tx, at.UTC(), instructionHistory{
		Record: record, Action: instructionSentAction,
		NextState: InstructionStateSent, ChangedFields: []string{instructionStateField},
	}); err != nil {
		return Instruction{}, err
	}
	return record.view(), nil
}

// ParkInstruction attaches a follow-up instruction behind an unanswered named
// instruction. The follow-up is appended only when that parent is answered.
func ParkInstruction(ctx context.Context, tx pgx.Tx, at time.Time, parent InstructionKey, parked ParkedInstruction) error {
	if tx == nil {
		return errors.New("payments instruction requires a transaction")
	}
	if strings.TrimSpace(parent.Message) == "" || strings.TrimSpace(parent.Reference) == "" {
		return fmt.Errorf("%w: parent instruction message and reference are required", domain.ErrMalformedPayload)
	}
	encoded, err := encodeParkedInstruction(&parked)
	if err != nil {
		return err
	}
	if err := lockInstructionKey(ctx, tx, Source, parent.Message, parent.Reference); err != nil {
		return err
	}
	record, found, err := lockInstruction(ctx, tx, Source, parent.Message, parent.Reference)
	if err != nil {
		return err
	}
	if !found {
		return domain.ErrNotFound
	}
	if record.State != InstructionStateSent || len(record.Parked) > 0 {
		return domain.NewConflict(domain.ReasonInvalidState, "/state",
			"Instruction cannot accept a parked message in its current state.")
	}
	updated, err := updateParkedInstruction(ctx, tx, record, encoded)
	if err != nil {
		return err
	}
	return writeInstructionHistory(ctx, tx, at.UTC(), instructionHistory{
		Record: updated, Before: &record, Action: instructionParkedAction,
		PreviousState: record.State, NextState: record.State,
		ChangedFields: []string{"parked"},
	})
}

func updateParkedInstruction(ctx context.Context, tx pgx.Tx, record instructionRecord,
	parked json.RawMessage,
) (instructionRecord, error) {
	updated, err := scanInstruction(tx.QueryRow(ctx, `UPDATE `+instructionTable+`
		SET parked = $3, revision = $4
		WHERE id = $1 AND revision = $2 AND state = $5
		RETURNING `+instructionColumns,
		record.ID, record.Revision, []byte(parked), record.Revision+1, InstructionStateSent))
	if errors.Is(err, domain.ErrNotFound) {
		return instructionRecord{}, domain.ErrConflict
	}
	return updated, err
}

func appendParkedInstruction(ctx context.Context, tx pgx.Tx, at time.Time,
	parent instructionRecord, eventID string,
) error {
	if len(parent.Parked) == 0 {
		return nil
	}
	var parked parkedMessage
	if err := json.Unmarshal(parent.Parked, &parked); err != nil {
		return fmt.Errorf("decode parked Payments instruction: %w", err)
	}
	if strings.TrimSpace(parked.Message) == "" || strings.TrimSpace(parked.Reference) == "" ||
		strings.TrimSpace(parked.Subject) == "" || len(parked.Data) == 0 {
		return fmt.Errorf("%w: parked Payments instruction is incomplete", domain.ErrMalformedPayload)
	}
	prepared := preparedMessage{
		message: parked.Message, reference: parked.Reference, subject: parked.Subject,
		contentSHA256: parked.ContentSHA256, eventID: instructionEventID(parked.Message, parked.Reference),
		data: parked.Data,
	}
	record, err := insertInstruction(ctx, tx, prepared, nil, at)
	if err != nil {
		return err
	}
	if err := appendInstructionEvent(ctx, tx, at, prepared); err != nil {
		return err
	}
	return writeInstructionHistory(ctx, tx, at, instructionHistory{
		Record: record, Action: instructionSentAction, NextState: InstructionStateSent,
		ChangedFields: []string{instructionStateField}, Correlation: eventID,
		Actor: domain.PrincipalID(accountingActor), Channel: audit.ChannelService,
	})
}

func applyInstructionAnswer(ctx context.Context, tx pgx.Tx, record instructionRecord,
	outcome, reason string, at time.Time,
) (instructionRecord, error) {
	if err := transitionInstruction(record.State, outcome); err != nil {
		return instructionRecord{}, err
	}
	if outcome == InstructionStateRefused && strings.TrimSpace(reason) == "" {
		return instructionRecord{}, fmt.Errorf("%w: refusal reason is required", domain.ErrMalformedPayload)
	}
	var answeredAt, refusedAt any
	var reasonValue any
	if outcome == InstructionStateAnswered {
		answeredAt = at
	} else {
		refusedAt = at
		reasonValue = reason
	}
	updated, err := scanInstruction(tx.QueryRow(ctx, `UPDATE `+instructionTable+`
		SET state = $3, answered_at = $4, refused_at = $5, reason = $6, revision = $7
		WHERE id = $1 AND revision = $2 AND state = $8
		RETURNING `+instructionColumns,
		record.ID, record.Revision, outcome, answeredAt, refusedAt, reasonValue,
		record.Revision+1, InstructionStateSent))
	if errors.Is(err, domain.ErrNotFound) {
		return instructionRecord{}, domain.ErrConflict
	}
	return updated, err
}

func readInstructions(ctx context.Context, db store.DBTX, state string) ([]Instruction, error) {
	rows, err := db.Query(ctx, `SELECT `+instructionColumns+` FROM `+instructionTable+`
		WHERE ($1::text = '' OR state = $1) ORDER BY id DESC`, state)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]Instruction, 0)
	for rows.Next() {
		record, err := scanInstruction(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, record.view())
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return items, nil
}

func lockOverdueInstruction(ctx context.Context, tx pgx.Tx, cutoff time.Time,
	afterID int64,
) (instructionRecord, bool, error) {
	record, err := scanInstruction(tx.QueryRow(ctx, `SELECT `+instructionColumns+` FROM `+instructionTable+`
		WHERE state = $1 AND alerted_at IS NULL AND id > $2 AND sent_at <= $3
		ORDER BY id LIMIT 1 FOR UPDATE`,
		InstructionStateSent, afterID, cutoff))
	if errors.Is(err, domain.ErrNotFound) {
		return instructionRecord{}, false, nil
	}
	if err != nil {
		return instructionRecord{}, false, err
	}
	return record, true, nil
}

func markInstructionAlerted(ctx context.Context, tx pgx.Tx, record instructionRecord,
	at time.Time, runID int64,
) (instructionRecord, error) {
	updated, err := scanInstruction(tx.QueryRow(ctx, `UPDATE `+instructionTable+`
		SET alerted_at = $3, alert_run_id = $4, revision = $5
		WHERE id = $1 AND revision = $2 AND state = $6
		RETURNING `+instructionColumns,
		record.ID, record.Revision, at, runID, record.Revision+1, InstructionStateSent))
	if errors.Is(err, domain.ErrNotFound) {
		return instructionRecord{}, domain.ErrConflict
	}
	return updated, err
}
