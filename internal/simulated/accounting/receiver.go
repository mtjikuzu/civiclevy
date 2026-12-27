package accounting

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// Reply outcomes returned by Apply.
const (
	OutcomeAcknowledged = "acknowledged"
	OutcomeRefused      = "refused"
)

// Refusal reasons accounting returns in its refusal events.
const (
	ReasonHandoffReferenceConflict  = "handoff_reference_conflict"
	ReasonBusinessReferenceConflict = "business_reference_conflict"
	ReasonReversalTargetNotPosted   = "reversal_target_not_posted"
	ReasonReversalAlreadyApplied    = "reversal_already_applied"
)

// HandoffRefusalReasons returns every refusal reason the simulated receiver
// answers a handoff with from its own journal rules. Reasons scripted through
// the fixture directory are test-only and not part of the contract.
func HandoffRefusalReasons() []string {
	return []string{
		ReasonBusinessReferenceConflict,
		ReasonHandoffReferenceConflict,
		ReasonReversalAlreadyApplied,
		ReasonReversalTargetNotPosted,
	}
}

// ErrUnavailable reports that the receiver is switched unavailable by its
// fixture directory. Delivery fails and is retried.
var ErrUnavailable = errors.New("accounting unavailable")

// Reply is the acknowledgement or refusal for one received handoff.
type Reply struct {
	Outcome            string     `json:"outcome"`
	HandoffReference   string     `json:"handoff_reference"`
	BusinessReferences []string   `json:"business_references,omitempty"`
	JournalReference   string     `json:"journal_reference,omitempty"`
	AcknowledgedAt     *time.Time `json:"acknowledged_at,omitempty"`
	Reason             string     `json:"reason,omitempty"`
}

// Option configures a Receiver.
type Option func(*Receiver)

// WithFixtureDirectory sets the directory holding the test harness switches.
func WithFixtureDirectory(dir string) Option {
	return func(r *Receiver) { r.fixtures = fixtureDirectory{dir: dir} }
}

// Receiver applies Filing liability handoffs to the accounting journal.
type Receiver struct {
	store    *store.Store
	clock    clock.Clock
	fixtures fixtureDirectory
}

// NewReceiver builds a receiver backed by st and c.
func NewReceiver(st *store.Store, c clock.Clock, opts ...Option) *Receiver {
	if c == nil {
		c = clock.RealClock{}
	}
	r := &Receiver{store: st, clock: c}
	for _, opt := range opts {
		opt(r)
	}
	return r
}

// SendEvent implements delivery.EventSender for the accounting destination.
func (r *Receiver) SendEvent(ctx context.Context, destination string, event delivery.Event) error {
	if destination != "" && destination != Destination {
		return fmt.Errorf("accounting receiver received destination %q", destination)
	}
	if event.Source != FilingSource {
		return fmt.Errorf("accounting receiver received source %q", event.Source)
	}
	if event.Type != FilingHandoffRequestedType {
		return fmt.Errorf("accounting receiver received event type %q", event.Type)
	}
	_, err := r.Apply(ctx, event.Source, event.Data)
	return err
}

// Apply validates and applies one handoff payload from source. It returns the
// original acknowledgement on an identical retry, a refusal reply on changed
// content or an invalid reversal, and an error when delivery must be retried.
func (r *Receiver) Apply(ctx context.Context, source string, payload []byte) (Reply, error) {
	if r == nil || r.store == nil {
		return Reply{}, errors.New("accounting receiver store unavailable")
	}
	if strings.TrimSpace(source) == "" {
		return Reply{}, errors.New("accounting receiver source unavailable")
	}
	handoff, err := parseHandoff(payload)
	if err != nil {
		return Reply{}, err
	}
	digest, err := digestPayload(payload)
	if err != nil {
		return Reply{}, err
	}
	behavior, err := r.fixtures.read(handoff.Entries)
	if err != nil {
		return Reply{}, err
	}
	if behavior.Unavailable {
		return Reply{}, ErrUnavailable
	}
	reply, err := r.applyHandoff(ctx, source, handoff, digest, behavior.RefuseReason)
	var refused *refusalError
	if errors.As(err, &refused) {
		if recordErr := r.recordRefusal(ctx, handoff.HandoffReference, digest, refused.reason); recordErr != nil {
			return Reply{}, recordErr
		}
		return refusalReply(handoff, refused.reason), nil
	}
	if err != nil {
		return Reply{}, err
	}
	return reply, nil
}

type refusalError struct{ reason string }

func (e *refusalError) Error() string {
	return "accounting refused handoff: " + e.reason
}

func refusalReply(handoff HandoffRequest, reason string) Reply {
	return Reply{
		Outcome:            OutcomeRefused,
		HandoffReference:   handoff.HandoffReference,
		BusinessReferences: businessReferences(handoff),
		Reason:             reason,
	}
}

func (r *Receiver) applyHandoff(ctx context.Context, source string, handoff HandoffRequest,
	digest, fixtureReason string,
) (Reply, error) {
	var reply Reply
	err := r.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return r.applyHandoffTx(ctx, tx, &reply, source, handoff, digest, fixtureReason)
	})
	return reply, err
}

func (r *Receiver) applyHandoffTx(ctx context.Context, tx pgx.Tx, reply *Reply,
	source string, handoff HandoffRequest, digest, fixtureReason string,
) error {
	stored, found, err := loadAcknowledgement(ctx, tx, handoff.HandoffReference)
	if err != nil {
		return err
	}
	if found {
		if stored.requestDigest != digest {
			return &refusalError{reason: ReasonHandoffReferenceConflict}
		}
		*reply = stored.reply
		return nil
	}
	if fixtureReason != "" {
		return &refusalError{reason: fixtureReason}
	}
	now := r.clock.Now().UTC()
	if err := applyEntries(ctx, tx, source, handoff, now); err != nil {
		return err
	}
	journalReference, err := nextJournalReference(ctx, tx)
	if err != nil {
		return err
	}
	refs := businessReferences(handoff)
	if err := insertAcknowledgement(ctx, tx, acknowledgementRecord{
		source:             source,
		handoffReference:   handoff.HandoffReference,
		digest:             digest,
		businessReferences: refs,
		journalReference:   journalReference,
		at:                 now,
	}); err != nil {
		return err
	}
	ack := buildAcknowledged(handoff.HandoffReference, refs, journalReference, now)
	err = AppendReply(ctx, tx,
		deterministicID("accounting-ack", handoff.HandoffReference+"|"+digest),
		ActionLiabilityHandoffAcknowledged, handoff.HandoffReference, now, ack)
	if err != nil {
		return err
	}
	acknowledgedAt := now
	*reply = Reply{
		Outcome:            OutcomeAcknowledged,
		HandoffReference:   handoff.HandoffReference,
		BusinessReferences: refs,
		JournalReference:   journalReference,
		AcknowledgedAt:     &acknowledgedAt,
	}
	return nil
}

func (r *Receiver) recordRefusal(ctx context.Context, handoffReference, digest, reason string) error {
	return r.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		now := r.clock.Now().UTC()
		return AppendReply(ctx, tx,
			deterministicID("accounting-refused", handoffReference+"|"+digest+"|"+reason),
			ActionLiabilityHandoffRefused, handoffReference, now,
			buildRefused(handoffReference, reason))
	})
}

// AppendReply shares the Accounting outbox and sequence between handoff
// replies and refusals of Payments instructions in the caller's transaction.
func AppendReply(ctx context.Context, tx pgx.Tx, id, action, subject string, at time.Time, payload Payload) error {
	var sequence int
	if err := tx.QueryRow(ctx, `SELECT nextval('outbox_sequence_seq')`).Scan(&sequence); err != nil {
		return fmt.Errorf("next accounting outbox sequence: %w", err)
	}
	event, err := NewEvent(id, action, subject, 1, sequence, at, payload)
	if err != nil {
		return err
	}
	return appendOutbox(ctx, tx, event)
}

func appendOutbox(ctx context.Context, tx pgx.Tx, event OutboxEvent) error {
	if err := event.Validate(); err != nil {
		return err
	}
	envelope, err := json.Marshal(event)
	if err != nil {
		return fmt.Errorf("encode accounting event envelope: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO outbox
		(event_id, specversion, event_type, source, subject, revision, sequence,
		 event_time, data, envelope)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		ON CONFLICT (event_id) DO NOTHING`,
		event.ID, event.SpecVersion, event.Type, event.Source, event.Subject,
		event.Revision, event.Sequence, event.Time, []byte(event.Data), envelope,
	); err != nil {
		return fmt.Errorf("append accounting event: %w", err)
	}
	return nil
}

func deterministicID(prefix, material string) string {
	sum := sha256.Sum256([]byte(prefix + "|" + material))
	return prefix + "-" + hex.EncodeToString(sum[:16])
}

type journalEntry struct {
	kind              string
	businessReference string
	handoffReference  string
	returnReference   string
	versionNo         int
	amount            string
	currency          string
	reverses          string
}

func applyEntries(ctx context.Context, tx pgx.Tx, source string, handoff HandoffRequest, now time.Time) error {
	for _, entry := range handoff.Entries {
		existing, found, err := loadJournalEntry(ctx, tx, source, entry.Kind, entry.BusinessReference)
		if err != nil {
			return err
		}
		if found {
			if !sameJournalEntry(existing, handoff.HandoffReference, handoff.ReturnReference, entry) {
				return &refusalError{reason: ReasonBusinessReferenceConflict}
			}
			continue
		}
		if entry.Kind == entryKindReverse {
			if err := checkReversal(ctx, tx, source, entry.Reverses); err != nil {
				return err
			}
		}
		if err := insertJournalEntry(ctx, tx, source, handoff.HandoffReference,
			handoff.ReturnReference, entry, now); err != nil {
			return err
		}
	}
	return nil
}

func loadJournalEntry(ctx context.Context, tx pgx.Tx, source, kind, businessReference string) (journalEntry, bool, error) {
	var entry journalEntry
	err := tx.QueryRow(ctx, `SELECT kind, business_reference, handoff_reference,
		return_reference, version_no, amount, currency, reverses
		FROM journal WHERE source = $1 AND kind = $2 AND business_reference = $3`,
		source, kind, businessReference,
	).Scan(&entry.kind, &entry.businessReference, &entry.handoffReference,
		&entry.returnReference, &entry.versionNo, &entry.amount, &entry.currency, &entry.reverses)
	if errors.Is(err, pgx.ErrNoRows) {
		return journalEntry{}, false, nil
	}
	if err != nil {
		return journalEntry{}, false, fmt.Errorf("load accounting journal entry: %w", err)
	}
	return entry, true, nil
}

func sameJournalEntry(existing journalEntry, handoffReference, returnReference string, entry HandoffEntry) bool {
	return existing.handoffReference == handoffReference &&
		existing.returnReference == returnReference &&
		existing.versionNo == entry.VersionNo &&
		existing.amount == entry.Amount &&
		existing.currency == entry.Currency &&
		existing.reverses == entry.Reverses
}

func checkReversal(ctx context.Context, tx pgx.Tx, source, target string) error {
	var posted bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM journal WHERE source = $1 AND kind = 'post' AND business_reference = $2)`,
		source, target,
	).Scan(&posted); err != nil {
		return fmt.Errorf("check reversal target: %w", err)
	}
	if !posted {
		return &refusalError{reason: ReasonReversalTargetNotPosted}
	}
	var reversed bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM journal WHERE source = $1 AND kind = 'reverse' AND reverses = $2)`,
		source, target,
	).Scan(&reversed); err != nil {
		return fmt.Errorf("check applied reversal: %w", err)
	}
	if reversed {
		return &refusalError{reason: ReasonReversalAlreadyApplied}
	}
	return nil
}

func insertJournalEntry(ctx context.Context, tx pgx.Tx, source, handoffReference,
	returnReference string, entry HandoffEntry, at time.Time,
) error {
	if _, err := tx.Exec(ctx, `INSERT INTO journal
		(source, kind, business_reference, handoff_reference, return_reference,
		 version_no, amount, currency, reverses, recorded_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
		source, entry.Kind, entry.BusinessReference, handoffReference, returnReference,
		entry.VersionNo, entry.Amount, entry.Currency, entry.Reverses, at,
	); err != nil {
		return fmt.Errorf("insert accounting journal entry: %w", err)
	}
	return nil
}

type storedAcknowledgement struct {
	requestDigest string
	reply         Reply
}

func loadAcknowledgement(ctx context.Context, tx pgx.Tx, handoffReference string) (storedAcknowledgement, bool, error) {
	var stored storedAcknowledgement
	var rawRefs []byte
	var acknowledgedAt time.Time
	err := tx.QueryRow(ctx, `SELECT request_digest, business_references, journal_reference,
		acknowledged_at FROM handoff_acknowledgement WHERE handoff_reference = $1`,
		handoffReference,
	).Scan(&stored.requestDigest, &rawRefs, &stored.reply.JournalReference, &acknowledgedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return storedAcknowledgement{}, false, nil
	}
	if err != nil {
		return storedAcknowledgement{}, false, fmt.Errorf("load accounting acknowledgement: %w", err)
	}
	if err := json.Unmarshal(rawRefs, &stored.reply.BusinessReferences); err != nil {
		return storedAcknowledgement{}, false, fmt.Errorf("decode accounting acknowledgement references: %w", err)
	}
	acknowledgedAt = acknowledgedAt.UTC()
	stored.reply.Outcome = OutcomeAcknowledged
	stored.reply.HandoffReference = handoffReference
	stored.reply.AcknowledgedAt = &acknowledgedAt
	return stored, true, nil
}

type acknowledgementRecord struct {
	source             string
	handoffReference   string
	digest             string
	businessReferences []string
	journalReference   string
	at                 time.Time
}

func insertAcknowledgement(ctx context.Context, tx pgx.Tx, ack acknowledgementRecord) error {
	rawRefs, err := json.Marshal(ack.businessReferences)
	if err != nil {
		return fmt.Errorf("encode accounting acknowledgement references: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO handoff_acknowledgement
		(handoff_reference, source, request_digest, business_references, journal_reference, acknowledged_at)
		VALUES ($1, $2, $3, $4, $5, $6)`,
		ack.handoffReference, ack.source, ack.digest, rawRefs, ack.journalReference, ack.at,
	); err != nil {
		return fmt.Errorf("insert accounting acknowledgement: %w", err)
	}
	return nil
}

func nextJournalReference(ctx context.Context, tx pgx.Tx) (string, error) {
	var next int64
	if err := tx.QueryRow(ctx, `SELECT nextval('journal_reference_seq')`).Scan(&next); err != nil {
		return "", fmt.Errorf("next accounting journal reference: %w", err)
	}
	return fmt.Sprintf("JRN-%06d", next), nil
}
