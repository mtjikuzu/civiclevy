package audit

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// HistoryRecord is one append-only change history entry. TargetRevision is
// stored as NULL when zero, meaning the revision is not known.
type HistoryRecord struct {
	DetailChange          *outbox.DetailChange
	Target                string
	TargetKind            string
	TargetRevision        int
	PreviousRevision      int
	Action                string
	Actor                 domain.PrincipalID
	Office                string
	Outcome               string
	PreviousState         string
	NextState             string
	ChangedFields         []string
	Reason                string
	Purpose               string
	BasisReference        string
	Channel               string
	CorrelationReference  string
	Metadata              map[string]any
	RegistrationReference string
	TaxpayerReference     string
	TaxType               string
	EffectiveDate         string
	FilingCadence         string
	Segment               string
	PreviousSegment       string

	Actions                 []string
	ClientReference         string
	MandateReference        string
	RepresentativePrincipal string
	RepresentativeReference string
	State                   string
	TaxTypes                []string
	ValidFrom               string
	ValidUntil              string
}

// HistoryEntry is a stored history row including its recorded instant.
type HistoryEntry struct {
	ID                   int64          `json:"-"`
	Target               string         `json:"target,omitempty"`
	TargetKind           string         `json:"target_kind,omitempty"`
	TargetRevision       int            `json:"target_revision,omitempty"`
	Action               string         `json:"action"`
	Actor                string         `json:"actor"`
	Office               string         `json:"office"`
	RecordedAt           time.Time      `json:"recorded_at"`
	Outcome              string         `json:"outcome"`
	PreviousState        string         `json:"previous_state,omitempty"`
	NextState            string         `json:"next_state,omitempty"`
	ChangedFields        []string       `json:"changed_fields"`
	Reason               string         `json:"reason,omitempty"`
	Purpose              string         `json:"purpose,omitempty"`
	BasisReference       string         `json:"basis_reference,omitempty"`
	Channel              string         `json:"channel"`
	CorrelationReference string         `json:"correlation_reference"`
	Metadata             map[string]any `json:"metadata,omitempty"`
}

type delegationKey struct{}

// WithDelegation attaches verified attribution to all history written during
// one command. It conveys no permission to perform the command.
func WithDelegation(ctx context.Context, client, party, mandate string) context.Context {
	return context.WithValue(ctx, delegationKey{}, map[string]any{
		"client": client, "on_behalf_party": party, "mandate": mandate,
	})
}

// WriteHistory appends r to history_record using the writer's clock. It never
// updates an existing row; db may be a pool or a transaction so the history
// write commits or rolls back with the change it records. A lifecycle state
// transition also appends its CloudEvents 1.0 record to the outbox through the
// same db handle so the history and event commit or roll back together.
func (w *Writer) WriteHistory(ctx context.Context, db store.DBTX, r HistoryRecord) error {
	return w.writeHistory(ctx, db, r, true)
}

// WriteLocalHistory records a change and its mutation audit without publishing
// a registry lifecycle event for a module-private state transition.
func (w *Writer) WriteLocalHistory(ctx context.Context, db store.DBTX, r HistoryRecord) error {
	return w.writeHistory(ctx, db, r, false)
}

func (w *Writer) writeHistory(ctx context.Context, db store.DBTX, r HistoryRecord, publish bool) error {
	fields := r.ChangedFields
	if fields == nil {
		fields = []string{}
	}
	now := w.clock.Now()
	if delegation, ok := ctx.Value(delegationKey{}).(map[string]any); ok {
		metadata := maps.Clone(r.Metadata)
		if metadata == nil {
			metadata = make(map[string]any)
		}
		maps.Copy(metadata, delegation)
		r.Metadata = metadata
	}
	metadata, err := encodeHistoryMetadata(r.Metadata)
	if err != nil {
		return err
	}
	_, err = db.Exec(ctx,
		`INSERT INTO history_record
		 (target, target_revision, action, actor, office, recorded_at, outcome,
		  previous_state, next_state, changed_fields, reason, purpose,
		  basis_reference, channel, correlation_reference, target_kind, metadata)
		 VALUES ($1, NULLIF($2, 0), $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17)`,
		r.Target, r.TargetRevision, r.Action, string(r.Actor), r.Office, now,
		r.Outcome, r.PreviousState, r.NextState, fields, r.Reason, r.Purpose,
		r.BasisReference, r.Channel, r.CorrelationReference, r.TargetKind, metadata,
	)
	if err != nil {
		return fmt.Errorf("write history record: %w", err)
	}
	if err := w.writeHistoryMutation(ctx, db, r, now); err != nil {
		return err
	}
	if !publish || (!isLifecycleTransition(r) && !isFilingStatusFact(r)) {
		return nil
	}
	// Use the same reference classification as the timeline for writers
	// without an explicit kind. Preserve unclassified legacy subjects.
	if r.TargetKind == "" {
		if kind := classifyTarget(r.Target); kind != TargetKindOther {
			r.TargetKind = kind
		}
	}
	if _, err := outbox.AppendTransition(ctx, db, outbox.Transition{
		Subject:               r.Target,
		DetailChange:          r.DetailChange,
		TargetKind:            r.TargetKind,
		Revision:              r.TargetRevision,
		Action:                r.Action,
		PreviousState:         r.PreviousState,
		NextState:             r.NextState,
		ChangedFields:         fields,
		Actor:                 string(r.Actor),
		Office:                r.Office,
		Outcome:               r.Outcome,
		Reason:                r.Reason,
		Purpose:               r.Purpose,
		BasisReference:        r.BasisReference,
		Channel:               r.Channel,
		CorrelationReference:  r.CorrelationReference,
		RegistrationReference: r.RegistrationReference,
		TaxpayerReference:     r.TaxpayerReference,
		TaxType:               r.TaxType,
		EffectiveDate:         r.EffectiveDate,
		FilingCadence:         r.FilingCadence,
		Segment:               r.Segment,
		PreviousSegment:       r.PreviousSegment,
		Time:                  now,

		Actions:                 r.Actions,
		ClientReference:         r.ClientReference,
		MandateReference:        r.MandateReference,
		RepresentativePrincipal: r.RepresentativePrincipal,
		RepresentativeReference: r.RepresentativeReference,
		State:                   r.State,
		TaxTypes:                r.TaxTypes,
		ValidFrom:               r.ValidFrom,
		ValidUntil:              r.ValidUntil,
	}); err != nil {
		return fmt.Errorf("write lifecycle event: %w", err)
	}
	return nil
}

func encodeHistoryMetadata(metadata map[string]any) ([]byte, error) {
	if len(metadata) == 0 {
		return []byte("{}"), nil
	}
	data, err := json.Marshal(metadata)
	if err != nil {
		return nil, fmt.Errorf("encode history metadata: %w", err)
	}
	return data, nil
}

func isLifecycleTransition(r HistoryRecord) bool {
	return r.Target != "" && r.PreviousState != "" && r.NextState != "" &&
		r.PreviousState != r.NextState
}

// isFilingStatusFact reports a deregistration closure proposal or reversal
// recorded by the registry. The state does not change, so the closure fact and
// its effective day form the Filing event.
func isFilingStatusFact(r HistoryRecord) bool {
	if r.Target == "" || r.EffectiveDate == "" {
		return false
	}
	switch r.Action {
	case "taxpayer_status_proposed", "type_status_proposed",
		"taxpayer_status_rejected", "taxpayer_status_withdrawn",
		"type_status_rejected", "type_status_cancelled":
		return true
	default:
		return false
	}
}

// ReadHistory returns every history row for target in append order.
func ReadHistory(ctx context.Context, db store.DBTX, target string) ([]HistoryEntry, error) {
	rows, err := db.Query(ctx,
		`SELECT id, target, target_kind, COALESCE(target_revision, 0), action, actor, office,
		        recorded_at, outcome, previous_state, next_state, changed_fields,
		        reason, purpose, basis_reference, channel, correlation_reference, metadata
		 FROM history_record
		 WHERE target = $1
		 ORDER BY id`,
		target,
	)
	if err != nil {
		return nil, fmt.Errorf("query history records: %w", err)
	}
	defer rows.Close()

	entries := make([]HistoryEntry, 0)
	for rows.Next() {
		var e HistoryEntry
		var metadata []byte
		if err := rows.Scan(
			&e.ID, &e.Target, &e.TargetKind, &e.TargetRevision, &e.Action, &e.Actor, &e.Office,
			&e.RecordedAt, &e.Outcome, &e.PreviousState, &e.NextState, &e.ChangedFields,
			&e.Reason, &e.Purpose, &e.BasisReference, &e.Channel, &e.CorrelationReference,
			&metadata,
		); err != nil {
			return nil, fmt.Errorf("scan history record: %w", err)
		}
		if e.ChangedFields == nil {
			e.ChangedFields = []string{}
		}
		if len(metadata) > 0 {
			var decoded map[string]any
			if err := json.Unmarshal(metadata, &decoded); err != nil {
				return nil, fmt.Errorf("decode history metadata: %w", err)
			}
			if len(decoded) > 0 {
				e.Metadata = decoded
			}
		}
		entries = append(entries, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate history records: %w", err)
	}
	return entries, nil
}

// PurposeDuplicateReview identifies protected screening and disposition history.
const PurposeDuplicateReview = "duplicate_review"

// WithoutDuplicateReview removes candidate counts and reviewer reasons from a
// freshly read history slice before it is returned to an applicant.
func WithoutDuplicateReview(history []HistoryEntry) []HistoryEntry {
	return slices.DeleteFunc(history, func(entry HistoryEntry) bool { return entry.Purpose == PurposeDuplicateReview })
}

func (w *Writer) writeHistoryMutation(ctx context.Context, db store.DBTX, r HistoryRecord, now time.Time) error {
	versionReference := r.BasisReference
	if versionReference == "" && r.TargetRevision > 0 {
		versionReference = fmt.Sprintf("%s@%d", r.Target, r.TargetRevision)
	}
	if versionReference == "" {
		versionReference = r.Target
	}
	var previous string
	if r.PreviousRevision > 0 {
		previous = fmt.Sprintf("%s@%d", r.Target, r.PreviousRevision)
	}
	reason := r.Reason
	if reason == "" {
		reason = r.Action
	}
	mc := MutationContextFor(ctx, r.Actor, r.Channel, reason)
	mc.Timestamp = now
	if err := w.WriteMutation(ctx, db, MutationRecord{
		Target:                   r.Target,
		TargetKind:               r.TargetKind,
		TargetRevision:           r.TargetRevision,
		Action:                   r.Action,
		Outcome:                  r.Outcome,
		Purpose:                  r.Purpose,
		CorrelationReference:     r.CorrelationReference,
		VersionReference:         versionReference,
		Context:                  mc,
		PreviousVersionReference: previous,
		PreviousState:            r.PreviousState,
		NextState:                r.NextState,
	}); err != nil {
		return fmt.Errorf("write history mutation context: %w", err)
	}
	return nil
}
