package filing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const handoffPointerState = "/state"

// LiabilityHandoffView is the served shape of one liability handoff with its
// state, refusal reason, age and stalled flag.
type LiabilityHandoffView struct {
	Reference             string    `json:"reference"`
	Return                string    `json:"return"`
	RegistrationReference string    `json:"registration_reference"`
	Cause                 string    `json:"cause"`
	State                 string    `json:"state"`
	RefusalReason         string    `json:"refusal_reason"`
	Attempts              int       `json:"attempts"`
	JournalReference      string    `json:"journal_reference"`
	Revision              int       `json:"revision"`
	RequestedAt           time.Time `json:"requested_at"`
	AgeDays               int       `json:"age_days"`
	Stalled               bool      `json:"stalled"`
}

// HandoffService reads and retries liability handoffs over Filing's schema.
type HandoffService struct {
	store *store.Store
	pack  *countrypack.Pack
	clock clock.Clock
}

// HandoffRequestForService reads the exact payload of the latest attempt.
// The acknowledgement may still be in transit back to Filing.
func (s *HandoffService) HandoffRequestForService(ctx context.Context, reference string) ([]byte, error) {
	record, err := loadHandoffRecord(ctx, s.store, reference, false)
	if err != nil {
		return nil, err
	}
	var data []byte
	err = s.store.QueryRow(ctx, "SELECT data FROM outbox WHERE event_id=$1 AND event_type=$2",
		handoffRequestEventID(record.reference, record.attempts), EventType(ActionLiabilityHandoffRequested)).Scan(&data)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	return data, err
}

// NewHandoffService builds the handoff service over a Filing store, pack and
// injected clock.
func NewHandoffService(st *store.Store, pack *countrypack.Pack, c clock.Clock) *HandoffService {
	if c == nil {
		c = clock.RealClock{}
	}
	return &HandoffService{store: st, pack: pack, clock: c}
}

type handoffRecord struct {
	reference             string
	returnRef             string
	registrationReference string
	cause                 string
	state                 string
	refusalReason         string
	attempts              int
	journalReference      string
	revision              int
	requestedAt           time.Time
	office                string
	segment               string
}

// Get returns one liability handoff visible to an officer in the
// registration's office and segment with its age and stalled flag.
func (s *HandoffService) Get(ctx context.Context, actor auth.Principal,
	ref string,
) (LiabilityHandoffView, error) {
	if err := s.validate(); err != nil {
		return LiabilityHandoffView{}, err
	}
	if err := requireHandoffReader(actor); err != nil {
		return LiabilityHandoffView{}, err
	}
	if err := requireAssignedOffice(actor); err != nil {
		return LiabilityHandoffView{}, err
	}
	record, err := loadHandoffRecord(ctx, s.store, ref, false)
	if err != nil {
		return LiabilityHandoffView{}, err
	}
	if !handoffInScope(actor, record, s.pack) {
		return LiabilityHandoffView{}, domain.ErrNotFound
	}
	return s.viewFor(record, s.now())
}

// Retry moves a refused handoff back to requested under the same handoff
// reference and business references and appends a fresh handoff event for the
// dispatcher to deliver.
func (s *HandoffService) Retry(ctx context.Context, actor auth.Principal,
	ref string,
) (LiabilityHandoffView, error) {
	if err := s.validate(); err != nil {
		return LiabilityHandoffView{}, err
	}
	if err := requireHandoffRetrier(actor); err != nil {
		return LiabilityHandoffView{}, err
	}
	if err := requireAssignedOffice(actor); err != nil {
		return LiabilityHandoffView{}, err
	}
	now := s.now()
	var out LiabilityHandoffView
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		view, err := s.retryTx(ctx, tx, actor, ref, now)
		if err != nil {
			return err
		}
		out = view
		return nil
	})
	if err != nil {
		return LiabilityHandoffView{}, err
	}
	return out, nil
}

func (s *HandoffService) retryTx(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, ref string, now time.Time,
) (LiabilityHandoffView, error) {
	record, err := loadHandoffRecord(ctx, tx, ref, true)
	if err != nil {
		return LiabilityHandoffView{}, err
	}
	if !handoffInScope(actor, record, s.pack) {
		return LiabilityHandoffView{}, domain.ErrNotFound
	}
	if record.state != HandoffStateRefused {
		return LiabilityHandoffView{}, domain.NewConflict(
			domain.ReasonHandoffNotRefused, handoffPointerState,
			"only a refused handoff can be retried")
	}
	payload, err := s.retryPayload(ctx, tx, record)
	if err != nil {
		return LiabilityHandoffView{}, err
	}
	updated := record
	updated.state = HandoffStateRequested
	updated.refusalReason = ""
	updated.attempts++
	updated.revision++
	updated.requestedAt = now
	if err := markHandoffRequested(ctx, tx, updated); err != nil {
		return LiabilityHandoffView{}, err
	}
	if err := publishHandoffRetry(ctx, tx, updated, payload, now); err != nil {
		return LiabilityHandoffView{}, err
	}
	return s.viewFor(updated, now)
}

func (s *HandoffService) validate() error {
	if s == nil || s.store == nil {
		return errors.New("filing handoff service unavailable")
	}
	if s.pack == nil {
		return errors.New("filing handoff pack unavailable")
	}
	return nil
}

func (s *HandoffService) now() time.Time {
	if s.clock == nil {
		return clock.RealClock{}.Now().UTC()
	}
	return s.clock.Now().UTC()
}

func (s *HandoffService) viewFor(record handoffRecord,
	now time.Time,
) (LiabilityHandoffView, error) {
	age, err := workAgeDays(now, record.requestedAt, s.pack)
	if err != nil {
		return LiabilityHandoffView{}, fmt.Errorf("handoff age for %s: %w", record.reference, err)
	}
	return LiabilityHandoffView{
		Reference:             record.reference,
		Return:                record.returnRef,
		RegistrationReference: record.registrationReference,
		Cause:                 record.cause,
		State:                 record.state,
		RefusalReason:         record.refusalReason,
		Attempts:              record.attempts,
		JournalReference:      record.journalReference,
		Revision:              record.revision,
		RequestedAt:           record.requestedAt.UTC(),
		AgeDays:               age,
		Stalled: record.state == HandoffStateRequested &&
			age > s.pack.Filing.Handoffs.StalledAfterDays,
	}, nil
}

func requireHandoffReader(actor auth.Principal) error {
	if actor.ID == "" || !actor.HasAnyRole(decisionStaffRoles...) {
		return domain.NewForbidden(domain.ReasonRoleMissing, "/roles",
			"caller lacks a role that may read liability handoffs")
	}
	return nil
}

func requireHandoffRetrier(actor auth.Principal) error {
	if actor.ID == "" || !actor.HasRole(auth.RoleSupervisor) {
		return domain.NewForbidden(domain.ReasonRoleMissing, "/roles",
			"caller lacks the supervisor role that may retry liability handoffs")
	}
	return nil
}

func requireAssignedOffice(actor auth.Principal) error {
	if actor.Office == "" || !actor.OfficeScoped(actor.Office) {
		return domain.NewForbidden(domain.ReasonOfficeScope, "/office",
			"principal has no assigned active office")
	}
	return nil
}

func handoffInScope(actor auth.Principal, record handoffRecord,
	pack *countrypack.Pack,
) bool {
	return StaffScopeAllows(actor, Assignment{
		Office: record.office, Segment: record.segment,
	}, pack)
}

type handoffQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func loadHandoffRecord(ctx context.Context, q handoffQuerier, ref string,
	forUpdate bool,
) (handoffRecord, error) {
	query := `SELECT h.reference, h."return", h.registration_reference, h.cause,
		h.state, h.refusal_reason, h.attempts, h.journal_reference, h.revision,
		h.requested_at, COALESCE(rv.office, ''), COALESCE(rv.segment, '')
	 FROM liability_handoff h
	 LEFT JOIN registration_view rv
	   ON rv.registration_reference = h.registration_reference
	 WHERE h.reference = $1`
	if forUpdate {
		query += " FOR UPDATE OF h"
	}
	var record handoffRecord
	err := q.QueryRow(ctx, query, ref).Scan(
		&record.reference, &record.returnRef, &record.registrationReference,
		&record.cause, &record.state, &record.refusalReason, &record.attempts,
		&record.journalReference, &record.revision, &record.requestedAt,
		&record.office, &record.segment)
	if errors.Is(err, pgx.ErrNoRows) {
		return handoffRecord{}, domain.ErrNotFound
	}
	if err != nil {
		return handoffRecord{}, fmt.Errorf("load liability handoff %s: %w", ref, err)
	}
	record.requestedAt = record.requestedAt.UTC()
	return record, nil
}

func markHandoffRequested(ctx context.Context, tx pgx.Tx,
	record handoffRecord,
) error {
	tag, err := tx.Exec(ctx,
		`UPDATE liability_handoff
		 SET state = $2, refusal_reason = '', attempts = $3, revision = $4,
		     requested_at = $5
		 WHERE reference = $1 AND state = $6`,
		record.reference, HandoffStateRequested, record.attempts, record.revision,
		record.requestedAt.UTC(), HandoffStateRefused)
	if err != nil {
		return fmt.Errorf("retry liability handoff %s: %w", record.reference, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("retry liability handoff %s: state changed concurrently",
			record.reference)
	}
	return nil
}

func publishHandoffRetry(ctx context.Context, tx pgx.Tx, record handoffRecord,
	payload LiabilityHandoffRequested, now time.Time,
) error {
	revision, err := handoffEventRevision(ctx, tx, record.registrationReference)
	if err != nil {
		return err
	}
	sequence, err := nextObligationEventSequence(ctx, tx,
		record.registrationReference, revision)
	if err != nil {
		return err
	}
	eventID := handoffRequestEventID(record.reference, record.attempts)
	event, err := NewEvent(eventID, ActionLiabilityHandoffRequested,
		record.registrationReference, revision, sequence, now, payload)
	if err != nil {
		return fmt.Errorf("build retried liability_handoff_requested for %s: %w",
			record.reference, err)
	}
	if _, err := Append(ctx, tx, event); err != nil {
		return fmt.Errorf("append retried liability_handoff_requested for %s: %w",
			record.reference, err)
	}
	return nil
}

type retryEntry struct {
	kind              string
	businessReference string
	versionNo         int
	amount            int64
	currency          string
	reverses          string
}

type retryContext struct {
	returnType       string
	periodStart      string
	periodEnd        string
	statutoryDueDate string
	firstFiledOn     string
	taxpayerRef      string
	taxType          string
	filedAt          time.Time
	filedOn          string
	dueDate          string
	lateness         LiabilityHandoffLateness
	refundFlag       bool
}

func (s *HandoffService) retryPayload(ctx context.Context, tx pgx.Tx,
	record handoffRecord,
) (LiabilityHandoffRequested, error) {
	entries, err := loadRetryEntries(ctx, tx, record.reference)
	if err != nil {
		return LiabilityHandoffRequested{}, err
	}
	if len(entries) == 0 {
		return LiabilityHandoffRequested{}, fmt.Errorf(
			"handoff %s has no entries to retry", record.reference)
	}
	targetVersion := retryTargetVersion(entries)
	details, err := loadRetryContext(ctx, tx, record.returnRef, targetVersion)
	if err != nil {
		return LiabilityHandoffRequested{}, err
	}
	inputs, err := s.retryEntryInputs(record.reference, entries)
	if err != nil {
		return LiabilityHandoffRequested{}, err
	}
	firstFiledOn := details.firstFiledOn
	if firstFiledOn == "" {
		firstFiledOn = details.filedOn
	}
	payload, err := BuildLiabilityHandoffRequested(HandoffRequestInput{
		HandoffReference:      record.reference,
		RegistrationReference: record.registrationReference,
		TaxpayerReference:     details.taxpayerRef,
		TaxType:               details.taxType,
		ReturnReference:       record.returnRef,
		ReturnType:            details.returnType,
		PeriodStart:           details.periodStart,
		PeriodEnd:             details.periodEnd,
		Cause:                 record.cause,
		Entries:               inputs,
		DueDate:               details.dueDate,
		StatutoryDueDate:      details.statutoryDueDate,
		FiledAt:               details.filedAt,
		FiledOn:               details.filedOn,
		FirstFiledOn:          firstFiledOn,
		Lateness:              details.lateness,
		RefundVerifyHold:      details.refundFlag,
	})
	if err != nil {
		return LiabilityHandoffRequested{}, fmt.Errorf(
			"build retried liability handoff %s: %w", record.reference, err)
	}
	if err := sameBusinessReferences(payload.Entries, entries); err != nil {
		return LiabilityHandoffRequested{}, err
	}
	return payload, nil
}

func loadRetryEntries(ctx context.Context, q handoffQuerier,
	handoffRef string,
) ([]retryEntry, error) {
	rows, err := q.Query(ctx,
		`SELECT kind, business_reference, version_no, amount, currency, reverses
		 FROM liability_handoff_entry WHERE handoff = $1 ORDER BY sequence`, handoffRef)
	if err != nil {
		return nil, fmt.Errorf("load handoff %s entries for retry: %w", handoffRef, err)
	}
	defer rows.Close()
	var entries []retryEntry
	for rows.Next() {
		var entry retryEntry
		if err := rows.Scan(&entry.kind, &entry.businessReference,
			&entry.versionNo, &entry.amount, &entry.currency, &entry.reverses); err != nil {
			return nil, fmt.Errorf("scan handoff %s entry for retry: %w", handoffRef, err)
		}
		entries = append(entries, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate handoff %s entries for retry: %w", handoffRef, err)
	}
	return entries, nil
}

func retryTargetVersion(entries []retryEntry) int {
	target := 0
	for _, entry := range entries {
		if entry.versionNo > target {
			target = entry.versionNo
		}
	}
	return target
}

func (s *HandoffService) retryEntryInputs(handoffRef string,
	entries []retryEntry,
) ([]HandoffEntryInput, error) {
	inputs := make([]HandoffEntryInput, 0, len(entries))
	for _, entry := range entries {
		money, err := domain.NewMoney(entry.currency, s.pack.FractionalDigits, entry.amount)
		if err != nil {
			return nil, fmt.Errorf("format handoff %s entry amount for retry: %w",
				handoffRef, err)
		}
		// The row sequence only orders entries inside the handoff. The business
		// sequence is part of the stored business reference and can differ from
		// it, so take it from the reference to rebuild the same instruction.
		parts, err := ParseBusinessReference(entry.businessReference)
		if err != nil {
			return nil, fmt.Errorf("read handoff %s entry business reference for retry: %w",
				handoffRef, err)
		}
		inputs = append(inputs, HandoffEntryInput{
			Kind: entry.kind, VersionNo: entry.versionNo, Sequence: parts.Sequence,
			Amount: money.String(), Currency: entry.currency, Reverses: entry.reverses,
		})
	}
	return inputs, nil
}

func sameBusinessReferences(sent []LiabilityHandoffEntry,
	stored []retryEntry,
) error {
	if len(sent) != len(stored) {
		return fmt.Errorf("retried handoff has %d entries, want %d", len(sent), len(stored))
	}
	for i := range stored {
		if sent[i].BusinessReference != stored[i].businessReference {
			return fmt.Errorf("retried handoff business reference %q disagrees with %q",
				sent[i].BusinessReference, stored[i].businessReference)
		}
	}
	return nil
}

func loadRetryContext(ctx context.Context, q handoffQuerier, returnRef string,
	versionNo int,
) (retryContext, error) {
	var details retryContext
	var lateness []byte
	err := q.QueryRow(ctx,
		`SELECT tr.return_type, o.period_start, o.period_end, o.statutory_due_date,
		        o.first_filed_on, COALESCE(rv.taxpayer_reference, ''),
		        COALESCE(rv.tax_type, ''), v.filed_at, v.filed_on, a.due_date,
		        COALESCE(a.lateness, '{}'::jsonb), COALESCE(a.refund_flag, false)
		 FROM tax_return tr
		 JOIN obligation o ON o.reference = tr.obligation
		 JOIN return_version v
		   ON v."return" = tr.reference AND v.version_no = $2
		 JOIN assessment a
		   ON a."return" = v."return" AND a.version_no = v.version_no
		 LEFT JOIN registration_view rv
		   ON rv.registration_reference = tr.registration_reference
		 WHERE tr.reference = $1`, returnRef, versionNo).
		Scan(&details.returnType, &details.periodStart, &details.periodEnd,
			&details.statutoryDueDate, &details.firstFiledOn, &details.taxpayerRef,
			&details.taxType, &details.filedAt, &details.filedOn, &details.dueDate,
			&lateness, &details.refundFlag)
	if errors.Is(err, pgx.ErrNoRows) {
		return retryContext{}, fmt.Errorf(
			"handoff return %s version %d has no retry facts", returnRef, versionNo)
	}
	if err != nil {
		return retryContext{}, fmt.Errorf("load retry facts for %s/v%d: %w",
			returnRef, versionNo, err)
	}
	if err := json.Unmarshal(lateness, &details.lateness); err != nil {
		return retryContext{}, fmt.Errorf("decode retry lateness for %s/v%d: %w",
			returnRef, versionNo, err)
	}
	return details, nil
}
