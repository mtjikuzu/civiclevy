package filing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

// Registration view states stored in filing.registration_view.
const (
	ViewBootstrapping = "bootstrapping"
	ViewReady         = "ready"
	ViewStale         = "stale"

	// SnapshotMissingEvidence is the registry snapshot eligibility value that
	// means the snapshot cannot yet establish the registration's facts.
	SnapshotMissingEvidence = "missing_evidence"
)

// Dated fact kinds stored in filing.registration_view_fact.
const (
	FactState      = "state"
	FactFrequency  = "frequency"
	FactYearEnd    = "year_end"
	FactExemption  = "exemption"
	FactCessation  = "cessation_case"
	FactAssignment = "assignment"
)

// Snapshot is Filing's copy of one registry registration snapshot version 1.
type Snapshot struct {
	RegistrationReference string
	Date                  string
	Cutoff                time.Time
	Eligibility           string
	TaxpayerReference     string
	TIN                   string
	Office                string
	Segment               string
	OwnerPrincipal        string
	FiscalYearEnd         string
	PartyReference        string
	Facts                 *SnapshotFacts
}

// SnapshotFacts carries the dated facts in a registration snapshot.
type SnapshotFacts struct {
	ParentState     string
	ParentRevision  int
	EffectiveEnd    string
	DetailsVersion  int
	DetailsStart    string
	DetailsEnd      string
	Provisional     bool
	TaxType         string
	Revision        int
	State           string
	RecordedAt      time.Time
	EffectiveStart  string
	FIN             string
	BranchReference string
	Frequency       string
	Dormant         bool
	Exempt          bool
}

// SnapshotReader is the registry registration snapshot v1 port Filing calls.
// Wiring translates the registry snapshot into Filing's own types.
type SnapshotReader interface {
	RegistrationSnapshot(ctx context.Context, registrationReference string) (Snapshot, error)
}

// ViewProjector applies one inbox event to Filing's own registration view and
// its append-only dated facts.
type ViewProjector struct {
	reader   SnapshotReader
	mandates MandateSnapshotSource
	clock    clock.Clock
	pack     *countrypack.Pack
	mu       sync.Mutex
}

// NewViewProjector builds the registration view projector. A nil reader keeps
// the projector inert for callers that only exercise the inbox ledger. When a
// pack is supplied, a ready active view derives its obligations in the same
// transaction.
func NewViewProjector(reader SnapshotReader, c clock.Clock, packs ...*countrypack.Pack) *ViewProjector {
	if c == nil {
		c = clock.RealClock{}
	}
	var pack *countrypack.Pack
	if len(packs) > 0 {
		pack = packs[0]
	}
	return &ViewProjector{reader: reader, clock: c, pack: pack}
}

// Apply applies one validated event inside the inbox transaction.
func (p *ViewProjector) Apply(ctx context.Context, tx pgx.Tx, event Event) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	var payload inboxPayload
	if err := json.Unmarshal(event.Data, &payload); err != nil {
		return malformed("decode view event payload: %v", err)
	}
	if IsAccreditationEventType(event.Type) {
		return p.applyAccreditation(ctx, tx, event, payload)
	}
	if IsMandateEventType(event.Type) {
		return p.applyMandateEvent(ctx, tx, event, payload)
	}
	if handled, err := p.applyLifecycleStatus(ctx, tx, event, payload); handled {
		return err
	}
	switch event.Type {
	case EventTypeFilingRegistrationStart, EventTypeTypeRegistrationActivated:
		return p.applyStart(ctx, tx, event, payload)
	case EventTypeTaxpayerDormant:
		return p.applyDormant(ctx, tx, event, payload)
	case EventTypeFrequencyApprove:
		return p.applyFrequencyChange(ctx, tx, event, payload)
	case EventTypeAccountBound:
		return p.applyAccountBound(ctx, tx, event, payload)
	case EventTypeDetailsApproved:
		return p.applyDetailsApproved(ctx, tx, event, payload)
	case EventTypeOfficeAssigned, EventTypeTransferAccepted,
		EventTypeSegmentationRecorded, EventTypeAnnualSegmentation,
		EventTypeTransferSegmentChanged:
		return p.applyAssignment(ctx, tx, event, payload)
	case EventTypeYearEndChange:
		return p.applyYearEnd(ctx, tx, event, payload)
	default:
		return nil
	}
}

func (p *ViewProjector) applyLifecycleStatus(ctx context.Context, tx pgx.Tx, event Event,
	payload inboxPayload,
) (bool, error) {
	switch event.Type {
	case EventTypeSuspensionExecuted, EventTypeTypeRegistrationSuspended,
		EventTypeTaxpayerSuspended:
		return true, p.applyLifecycle(ctx, tx, event, payload, true)
	case EventTypeTypeRegistrationReactivated, EventTypeTaxpayerReactivated:
		return true, p.applyLifecycle(ctx, tx, event, payload, false)
	case EventTypeTypeStatusProposed, EventTypeTaxpayerStatusProposed,
		EventTypeTypeRegistrationClosed, EventTypeTaxpayerDeregistered,
		EventTypeTaxpayerDeceased:
		return true, p.applyStatusLifecycle(ctx, tx, event, payload)
	case EventTypeTypeStatusRejected, EventTypeTypeStatusCancelled:
		return true, p.applyRestoration(ctx, tx, event, payload, false)
	case EventTypeTaxpayerStatusRejected, EventTypeTaxpayerStatusWithdrawn:
		return true, p.applyRestoration(ctx, tx, event, payload, true)
	default:
		return false, nil
	}
}

func (p *ViewProjector) applyStart(ctx context.Context, tx pgx.Tx, event Event, payload inboxPayload) error {
	ref := viewRegistrationReference(payload)
	if ref == "" {
		return malformed("registration event carries no registration reference")
	}
	if p.reader == nil {
		return nil
	}
	snap, err := p.reader.RegistrationSnapshot(ctx, ref)
	if err != nil {
		return p.snapshotReadFailed(ctx, tx, ref, 0, fmt.Errorf("read registration snapshot for %s: %w", ref, err))
	}
	if snap.RegistrationReference == "" {
		snap.RegistrationReference = ref
	}
	if snap.RegistrationReference != ref {
		return p.snapshotReadFailed(ctx, tx, ref, 0,
			fmt.Errorf("registration snapshot for %s named %s", ref, snap.RegistrationReference))
	}
	now := p.clock.Now().UTC()
	cutoff := snapshotCutoff(snap, now)
	if snap.Eligibility == SnapshotMissingEvidence || snap.Facts == nil {
		return saveBootstrappingView(ctx, tx, ref, snap, cutoff)
	}
	view := viewFromSnapshot(ref, snap, cutoff)
	facts := snapshotFacts(view, snap, event.ID, event.Time, cutoff)
	if err := saveReadyView(ctx, tx, view, facts, now); err != nil {
		return err
	}
	if p.pack == nil {
		return nil
	}
	day, err := p.pack.LocalDay(now)
	if err != nil {
		return fmt.Errorf("derive obligations local day for %s: %w", ref, err)
	}
	err = ReconcileObligations(ctx, tx, ReconcileInput{
		View: view, Pack: p.pack, AsOf: day,
		LearnedOn:   learnedLocalDay(p.pack, event.Time, day),
		SourceEvent: event.ID, Actor: payload.Actor, Now: now,
	})
	if err != nil && !isRegistrationNotEligible(err) {
		return err
	}
	instruction := startInstructionFromViewEvent(event, payload, view, now)
	return recordInstructionComparison(ctx, tx, p.pack, instruction, event.ID, now)
}

func snapshotCutoff(snap Snapshot, now time.Time) time.Time {
	cutoff := snap.Cutoff
	if cutoff.IsZero() {
		cutoff = now
	}
	return cutoff.UTC().Truncate(time.Microsecond)
}

func (p *ViewProjector) snapshotReadFailed(ctx context.Context, tx pgx.Tx, ref string, requiredVersion int, cause error) error {
	_, found, err := loadRegistrationViewForUpdate(ctx, tx, ref)
	if err != nil {
		return err
	}
	if !found {
		return cause
	}
	return markViewStale(ctx, tx, ref, requiredVersion)
}

// applyDetailsApproved detects a gap in the registration's detail versions
// and otherwise refreshes the view from the snapshot at the event's recording
// instant.
func (p *ViewProjector) applyDetailsApproved(ctx context.Context, tx pgx.Tx, event Event, payload inboxPayload) error {
	ref := payload.RegistrationReference
	change := payload.DetailChange
	if ref == "" || change == nil {
		return nil
	}
	existing, found, err := loadRegistrationViewForUpdate(ctx, tx, ref)
	if err != nil || !found {
		return err
	}
	switch existing.ViewState {
	case ViewReady:
		if change.Version <= existing.DetailsVersion {
			return nil
		}
		if change.Version != existing.DetailsVersion+1 || change.CorrectsVersion != existing.DetailsVersion {
			return markViewStale(ctx, tx, ref, change.Version)
		}
		return p.refreshDetailsView(ctx, tx, existing, event, change.Version)
	case ViewStale:
		return p.refreshDetailsView(ctx, tx, existing, event, max(existing.DetailsVersion, change.Version))
	default:
		return nil
	}
}

func (p *ViewProjector) refreshDetailsView(ctx context.Context, tx pgx.Tx, existing RegistrationView, event Event, requiredVersion int) error {
	ref := existing.RegistrationReference
	if p.reader == nil {
		return markViewStale(ctx, tx, ref, requiredVersion)
	}
	snap, err := p.reader.RegistrationSnapshot(ctx, ref)
	if err != nil {
		return markViewStale(ctx, tx, ref, requiredVersion)
	}
	if snap.RegistrationReference == "" {
		snap.RegistrationReference = ref
	}
	if snap.RegistrationReference != ref {
		return markViewStale(ctx, tx, ref, requiredVersion)
	}
	now := p.clock.Now().UTC()
	cutoff := snapshotCutoff(snap, now)
	if snap.Eligibility == SnapshotMissingEvidence || snap.Facts == nil || snap.Facts.DetailsVersion < requiredVersion {
		return markViewStale(ctx, tx, ref, requiredVersion)
	}
	view := viewFromSnapshot(ref, snap, cutoff)
	if viewIsOlderThan(view, existing) {
		return markViewStale(ctx, tx, ref, requiredVersion)
	}
	return saveReadyView(ctx, tx, view, snapshotFacts(view, snap, event.ID, event.Time, cutoff), now)
}

func viewIsOlderThan(view, existing RegistrationView) bool {
	if view.DetailsVersion < existing.DetailsVersion || view.SourceRevision < existing.SourceRevision {
		return true
	}
	return !existing.SnapshotCutoff.IsZero() && view.SnapshotCutoff.Before(existing.SnapshotCutoff)
}

func markViewStale(ctx context.Context, tx pgx.Tx, ref string, requiredVersion int) error {
	_, err := tx.Exec(ctx,
		`UPDATE registration_view SET view_state = $2,
		 details_version = GREATEST(details_version, $3), revision = revision + 1
		 WHERE registration_reference = $1 AND (view_state <> $2 OR details_version < $3)`,
		ref, ViewStale, requiredVersion)
	if err != nil {
		return fmt.Errorf("mark registration view %s stale: %w", ref, err)
	}
	return nil
}

func viewRegistrationReference(payload inboxPayload) string {
	if payload.RegistrationReference != "" {
		return payload.RegistrationReference
	}
	return payload.Target
}

func viewFromSnapshot(ref string, snap Snapshot, cutoff time.Time) RegistrationView {
	facts := snap.Facts
	return RegistrationView{
		RegistrationReference: ref,
		TaxpayerReference:     snap.TaxpayerReference,
		TIN:                   snap.TIN,
		TaxType:               facts.TaxType,
		BranchReference:       facts.BranchReference,
		FIN:                   facts.FIN,
		Office:                snap.Office,
		Segment:               snap.Segment,
		OwnerPrincipal:        snap.OwnerPrincipal,
		ParentState:           facts.ParentState,
		State:                 facts.State,
		EffectiveStart:        facts.EffectiveStart,
		EffectiveEnd:          facts.EffectiveEnd,
		Frequency:             facts.Frequency,
		FiscalYearEnd:         snap.FiscalYearEnd,
		Dormant:               facts.Dormant,
		Exempt:                facts.Exempt,
		DetailsVersion:        facts.DetailsVersion,
		SourceRevision:        facts.Revision,
		SnapshotCutoff:        cutoff,
		ViewState:             ViewReady,
		Revision:              1,
	}
}

// RegistrationView is one stored Filing registration view row.
type RegistrationView struct {
	RegistrationReference string
	TaxpayerReference     string
	TIN                   string
	TaxType               string
	BranchReference       string
	FIN                   string
	Office                string
	Segment               string
	OwnerPrincipal        string
	ParentState           string
	State                 string
	EffectiveStart        string
	EffectiveEnd          string
	Frequency             string
	FrequencyStart        string
	FiscalYearEnd         string
	Dormant               bool
	Exempt                bool
	DetailsVersion        int
	SourceRevision        int
	SnapshotCutoff        time.Time
	// LearnedAt is when Filing first recorded facts for the registration,
	// taken from the earliest registration_view_fact row. Back periods are
	// measured against this day, not against the day a period is derived.
	LearnedAt time.Time
	ViewState string
	Revision  int
}

type viewContent struct {
	taxpayerReference string
	tin               string
	taxType           string
	branchReference   string
	fin               string
	office            string
	segment           string
	ownerPrincipal    string
	parentState       string
	state             string
	effectiveStart    string
	effectiveEnd      string
	frequency         string
	fiscalYearEnd     string
	dormant           bool
	exempt            bool
	detailsVersion    int
	sourceRevision    int
	viewState         string
}

func (v RegistrationView) content() viewContent {
	return viewContent{
		taxpayerReference: v.TaxpayerReference, tin: v.TIN, taxType: v.TaxType,
		branchReference: v.BranchReference, fin: v.FIN, office: v.Office,
		segment: v.Segment, ownerPrincipal: v.OwnerPrincipal,
		parentState: v.ParentState, state: v.State,
		effectiveStart: v.EffectiveStart, effectiveEnd: v.EffectiveEnd,
		frequency: v.Frequency, fiscalYearEnd: v.FiscalYearEnd,
		dormant: v.Dormant, exempt: v.Exempt, detailsVersion: v.DetailsVersion,
		sourceRevision: v.SourceRevision, viewState: v.ViewState,
	}
}

func (v RegistrationView) sameContent(other RegistrationView) bool {
	return v.content() == other.content()
}

const registrationViewColumns = `registration_reference, taxpayer_reference, tin, tax_type,
	branch_reference, fin, office, segment, owner_principal, parent_state, state,
	effective_start, effective_end, frequency, fiscal_year_end, dormant, exempt,
	details_version, source_revision, snapshot_cutoff, view_state, revision,
	(SELECT MIN(f.recorded_at) FROM registration_view_fact f
	 WHERE f.registration_reference = registration_view.registration_reference)`

func scanRegistrationView(row pgx.Row) (RegistrationView, error) {
	var v RegistrationView
	var cutoff, learnedAt *time.Time
	err := row.Scan(&v.RegistrationReference, &v.TaxpayerReference, &v.TIN, &v.TaxType,
		&v.BranchReference, &v.FIN, &v.Office, &v.Segment, &v.OwnerPrincipal, &v.ParentState,
		&v.State, &v.EffectiveStart, &v.EffectiveEnd, &v.Frequency, &v.FiscalYearEnd,
		&v.Dormant, &v.Exempt, &v.DetailsVersion, &v.SourceRevision, &cutoff, &v.ViewState,
		&v.Revision, &learnedAt)
	if err != nil {
		return RegistrationView{}, err
	}
	if cutoff != nil {
		v.SnapshotCutoff = cutoff.UTC()
	}
	if learnedAt != nil {
		v.LearnedAt = learnedAt.UTC()
	}
	return v, nil
}

func loadRegistrationViewForUpdate(ctx context.Context, tx pgx.Tx, ref string) (RegistrationView, bool, error) {
	v, err := scanRegistrationView(tx.QueryRow(ctx,
		`SELECT `+registrationViewColumns+` FROM registration_view WHERE registration_reference = $1 FOR UPDATE`, ref))
	if errors.Is(err, pgx.ErrNoRows) {
		return RegistrationView{}, false, nil
	}
	if err != nil {
		return RegistrationView{}, false, fmt.Errorf("load registration view %s: %w", ref, err)
	}
	if err := populateFrequencyStart(ctx, tx, &v); err != nil {
		return RegistrationView{}, false, err
	}
	return v, true, nil
}

func populateFrequencyStart(ctx context.Context, q ViewQueryer, view *RegistrationView) error {
	if view == nil || view.RegistrationReference == "" || view.Frequency == "" {
		return nil
	}
	var start string
	if err := q.QueryRow(ctx,
		`SELECT COALESCE(MAX(effective_from), '')
		 FROM registration_view_fact
		 WHERE registration_reference = $1 AND kind = $2
		   AND value->>'frequency' = $3`,
		view.RegistrationReference, FactFrequency, view.Frequency).Scan(&start); err != nil {
		return fmt.Errorf("load frequency start for %s: %w", view.RegistrationReference, err)
	}
	view.FrequencyStart = start
	return nil
}

func populateFrequencyStarts(ctx context.Context, q ViewQueryer, views []RegistrationView) error {
	for i := range views {
		if err := populateFrequencyStart(ctx, q, &views[i]); err != nil {
			return err
		}
	}
	return nil
}

func saveBootstrappingView(ctx context.Context, tx pgx.Tx, ref string, snap Snapshot, cutoff time.Time) error {
	existing, found, err := loadRegistrationViewForUpdate(ctx, tx, ref)
	if err != nil {
		return err
	}
	if found {
		if existing.ViewState != ViewBootstrapping {
			return nil
		}
		_, err = tx.Exec(ctx,
			`UPDATE registration_view SET snapshot_cutoff = $2, revision = revision + 1
			 WHERE registration_reference = $1`, ref, cutoff)
		if err != nil {
			return fmt.Errorf("update bootstrapping registration view %s: %w", ref, err)
		}
		return nil
	}
	var detailsVersion, sourceRevision int
	if snap.Facts != nil {
		detailsVersion, sourceRevision = snap.Facts.DetailsVersion, snap.Facts.Revision
	}
	_, err = tx.Exec(ctx,
		`INSERT INTO registration_view
		 (registration_reference, taxpayer_reference, tin, office, segment, owner_principal,
		  fiscal_year_end, details_version, source_revision, snapshot_cutoff, view_state, revision)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, 1)`,
		ref, snap.TaxpayerReference, snap.TIN, snap.Office, snap.Segment, snap.OwnerPrincipal,
		snap.FiscalYearEnd, detailsVersion, sourceRevision, cutoff, ViewBootstrapping)
	if err != nil {
		return fmt.Errorf("insert bootstrapping registration view %s: %w", ref, err)
	}
	return nil
}

func saveReadyView(ctx context.Context, tx pgx.Tx, view RegistrationView, facts []viewFact, now time.Time) error {
	existing, found, err := loadRegistrationViewForUpdate(ctx, tx, view.RegistrationReference)
	if err != nil {
		return err
	}
	if !found {
		_, err = tx.Exec(ctx,
			`INSERT INTO registration_view
			 (registration_reference, taxpayer_reference, tin, tax_type, branch_reference, fin,
			  office, segment, owner_principal, parent_state, state, effective_start,
			  effective_end, frequency, fiscal_year_end, dormant, exempt, details_version,
			  source_revision, snapshot_cutoff, view_state, revision)
			 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,1)`,
			view.RegistrationReference, view.TaxpayerReference, view.TIN, view.TaxType,
			view.BranchReference, view.FIN, view.Office, view.Segment, view.OwnerPrincipal,
			view.ParentState, view.State, view.EffectiveStart, view.EffectiveEnd,
			view.Frequency, view.FiscalYearEnd, view.Dormant, view.Exempt,
			view.DetailsVersion, view.SourceRevision, view.SnapshotCutoff, view.ViewState)
		if err != nil {
			return fmt.Errorf("insert registration view %s: %w", view.RegistrationReference, err)
		}
	} else {
		if viewIsOlderThan(view, existing) {
			return nil
		}
		revision := existing.Revision
		if !existing.sameContent(view) {
			revision++
		}
		_, err = tx.Exec(ctx,
			`UPDATE registration_view SET
			 taxpayer_reference=$2, tin=$3, tax_type=$4, branch_reference=$5, fin=$6,
			 office=$7, segment=$8, owner_principal=$9, parent_state=$10, state=$11,
			 effective_start=$12, effective_end=$13, frequency=$14, fiscal_year_end=$15,
			 dormant=$16, exempt=$17, details_version=$18, source_revision=$19,
			 snapshot_cutoff=$20, view_state=$21, revision=$22
			 WHERE registration_reference=$1`,
			view.RegistrationReference, view.TaxpayerReference, view.TIN, view.TaxType,
			view.BranchReference, view.FIN, view.Office, view.Segment, view.OwnerPrincipal,
			view.ParentState, view.State, view.EffectiveStart, view.EffectiveEnd,
			view.Frequency, view.FiscalYearEnd, view.Dormant, view.Exempt,
			view.DetailsVersion, view.SourceRevision, view.SnapshotCutoff, view.ViewState, revision)
		if err != nil {
			return fmt.Errorf("update registration view %s: %w", view.RegistrationReference, err)
		}
	}
	for _, fact := range facts {
		if err := appendFact(ctx, tx, view.RegistrationReference, fact, now); err != nil {
			return err
		}
	}
	return nil
}

type viewFact struct {
	Kind           string
	EffectiveFrom  string
	EffectiveUntil string
	Value          any
	SourceEvent    string
	RecordedAt     time.Time
}

type stateFactValue struct {
	ParentState string `json:"parent_state"`
	State       string `json:"state"`
}

type frequencyFactValue struct {
	Frequency string `json:"frequency"`
}

type yearEndFactValue struct {
	FiscalYearEnd string `json:"fiscal_year_end"`
}

type exemptionFactValue struct {
	Dormant bool `json:"dormant"`
	Exempt  bool `json:"exempt"`
}

type assignmentFactValue struct {
	Office         string `json:"office"`
	Segment        string `json:"segment"`
	OwnerPrincipal string `json:"owner_principal"`
	PartyReference string `json:"party_reference,omitempty"`
}

func snapshotFacts(view RegistrationView, snap Snapshot, sourceEvent string, eventTime, cutoff time.Time) []viewFact {
	day := snap.Date
	if day == "" {
		day = cutoff.Format(time.DateOnly)
	}
	effectiveFrom := snap.Facts.EffectiveStart
	if effectiveFrom == "" {
		effectiveFrom = day
	}
	effectiveUntil := snap.Facts.EffectiveEnd
	recordedAt := eventTime.UTC()
	if recordedAt.IsZero() {
		recordedAt = cutoff
	}
	return []viewFact{
		{
			Kind: FactState, EffectiveFrom: effectiveFrom, EffectiveUntil: effectiveUntil,
			Value:       stateFactValue{ParentState: view.ParentState, State: view.State},
			SourceEvent: sourceEvent, RecordedAt: recordedAt,
		},
		{
			Kind: FactFrequency, EffectiveFrom: effectiveFrom, EffectiveUntil: effectiveUntil,
			Value:       frequencyFactValue{Frequency: view.Frequency},
			SourceEvent: sourceEvent, RecordedAt: recordedAt,
		},
		{
			Kind: FactYearEnd, EffectiveFrom: effectiveFrom, EffectiveUntil: effectiveUntil,
			Value:       yearEndFactValue{FiscalYearEnd: view.FiscalYearEnd},
			SourceEvent: sourceEvent, RecordedAt: recordedAt,
		},
		{
			Kind: FactExemption, EffectiveFrom: effectiveFrom, EffectiveUntil: effectiveUntil,
			Value:       exemptionFactValue{Dormant: view.Dormant, Exempt: view.Exempt},
			SourceEvent: sourceEvent, RecordedAt: recordedAt,
		},
		{
			Kind: FactAssignment, EffectiveFrom: day,
			Value: assignmentFactValue{
				Office: view.Office, Segment: view.Segment,
				OwnerPrincipal: view.OwnerPrincipal, PartyReference: snap.PartyReference,
			},
			SourceEvent: sourceEvent, RecordedAt: recordedAt,
		},
	}
}

func appendFact(ctx context.Context, tx pgx.Tx, ref string, fact viewFact, fallbackRecordedAt time.Time) error {
	encoded, err := json.Marshal(fact.Value)
	if err != nil {
		return fmt.Errorf("encode %s registration fact: %w", fact.Kind, err)
	}
	recordedAt := fact.RecordedAt.UTC()
	if recordedAt.IsZero() {
		recordedAt = fallbackRecordedAt.UTC()
	}
	var latestID int64
	var same bool
	err = tx.QueryRow(ctx,
		`SELECT id, (value = $3::jsonb AND effective_from = $4 AND effective_until = $5)
		 FROM registration_view_fact
		 WHERE registration_reference = $1 AND kind = $2
		 ORDER BY id DESC LIMIT 1`,
		ref, fact.Kind, encoded, fact.EffectiveFrom, fact.EffectiveUntil).
		Scan(&latestID, &same)
	if errors.Is(err, pgx.ErrNoRows) {
		_, err = tx.Exec(ctx,
			`INSERT INTO registration_view_fact
			 (registration_reference, kind, effective_from, effective_until, value,
			  recorded_at, source_event)
			 VALUES ($1, $2, $3, $4, $5::jsonb, $6, $7)`,
			ref, fact.Kind, fact.EffectiveFrom, fact.EffectiveUntil, encoded,
			recordedAt, fact.SourceEvent)
		if err != nil {
			return fmt.Errorf("insert %s registration fact for %s: %w", fact.Kind, ref, err)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("read latest %s registration fact for %s: %w", fact.Kind, ref, err)
	}
	if same {
		return nil
	}
	_, err = tx.Exec(ctx,
		`INSERT INTO registration_view_fact
		 (registration_reference, kind, effective_from, effective_until, value,
		  recorded_at, source_event, supersedes)
		 VALUES ($1, $2, $3, $4, $5::jsonb, $6, $7, $8)`,
		ref, fact.Kind, fact.EffectiveFrom, fact.EffectiveUntil, encoded,
		recordedAt, fact.SourceEvent, latestID)
	if err != nil {
		return fmt.Errorf("insert %s registration fact for %s: %w", fact.Kind, ref, err)
	}
	return nil
}

func (p *ViewProjector) applyAssignment(ctx context.Context, tx pgx.Tx, event Event, payload inboxPayload) error {
	rows, err := assignmentViews(ctx, tx, payload)
	if err != nil {
		return err
	}
	if len(rows) == 0 {
		return nil
	}
	now := p.clock.Now().UTC()
	effectiveFrom := payload.EffectiveDate
	for _, row := range rows {
		if row.viewState == ViewStale {
			updated, err := p.restoreStaleViewOnEvent(ctx, tx, row.reference, event)
			if err != nil {
				return err
			}
			row.office, row.segment, row.owner, row.viewState = updated.Office, updated.Segment, updated.OwnerPrincipal, updated.ViewState
		}
		if err := p.applyAssignmentRow(ctx, tx, event.ID, payload, effectiveFrom, now, row); err != nil {
			return err
		}
	}
	return nil
}

func (p *ViewProjector) applyAssignmentRow(ctx context.Context, tx pgx.Tx, eventID string,
	payload inboxPayload, effectiveFrom string, now time.Time, row assignmentView) error {
	office, segment := row.office, row.segment
	if payload.Office != "" {
		office = payload.Office
	}
	if payload.Segment != "" {
		segment = payload.Segment
	}
	if office == row.office && segment == row.segment {
		return nil
	}
	_, err := tx.Exec(ctx,
		`UPDATE registration_view SET office = $2, segment = $3, revision = revision + 1
		 WHERE registration_reference = $1`, row.reference, office, segment)
	if err != nil {
		return fmt.Errorf("update assignment on registration view %s: %w", row.reference, err)
	}
	partyReference := row.partyReference
	if partyReference == "" {
		partyReference, err = latestAssignmentParty(ctx, tx, row.reference)
		if err != nil {
			return err
		}
	}
	fact := viewFact{
		Kind:          FactAssignment,
		EffectiveFrom: effectiveFrom,
		Value: assignmentFactValue{
			Office: office, Segment: segment,
			OwnerPrincipal: row.owner, PartyReference: partyReference,
		},
		SourceEvent: eventID,
		RecordedAt:  now,
	}
	return appendFact(ctx, tx, row.reference, fact, now)
}

type assignmentView struct {
	reference      string
	office         string
	segment        string
	owner          string
	partyReference string
	viewState      string
}

func assignmentViews(ctx context.Context, tx pgx.Tx, payload inboxPayload) ([]assignmentView, error) {
	base := `SELECT registration_reference, office, segment, owner_principal,
		COALESCE((SELECT f.value->>'party_reference' FROM registration_view_fact f
		 WHERE f.registration_reference = registration_view.registration_reference
		   AND f.kind = 'assignment' ORDER BY f.id DESC LIMIT 1), ''), view_state
		FROM registration_view WHERE `
	var rows pgx.Rows
	var err error
	switch {
	case payload.RegistrationReference != "":
		rows, err = tx.Query(ctx, base+`registration_reference = $1 ORDER BY registration_reference FOR UPDATE`,
			payload.RegistrationReference)
	case payload.TaxpayerReference != "":
		rows, err = tx.Query(ctx, base+`taxpayer_reference = $1 ORDER BY registration_reference FOR UPDATE`,
			payload.TaxpayerReference)
	case payload.Target != "":
		rows, err = tx.Query(ctx, base+`(registration_reference = $1 OR taxpayer_reference = $1 OR EXISTS (
				SELECT 1 FROM registration_view_fact f
				WHERE f.registration_reference = registration_view.registration_reference
				  AND f.kind = $2 AND f.value->>'party_reference' = $1))
			ORDER BY registration_reference FOR UPDATE`, payload.Target, FactAssignment)
	default:
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("find registration views for assignment: %w", err)
	}
	defer rows.Close()
	var out []assignmentView
	for rows.Next() {
		var row assignmentView
		if err := rows.Scan(&row.reference, &row.office, &row.segment, &row.owner, &row.partyReference, &row.viewState); err != nil {
			return nil, fmt.Errorf("scan assignment registration view: %w", err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate assignment registration views: %w", err)
	}
	return out, nil
}

func (p *ViewProjector) applyAccountBound(ctx context.Context, tx pgx.Tx, event Event, payload inboxPayload) error {
	owner := payload.OwnerPrincipal
	if owner == "" {
		owner = payload.Actor
	}
	if owner == "" {
		return nil
	}
	rows, err := accountBoundViews(ctx, tx, payload)
	if err != nil {
		return err
	}
	now := p.clock.Now().UTC()
	effectiveFrom := accountBoundEffectiveDay(payload.EffectiveDate, event.Time, now)
	for _, row := range rows {
		if row.viewState == ViewStale {
			updated, err := p.restoreStaleViewOnEvent(ctx, tx, row.reference, event)
			if err != nil {
				return err
			}
			row.owner, row.office, row.segment, row.viewState = updated.OwnerPrincipal, updated.Office, updated.Segment, updated.ViewState
		}
		if err := applyAccountBoundRow(ctx, tx, event.ID, owner, effectiveFrom, now, row); err != nil {
			return err
		}
	}
	return nil
}

func (p *ViewProjector) restoreStaleViewOnEvent(ctx context.Context, tx pgx.Tx, ref string, event Event) (RegistrationView, error) {
	existing, found, err := loadRegistrationViewForUpdate(ctx, tx, ref)
	if err != nil || !found || p.reader == nil {
		return existing, err
	}
	snap, err := p.reader.RegistrationSnapshot(ctx, ref)
	if err != nil {
		return existing, fmt.Errorf("read registration snapshot for %s: %w", ref, err)
	}
	if snap.RegistrationReference == "" {
		snap.RegistrationReference = ref
	}
	if snap.RegistrationReference != ref {
		return existing, fmt.Errorf("registration snapshot for %s named %s", ref, snap.RegistrationReference)
	}
	now := p.clock.Now().UTC()
	cutoff := snapshotCutoff(snap, now)
	if snap.Eligibility == SnapshotMissingEvidence || snap.Facts == nil || snap.Facts.DetailsVersion < existing.DetailsVersion {
		return existing, nil
	}
	view := viewFromSnapshot(ref, snap, cutoff)
	if viewIsOlderThan(view, existing) {
		return existing, nil
	}
	if err := saveReadyView(ctx, tx, view, snapshotFacts(view, snap, event.ID, event.Time, cutoff), now); err != nil {
		return existing, err
	}
	refreshed, found, err := loadRegistrationViewForUpdate(ctx, tx, ref)
	if err != nil || !found {
		return existing, err
	}
	return refreshed, nil
}

func accountBoundEffectiveDay(effectiveDate string, eventTime, now time.Time) string {
	if validDay(effectiveDate) {
		return effectiveDate
	}
	at := eventTime.UTC()
	if at.IsZero() {
		at = now
	}
	return at.Format(time.DateOnly)
}

func applyAccountBoundRow(ctx context.Context, tx pgx.Tx, eventID, owner, effectiveFrom string, now time.Time, row accountBoundView) error {
	if row.owner == owner {
		return nil
	}
	_, err := tx.Exec(ctx,
		`UPDATE registration_view SET owner_principal = $2, revision = revision + 1
		 WHERE registration_reference = $1`, row.reference, owner)
	if err != nil {
		return fmt.Errorf("update owner on registration view %s: %w", row.reference, err)
	}
	partyReference, err := latestAssignmentParty(ctx, tx, row.reference)
	if err != nil {
		return err
	}
	if partyReference == "" {
		partyReference = row.partyReference
	}
	fact := viewFact{
		Kind:          FactAssignment,
		EffectiveFrom: effectiveFrom,
		Value: assignmentFactValue{
			Office: row.office, Segment: row.segment,
			OwnerPrincipal: owner, PartyReference: partyReference,
		},
		SourceEvent: eventID,
		RecordedAt:  now,
	}
	return appendFact(ctx, tx, row.reference, fact, now)
}

type accountBoundView struct {
	reference      string
	owner          string
	office         string
	segment        string
	partyReference string
	viewState      string
}

func accountBoundViews(ctx context.Context, tx pgx.Tx, payload inboxPayload) ([]accountBoundView, error) {
	base := `SELECT registration_reference, owner_principal, office, segment,
		COALESCE((SELECT f.value->>'party_reference' FROM registration_view_fact f
		 WHERE f.registration_reference = registration_view.registration_reference
		   AND f.kind = 'assignment' ORDER BY f.id DESC LIMIT 1), ''), view_state
		FROM registration_view WHERE `
	var rows pgx.Rows
	var err error
	switch {
	case payload.RegistrationReference != "":
		rows, err = tx.Query(ctx, base+`registration_reference = $1 ORDER BY registration_reference FOR UPDATE`,
			payload.RegistrationReference)
	case payload.TaxpayerReference != "":
		rows, err = tx.Query(ctx, base+`taxpayer_reference = $1 ORDER BY registration_reference FOR UPDATE`,
			payload.TaxpayerReference)
	case payload.Target != "":
		rows, err = tx.Query(ctx, base+`(registration_reference = $1 OR taxpayer_reference = $1 OR EXISTS (
				SELECT 1 FROM registration_view_fact f
				WHERE f.registration_reference = registration_view.registration_reference
				  AND f.kind = $2 AND f.value->>'party_reference' = $1))
			ORDER BY registration_reference FOR UPDATE`, payload.Target, FactAssignment)
	default:
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("find registration views for account bound: %w", err)
	}
	defer rows.Close()
	var out []accountBoundView
	for rows.Next() {
		var row accountBoundView
		if err := rows.Scan(&row.reference, &row.owner, &row.office, &row.segment, &row.partyReference, &row.viewState); err != nil {
			return nil, fmt.Errorf("scan account bound registration view: %w", err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate account bound registration views: %w", err)
	}
	return out, nil
}

func latestAssignmentParty(ctx context.Context, tx pgx.Tx, ref string) (string, error) {
	var party string
	err := tx.QueryRow(ctx,
		`SELECT COALESCE(value->>'party_reference', '')
		 FROM registration_view_fact
		 WHERE registration_reference = $1 AND kind = $2
		 ORDER BY id DESC LIMIT 1`, ref, FactAssignment).Scan(&party)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read latest assignment fact for %s: %w", ref, err)
	}
	return party, nil
}

// ViewReceiver buffers deliveries that arrive while a snapshot read is in
// progress. The first snapshot event owns the read; later events wait in the
// buffer and are applied in arrival order once the read commits.
type ViewReceiver struct {
	inbox    *Inbox
	mu       sync.Mutex
	busy     bool
	buffered []Event
}

// NewViewReceiver returns a receiver that buffers events during snapshot
// loads and delegates every validated event to the idempotent inbox.
func NewViewReceiver(inbox *Inbox) *ViewReceiver {
	return &ViewReceiver{inbox: inbox}
}

// Receive validates one delivery, buffering it while a first snapshot read is
// loading and otherwise applying it through the inbox.
func (r *ViewReceiver) Receive(ctx context.Context, destination string, event Event) error {
	if r == nil || r.inbox == nil {
		return fmt.Errorf("filing inbox unavailable")
	}
	if err := validateDelivery(destination, event); err != nil {
		return err
	}
	r.mu.Lock()
	if r.busy {
		r.buffered = append(r.buffered, event)
		r.mu.Unlock()
		return nil
	}
	if !startsSnapshotRead(event.Type) {
		r.mu.Unlock()
		return r.inbox.Receive(ctx, destination, event)
	}
	r.busy = true
	r.mu.Unlock()
	err := r.inbox.Receive(ctx, destination, event)
	drainErr := r.drainBuffered(ctx, destination)
	if err != nil {
		return err
	}
	return drainErr
}

func startsSnapshotRead(eventType string) bool {
	return eventType == EventTypeFilingRegistrationStart ||
		eventType == EventTypeTypeRegistrationActivated
}

func (r *ViewReceiver) drainBuffered(ctx context.Context, destination string) error {
	var firstErr error
	for {
		r.mu.Lock()
		if len(r.buffered) == 0 {
			r.busy = false
			r.mu.Unlock()
			return firstErr
		}
		batch := r.buffered
		r.buffered = nil
		r.mu.Unlock()
		for _, event := range batch {
			if err := r.inbox.Receive(ctx, destination, event); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}
}
