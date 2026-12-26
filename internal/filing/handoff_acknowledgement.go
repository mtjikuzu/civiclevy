package filing

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Accounting contract constants consumed and published by F1u.
const (
	// AccountingSource is the CloudEvents source of Accounting events Filing
	// consumes.
	AccountingSource = "urn:civiclevy:accounting"
	// EventTypeLiabilityHandoffAcknowledged is Accounting's acknowledgement
	// event type.
	EventTypeLiabilityHandoffAcknowledged = accountingEventPrefix + EventLiabilityHandoffAcknowledged
	// EventTypeLiabilityHandoffRefused is Accounting's refusal event type.
	EventTypeLiabilityHandoffRefused = accountingEventPrefix + EventLiabilityHandoffRefused

	// ActionLiabilityPosted is the Filing event published when Accounting
	// acknowledges a handoff.
	ActionLiabilityPosted = "liability_posted"
	// SchemaLiabilityPosted names the liability_posted payload.
	SchemaLiabilityPosted = "LiabilityPosted"

	// HandoffStateAcknowledged is the state of a handoff Accounting accepted.
	HandoffStateAcknowledged = "acknowledged"
	// ReturnStatePosted is the processing state of a version Accounting
	// acknowledged.
	ReturnStatePosted = "posted"

	returnVersionCausePosted       = "posted"
	accountingAcknowledgementActor = "accounting"
	accountingEventPrefix          = "io.civiclevy.accounting."
)

// LiabilityPostedPayload is the typed payload of a liability_posted event.
type LiabilityPostedPayload struct {
	SchemaID         string `json:"schema_id"`
	SchemaVersion    int    `json:"schema_version"`
	Return           string `json:"return"`
	Version          int    `json:"version"`
	Amount           string `json:"amount"`
	Currency         string `json:"currency"`
	JournalReference string `json:"journal_reference"`
}

// Schema names the version 1 liability_posted payload.
func (LiabilityPostedPayload) Schema() domain.PayloadSchema {
	return domain.VersionOne(SchemaLiabilityPosted)
}

// IsAccountingEventType reports whether eventType is one of the Accounting
// events Filing consumes.
func IsAccountingEventType(eventType string) bool {
	return eventType == EventTypeLiabilityHandoffAcknowledged ||
		eventType == EventTypeLiabilityHandoffRefused
}

func isAccountingDelivery(event Event) bool {
	return event.Source == AccountingSource || strings.HasPrefix(event.Type, accountingEventPrefix)
}

func validateAccountingDelivery(event Event) error {
	if event.Source != AccountingSource {
		return malformed("accounting event source %q is not %q", event.Source, AccountingSource)
	}
	if event.ID == "" {
		return malformed("missing event id")
	}
	if event.Time.IsZero() {
		return malformed("missing event time")
	}
	if !IsAccountingEventType(event.Type) {
		return malformed("unsupported event type %q", event.Type)
	}
	switch event.Type {
	case EventTypeLiabilityHandoffAcknowledged:
		_, err := ReadLiabilityHandoffAcknowledged(event.Data)
		return err
	case EventTypeLiabilityHandoffRefused:
		_, err := ReadLiabilityHandoffRefused(event.Data)
		return err
	default:
		return malformed("unsupported event type %q", event.Type)
	}
}

// HandoffAcknowledgements applies Accounting's handoff acknowledgements in
// Filing's inbox transaction.
type HandoffAcknowledgements struct {
	pack *countrypack.Pack
}

// NewHandoffAcknowledgements builds the acknowledgement applier.
func NewHandoffAcknowledgements(pack *countrypack.Pack) *HandoffAcknowledgements {
	return &HandoffAcknowledgements{pack: pack}
}

type handoffAcknowledgementRecord struct {
	reference             string
	returnRef             string
	registrationReference string
	cause                 string
	state                 string
	journalReference      string
}

type handoffAcknowledgementEntry struct {
	kind              string
	businessReference string
	versionNo         int
	amount            int64
	currency          string
}

// Apply validates and applies one Accounting acknowledgement to the handoff
// and return version identified by its payload. An acknowledgement that
// matches no handoff or different references returns an error so the delivery
// is retried and dead-lettered without changing state.
func (h *HandoffAcknowledgements) Apply(ctx context.Context, tx pgx.Tx,
	event Event,
) error {
	if tx == nil {
		return errors.New("filing handoff acknowledgement requires a transaction")
	}
	if h == nil || h.pack == nil {
		return errors.New("filing handoff acknowledgement pack unavailable")
	}
	if event.Source != AccountingSource || event.Type != EventTypeLiabilityHandoffAcknowledged {
		return malformed("unsupported accounting event %q from %q", event.Type, event.Source)
	}
	payload, err := ReadLiabilityHandoffAcknowledged(event.Data)
	if err != nil {
		return err
	}
	return h.apply(ctx, tx, payload)
}

func (h *HandoffAcknowledgements) apply(ctx context.Context, tx pgx.Tx,
	payload LiabilityHandoffAcknowledged,
) error {
	handoff, err := lockHandoffAcknowledgement(ctx, tx, payload.HandoffReference)
	if err != nil {
		return err
	}
	entries, err := loadHandoffAcknowledgementEntries(ctx, tx, payload.HandoffReference)
	if err != nil {
		return err
	}
	if err := matchAcknowledgementReferences(payload, entries); err != nil {
		return err
	}
	proceed, err := checkAcknowledgementState(handoff, payload)
	if err != nil || !proceed {
		return err
	}
	if handoff.cause == HandoffCauseCancel {
		return markHandoffAcknowledged(ctx, tx, payload)
	}
	return h.applyPostingAcknowledgement(ctx, tx, handoff, entries, payload)
}

func checkAcknowledgementState(handoff handoffAcknowledgementRecord,
	payload LiabilityHandoffAcknowledged,
) (bool, error) {
	switch handoff.state {
	case HandoffStateRequested:
		return true, nil
	case HandoffStateAcknowledged:
		if handoff.journalReference != payload.JournalReference {
			return false, fmt.Errorf("handoff %s acknowledgement journal %q conflicts with %q",
				handoff.reference, payload.JournalReference, handoff.journalReference)
		}
		return false, nil
	default:
		return false, fmt.Errorf("handoff %s is %s and cannot be acknowledged",
			handoff.reference, handoff.state)
	}
}

func (h *HandoffAcknowledgements) applyPostingAcknowledgement(ctx context.Context,
	tx pgx.Tx, handoff handoffAcknowledgementRecord,
	entries []handoffAcknowledgementEntry, payload LiabilityHandoffAcknowledged,
) error {
	posting := firstPostingEntry(entries)
	if posting == nil {
		return fmt.Errorf("handoff %s has no posting entry to acknowledge", handoff.reference)
	}
	if err := markReturnVersionPosted(ctx, tx, handoff, posting.versionNo,
		payload.AcknowledgedAt); err != nil {
		return err
	}
	released, err := releaseWaitingVersion(ctx, tx, handoff.returnRef,
		accountingAcknowledgementActor, payload.AcknowledgedAt)
	if err != nil {
		return err
	}
	if err := markHandoffAcknowledged(ctx, tx, payload); err != nil {
		return err
	}
	if err := publishLiabilityPosted(ctx, tx, h.pack, handoff, *posting, payload); err != nil {
		return err
	}
	if err := assessReleasedVersion(ctx, tx, h.pack, handoff.returnRef, released,
		payload.AcknowledgedAt); err != nil {
		return err
	}
	return publishPostedVersionNotice(ctx, tx, h.pack, handoff,
		posting.versionNo, payload.AcknowledgedAt)
}

func publishPostedVersionNotice(ctx context.Context, tx pgx.Tx,
	pack *countrypack.Pack, handoff handoffAcknowledgementRecord, versionNo int,
	at time.Time,
) error {
	kind, err := returnVersionKind(ctx, tx, handoff.returnRef, versionNo)
	if err != nil {
		return err
	}
	if kind == ReturnKindDeemed {
		return publishFilingDeemedAssessmentNotice(ctx, tx, pack, handoff, versionNo, at)
	}
	if err := publishFilingAssessmentNotice(ctx, tx, pack, handoff, versionNo, at); err != nil {
		return err
	}
	return publishFilingRevisionNoticeIfNeeded(ctx, tx, pack, handoff, versionNo, at)
}

func lockHandoffAcknowledgement(ctx context.Context, tx pgx.Tx,
	reference string,
) (handoffAcknowledgementRecord, error) {
	record := handoffAcknowledgementRecord{reference: reference}
	err := tx.QueryRow(ctx,
		`SELECT "return", registration_reference, cause, state, journal_reference
		 FROM liability_handoff WHERE reference = $1 FOR UPDATE`, reference).
		Scan(&record.returnRef, &record.registrationReference, &record.cause,
			&record.state, &record.journalReference)
	if errors.Is(err, pgx.ErrNoRows) {
		return handoffAcknowledgementRecord{}, fmt.Errorf(
			"handoff acknowledgement %q names no handoff", reference)
	}
	if err != nil {
		return handoffAcknowledgementRecord{}, fmt.Errorf(
			"lock handoff %s for acknowledgement: %w", reference, err)
	}
	var returnRow string
	if err := tx.QueryRow(ctx,
		`SELECT reference FROM tax_return WHERE reference = $1 FOR UPDATE`,
		record.returnRef).Scan(&returnRow); err != nil {
		return handoffAcknowledgementRecord{}, fmt.Errorf("lock return %s for acknowledgement: %w", record.returnRef, err)
	}
	return record, nil
}

func loadHandoffAcknowledgementEntries(ctx context.Context, tx pgx.Tx,
	handoffRef string,
) ([]handoffAcknowledgementEntry, error) {
	rows, err := tx.Query(ctx,
		`SELECT kind, business_reference, version_no, amount, currency
		 FROM liability_handoff_entry WHERE handoff = $1 ORDER BY sequence`,
		handoffRef)
	if err != nil {
		return nil, fmt.Errorf("load handoff %s entries: %w", handoffRef, err)
	}
	defer rows.Close()
	var entries []handoffAcknowledgementEntry
	for rows.Next() {
		var entry handoffAcknowledgementEntry
		if err := rows.Scan(&entry.kind, &entry.businessReference,
			&entry.versionNo, &entry.amount, &entry.currency); err != nil {
			return nil, fmt.Errorf("scan handoff %s entry: %w", handoffRef, err)
		}
		entries = append(entries, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate handoff %s entries: %w", handoffRef, err)
	}
	return entries, nil
}

func matchAcknowledgementReferences(payload LiabilityHandoffAcknowledged,
	entries []handoffAcknowledgementEntry,
) error {
	if len(payload.BusinessReferences) != len(entries) {
		return fmt.Errorf("handoff %s acknowledgement names %d business references, want %d",
			payload.HandoffReference, len(payload.BusinessReferences), len(entries))
	}
	for i := range entries {
		if payload.BusinessReferences[i] != entries[i].businessReference {
			return fmt.Errorf("handoff %s acknowledgement business reference %q disagrees with %q",
				payload.HandoffReference, payload.BusinessReferences[i],
				entries[i].businessReference)
		}
	}
	return nil
}

func firstPostingEntry(entries []handoffAcknowledgementEntry) *handoffAcknowledgementEntry {
	for i := range entries {
		if entries[i].kind == HandoffEntryPost {
			return &entries[i]
		}
	}
	return nil
}

func markReturnVersionPosted(ctx context.Context, tx pgx.Tx,
	handoff handoffAcknowledgementRecord, versionNo int, acknowledgedAt time.Time,
) error {
	tag, err := tx.Exec(ctx,
		`UPDATE return_version SET state = $3, revision = revision + 1
		 WHERE "return" = $1 AND version_no = $2 AND state = $4`,
		handoff.returnRef, versionNo, ReturnStatePosted, ReturnStateHandedOver)
	if err != nil {
		return fmt.Errorf("mark return version %s/v%d posted: %w",
			handoff.returnRef, versionNo, err)
	}
	if tag.RowsAffected() == 0 {
		var state string
		err := tx.QueryRow(ctx,
			`SELECT state FROM return_version WHERE "return" = $1 AND version_no = $2`,
			handoff.returnRef, versionNo).Scan(&state)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("handoff %s names missing return version %s/v%d",
				handoff.reference, handoff.returnRef, versionNo)
		}
		if err != nil {
			return fmt.Errorf("load return version %s/v%d for acknowledgement: %w",
				handoff.returnRef, versionNo, err)
		}
		if state != ReturnStatePosted {
			return fmt.Errorf("handoff %s return version %s/v%d is %s, not %s",
				handoff.reference, handoff.returnRef, versionNo, state, ReturnStateHandedOver)
		}
		return nil
	}
	return appendPostedVersionHistory(ctx, tx, handoff.returnRef, versionNo, acknowledgedAt)
}

func appendPostedVersionHistory(ctx context.Context, tx pgx.Tx,
	returnRef string, versionNo int, acknowledgedAt time.Time,
) error {
	var sequence int
	if err := tx.QueryRow(ctx,
		`SELECT COALESCE(MAX(sequence), 0) + 1 FROM return_version_history
		 WHERE "return" = $1 AND version_no = $2`,
		returnRef, versionNo).Scan(&sequence); err != nil {
		return fmt.Errorf("next posted history sequence for %s/v%d: %w",
			returnRef, versionNo, err)
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO return_version_history
		 ("return", version_no, sequence, from_state, to_state, cause, actor, recorded_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		returnRef, versionNo, sequence, ReturnStateHandedOver, ReturnStatePosted,
		returnVersionCausePosted, accountingAcknowledgementActor,
		acknowledgedAt.UTC()); err != nil {
		return fmt.Errorf("append posted history for %s/v%d: %w",
			returnRef, versionNo, err)
	}
	return nil
}

func markHandoffAcknowledged(ctx context.Context, tx pgx.Tx,
	payload LiabilityHandoffAcknowledged,
) error {
	tag, err := tx.Exec(ctx,
		`UPDATE liability_handoff
		 SET state = $2, journal_reference = $3, revision = revision + 1
		 WHERE reference = $1 AND state = $4`,
		payload.HandoffReference, HandoffStateAcknowledged,
		payload.JournalReference, HandoffStateRequested)
	if err != nil {
		return fmt.Errorf("mark handoff %s acknowledged: %w",
			payload.HandoffReference, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("mark handoff %s acknowledged: state changed concurrently",
			payload.HandoffReference)
	}
	return nil
}

func publishLiabilityPosted(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack,
	handoff handoffAcknowledgementRecord, posting handoffAcknowledgementEntry,
	payload LiabilityHandoffAcknowledged,
) error {
	money, err := domain.NewMoney(posting.currency, pack.FractionalDigits, posting.amount)
	if err != nil {
		return fmt.Errorf("format posted liability amount for %s: %w",
			handoff.returnRef, err)
	}
	revision, err := handoffEventRevision(ctx, tx, handoff.registrationReference)
	if err != nil {
		return err
	}
	sequence, err := nextObligationEventSequence(ctx, tx,
		handoff.registrationReference, revision)
	if err != nil {
		return err
	}
	event, err := NewEvent(
		"liability-posted:"+handoff.reference, ActionLiabilityPosted,
		handoff.registrationReference, revision, sequence,
		payload.AcknowledgedAt.UTC(), LiabilityPostedPayload{
			SchemaID:         SchemaLiabilityPosted,
			SchemaVersion:    LiabilityHandoffSchemaVersion,
			Return:           handoff.returnRef,
			Version:          posting.versionNo,
			Amount:           money.String(),
			Currency:         posting.currency,
			JournalReference: payload.JournalReference,
		})
	if err != nil {
		return fmt.Errorf("build liability_posted event for %s: %w",
			handoff.returnRef, err)
	}
	if _, err := Append(ctx, tx, event); err != nil {
		return fmt.Errorf("append liability_posted event for %s: %w",
			handoff.returnRef, err)
	}
	return nil
}

func handoffEventRevision(ctx context.Context, tx pgx.Tx, registrationReference string) (int, error) {
	var revision int
	if err := tx.QueryRow(ctx,
		`SELECT COALESCE((SELECT revision FROM registration_view
		                  WHERE registration_reference = $1), 1)`,
		registrationReference).Scan(&revision); err != nil {
		return 0, fmt.Errorf("load registration revision for %s: %w",
			registrationReference, err)
	}
	return revision, nil
}
