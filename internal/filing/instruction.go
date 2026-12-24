package filing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// CloudEvents types of the registry's version 1 Filing instructions.
const (
	EventTypeFilingResumption = "io.civiclevy.registry.filing_resumption"
	EventTypeYearEndChange    = "io.civiclevy.registry.year_end_change"
	EventTypePause            = "io.civiclevy.registry.pause"
	EventTypeTruncate         = "io.civiclevy.registry.truncate"
	EventTypeRestore          = "io.civiclevy.registry.restore"
	EventTypeStubPeriod       = "io.civiclevy.registry.stub_period"
)

const instructionRegistryPrefix = "io.civiclevy.registry."

type rawInstruction struct {
	SchemaID              string                 `json:"schema_id"`
	SchemaVersion         int                    `json:"schema_version"`
	Action                string                 `json:"action"`
	Instruction           string                 `json:"instruction"`
	Reference             string                 `json:"reference"`
	CaseReference         string                 `json:"case_reference"`
	Registration          string                 `json:"registration"`
	RegistrationReference string                 `json:"registration_reference"`
	RegistrationID        string                 `json:"target"`
	Taxpayer              string                 `json:"taxpayer"`
	TaxpayerReference     string                 `json:"taxpayer_reference"`
	TaxType               string                 `json:"tax_type"`
	EffectiveDate         string                 `json:"effective_date"`
	FilingCadence         string                 `json:"filing_cadence"`
	FiscalYearStart       string                 `json:"fiscal_year_start"`
	DueIntervalDays       int                    `json:"due_interval_days"`
	CreatedAt             time.Time              `json:"created_at"`
	PreviousYearEnd       string                 `json:"previous_year_end"`
	NewYearEnd            string                 `json:"new_year_end"`
	TransitionalPeriod    *rawYearEndPeriod      `json:"transitional_period"`
	Targets               []rawInstructionTarget `json:"targets"`
	Amendment             string                 `json:"amendment"`
	TaxpayerRevision      int                    `json:"taxpayer_revision"`
	EventID               string                 `json:"event_id"`
	Payload               json.RawMessage        `json:"payload"`
}

type rawYearEndPeriod struct {
	Start  string `json:"start"`
	End    string `json:"end"`
	Months int    `json:"months"`
}

type rawInstructionTarget struct {
	Registration      string `json:"registration"`
	TaxType           string `json:"tax_type"`
	Frequency         string `json:"frequency"`
	Obligation        string `json:"obligation"`
	FinalPeriodStart  string `json:"final_period_start"`
	FinalPeriodEnd    string `json:"final_period_end"`
	OriginalPeriodEnd string `json:"original_period_end"`
	PeriodStart       string `json:"period_start"`
	PeriodEnd         string `json:"period_end"`
	DueDate           string `json:"due_date"`
}

// InstructionReceiver consumes the registry's version 1 instructions and
// records what each says against Filing's derivation from registration facts.
type InstructionReceiver struct {
	store InboxStore
	clock clock.Clock
	pack  *countrypack.Pack
}

// NewInstructionReceiver builds an instruction receiver over store.
func NewInstructionReceiver(st InboxStore, c clock.Clock, pack *countrypack.Pack) *InstructionReceiver {
	if c == nil {
		c = clock.RealClock{}
	}
	return &InstructionReceiver{store: st, clock: c, pack: pack}
}

// Receive validates one instruction delivery and records its comparisons once.
func (r *InstructionReceiver) Receive(ctx context.Context, destination string, event Event) error {
	if destination != "" && destination != Destination {
		return fmt.Errorf("filing instruction receiver received delivery for destination %q", destination)
	}
	if r == nil || r.store == nil {
		return fmt.Errorf("filing instruction receiver store unavailable")
	}
	instructions, err := parseInstructionEvent(event)
	if err != nil {
		return err
	}
	now := r.clock.Now().UTC()
	err = r.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		for _, instr := range instructions {
			if err := recordInstructionComparison(ctx, tx, r.pack, instr, event.ID, now); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("receive filing instruction %s: %w", event.ID, err)
	}
	return nil
}

func parseInstructionEvent(event Event) ([]Instruction, error) {
	if len(event.Data) == 0 {
		return nil, malformed("instruction payload is empty")
	}
	var raw rawInstruction
	if err := json.Unmarshal(event.Data, &raw); err != nil {
		return nil, malformed("decode instruction payload: %v", err)
	}
	if err := validateInstructionVersion(raw); err != nil {
		return nil, err
	}
	kind := instructionKindFromEvent(event, raw)
	if kind == "" {
		return nil, unknownInstructionVersion("unknown instruction kind in %s", event.Type)
	}
	if err := validateInstructionSchema(kind, raw); err != nil {
		return nil, err
	}
	return buildInstructions(kind, event, raw)
}

func validateInstructionVersion(raw rawInstruction) error {
	if raw.SchemaVersion != 0 && raw.SchemaVersion != 1 {
		return unknownInstructionVersion("instruction schema %q version %d", raw.SchemaID, raw.SchemaVersion)
	}
	if raw.SchemaID == "" && raw.SchemaVersion != 0 {
		return malformed("instruction version %d has no schema id", raw.SchemaVersion)
	}
	if raw.SchemaID != "" && raw.SchemaVersion == 0 {
		return malformed("instruction schema %q has no version", raw.SchemaID)
	}
	return nil
}

func unknownInstructionVersion(format string, args ...any) error {
	return fmt.Errorf("%w: %s", domain.ErrUnknownVersion, fmt.Sprintf(format, args...))
}

func instructionKindFromEvent(event Event, raw rawInstruction) string {
	if kind := normalizeInstructionKind(raw.Instruction); kind != "" {
		return kind
	}
	if kind := normalizeInstructionKind(raw.Action); kind != "" {
		return kind
	}
	suffix, found := strings.CutPrefix(event.Type, instructionRegistryPrefix)
	if !found {
		return ""
	}
	return normalizeInstructionKind(suffix)
}

func normalizeInstructionKind(value string) string {
	switch value {
	case "start", "filing_registration_start", "type_registration_activated":
		return InstructionStart
	case "pause":
		return InstructionPause
	case "resume", "filing_resumption":
		return InstructionResume
	case "truncate":
		return InstructionTruncate
	case "restore":
		return InstructionRestore
	case "year_end", "year_end_change", "YearEndRequest":
		return InstructionYearEnd
	case "stub", "stub_period", "StubPeriod":
		return InstructionStub
	default:
		return ""
	}
}

func validateInstructionSchema(kind string, raw rawInstruction) error {
	schema := raw.SchemaID
	if schema == "" {
		return nil
	}
	want := instructionSchema(kind)
	switch schema {
	case "TransitionData":
		if kind != InstructionStart && kind != InstructionResume && kind != InstructionYearEnd {
			return malformed("instruction kind %q cannot use schema %q", kind, schema)
		}
	case "Request":
		if kind != InstructionYearEnd {
			return malformed("instruction kind %q cannot use schema %q", kind, schema)
		}
	case want:
	default:
		return unknownInstructionVersion("unknown instruction schema %q", schema)
	}
	return nil
}

func instructionSchema(kind string) string {
	switch kind {
	case InstructionStart:
		return "RegistrationStart"
	case InstructionPause:
		return "Pause"
	case InstructionResume:
		return "Resumption"
	case InstructionTruncate:
		return "FinalPeriod"
	case InstructionRestore:
		return "Restore"
	case InstructionYearEnd:
		return "YearEndRequest"
	case InstructionStub:
		return "StubPeriod"
	default:
		return ""
	}
}

func buildInstructions(kind string, event Event, raw rawInstruction) ([]Instruction, error) {
	switch kind {
	case InstructionStart:
		instr, err := buildStartInstruction(event, raw)
		if err != nil {
			return nil, err
		}
		return []Instruction{instr}, nil
	case InstructionPause:
		instr, err := buildPauseInstruction(event, raw)
		if err != nil {
			return nil, err
		}
		return []Instruction{instr}, nil
	case InstructionResume:
		instr, err := buildResumeInstruction(event, raw)
		if err != nil {
			return nil, err
		}
		return []Instruction{instr}, nil
	case InstructionTruncate:
		instr, err := buildTruncateInstruction(event, raw)
		if err != nil {
			return nil, err
		}
		return []Instruction{instr}, nil
	case InstructionRestore:
		instr, err := buildRestoreInstruction(event, raw)
		if err != nil {
			return nil, err
		}
		return []Instruction{instr}, nil
	case InstructionYearEnd:
		return buildYearEndInstructions(event, raw)
	case InstructionStub:
		instr, err := buildStubInstruction(event, raw)
		if err != nil {
			return nil, err
		}
		return []Instruction{instr}, nil
	default:
		return nil, unknownInstructionVersion("unknown instruction kind %q", kind)
	}
}

func buildStartInstruction(event Event, raw rawInstruction) (Instruction, error) {
	ref := firstNonEmpty(raw.RegistrationReference, raw.Registration, raw.RegistrationID, raw.TaxpayerReference, event.Subject)
	if raw.Action == "filing_registration_start" || event.Type == EventTypeFilingRegistrationStart {
		if ref == "" || firstNonEmpty(raw.RegistrationReference, raw.Registration, raw.RegistrationID) == "" ||
			!validDay(raw.EffectiveDate) || raw.TaxType == "" {
			return Instruction{}, malformed("filing registration start is missing required fields")
		}
	}
	if ref == "" && raw.EffectiveDate == "" {
		return Instruction{}, malformed("filing registration start is missing registration reference")
	}
	if raw.EffectiveDate != "" && !validDay(raw.EffectiveDate) {
		return Instruction{}, malformed("invalid start effective date %q", raw.EffectiveDate)
	}
	return Instruction{
		Kind:                  InstructionStart,
		Reference:             firstNonEmpty(event.ID, raw.Reference),
		RegistrationReference: firstNonEmpty(raw.RegistrationReference, raw.Registration, raw.RegistrationID),
		TaxpayerReference:     firstNonEmpty(raw.TaxpayerReference, raw.Taxpayer),
		TaxType:               raw.TaxType,
		EffectiveDate:         raw.EffectiveDate,
		Frequency:             raw.FilingCadence,
		FiscalYearStart:       raw.FiscalYearStart,
		Time:                  eventTime(event.Time, raw.CreatedAt),
	}, nil
}

func buildPauseInstruction(event Event, raw rawInstruction) (Instruction, error) {
	if raw.Reference == "" || raw.CaseReference == "" || firstNonEmpty(raw.Registration, raw.RegistrationReference) == "" ||
		firstNonEmpty(raw.Taxpayer, raw.TaxpayerReference) == "" || raw.TaxType == "" || raw.Instruction != "pause" ||
		raw.CreatedAt.IsZero() {
		return Instruction{}, malformed("filing pause instruction is missing required fields")
	}
	if raw.EffectiveDate != "" && !validDay(raw.EffectiveDate) {
		return Instruction{}, malformed("invalid pause effective date %q", raw.EffectiveDate)
	}
	return Instruction{
		Kind:                  InstructionPause,
		Reference:             raw.Reference,
		RegistrationReference: firstNonEmpty(raw.Registration, raw.RegistrationReference),
		TaxpayerReference:     firstNonEmpty(raw.Taxpayer, raw.TaxpayerReference),
		TaxType:               raw.TaxType,
		EffectiveDate:         raw.EffectiveDate,
		Time:                  eventTime(event.Time, raw.CreatedAt),
	}, nil
}

func buildResumeInstruction(event Event, raw rawInstruction) (Instruction, error) {
	ref := firstNonEmpty(raw.RegistrationReference, raw.Registration, raw.RegistrationID)
	if ref == "" || raw.TaxType == "" || !validDay(raw.EffectiveDate) {
		return Instruction{}, malformed("filing resumption instruction is missing required fields")
	}
	return Instruction{
		Kind:                  InstructionResume,
		Reference:             firstNonEmpty(event.ID, raw.Reference),
		RegistrationReference: ref,
		TaxpayerReference:     firstNonEmpty(raw.TaxpayerReference, raw.Taxpayer),
		TaxType:               raw.TaxType,
		EffectiveDate:         raw.EffectiveDate,
		Time:                  eventTime(event.Time, raw.CreatedAt),
	}, nil
}

func buildTruncateInstruction(event Event, raw rawInstruction) (Instruction, error) {
	if raw.Reference == "" || raw.CaseReference == "" || raw.Taxpayer == "" || !validDay(raw.EffectiveDate) ||
		raw.Instruction != "truncate" || raw.CreatedAt.IsZero() || raw.Targets == nil {
		return Instruction{}, malformed("filing truncate instruction is missing required fields")
	}
	targets, err := parseTruncateTargets(raw.Targets)
	if err != nil {
		return Instruction{}, err
	}
	return Instruction{
		Kind:              InstructionTruncate,
		Reference:         raw.Reference,
		TaxpayerReference: raw.Taxpayer,
		EffectiveDate:     raw.EffectiveDate,
		DueIntervalDays:   raw.DueIntervalDays,
		Targets:           targets,
		Time:              eventTime(event.Time, raw.CreatedAt),
	}, nil
}

func parseTruncateTargets(rawTargets []rawInstructionTarget) ([]instructionTarget, error) {
	targets := make([]instructionTarget, 0, len(rawTargets))
	for _, target := range rawTargets {
		if target.Registration == "" || target.TaxType == "" || !validDay(target.FinalPeriodStart) ||
			!validDay(target.FinalPeriodEnd) || !validDay(target.DueDate) ||
			target.FinalPeriodEnd < target.FinalPeriodStart {
			return nil, malformed("filing truncate target has invalid required fields")
		}
		if target.OriginalPeriodEnd != "" && !validDay(target.OriginalPeriodEnd) {
			return nil, malformed("filing truncate target has invalid original period end")
		}
		targets = append(targets, instructionTarget{
			Registration: target.Registration,
			TaxType:      target.TaxType,
			Frequency:    target.Frequency,
			PeriodStart:  target.FinalPeriodStart,
			PeriodEnd:    target.FinalPeriodEnd,
			DueDate:      target.DueDate,
		})
	}
	return targets, nil
}

func buildRestoreInstruction(event Event, raw rawInstruction) (Instruction, error) {
	if raw.Reference == "" || raw.CaseReference == "" || raw.Taxpayer == "" || !validDay(raw.EffectiveDate) ||
		raw.Instruction != "restore" || raw.CreatedAt.IsZero() || raw.Targets == nil {
		return Instruction{}, malformed("filing restore instruction is missing required fields")
	}
	targets, err := parseRestoreTargets(raw.Targets)
	if err != nil {
		return Instruction{}, err
	}
	registration := ""
	if len(targets) > 0 {
		registration = targets[0].Registration
	}
	return Instruction{
		Kind:                  InstructionRestore,
		Reference:             raw.Reference,
		RegistrationReference: registration,
		TaxpayerReference:     raw.Taxpayer,
		EffectiveDate:         raw.EffectiveDate,
		Targets:               targets,
		Time:                  eventTime(event.Time, raw.CreatedAt),
	}, nil
}

func parseRestoreTargets(rawTargets []rawInstructionTarget) ([]instructionTarget, error) {
	targets := make([]instructionTarget, 0, len(rawTargets))
	for _, target := range rawTargets {
		if target.Registration == "" || target.TaxType == "" || !validDay(target.PeriodStart) ||
			!validDay(target.PeriodEnd) || target.PeriodEnd < target.PeriodStart {
			return nil, malformed("filing restore target has invalid required fields")
		}
		targets = append(targets, instructionTarget{
			Registration: target.Registration,
			TaxType:      target.TaxType,
			Frequency:    target.Frequency,
			PeriodStart:  target.PeriodStart,
			PeriodEnd:    target.PeriodEnd,
		})
	}
	return targets, nil
}

func buildStubInstruction(event Event, raw rawInstruction) (Instruction, error) {
	if raw.Reference == "" || raw.EventID == "" || raw.Amendment == "" || raw.Taxpayer == "" ||
		!validYearEnd(raw.PreviousYearEnd) || !validYearEnd(raw.NewYearEnd) ||
		raw.TaxpayerRevision < 1 || raw.Instruction != "stub_period" || raw.CreatedAt.IsZero() {
		return Instruction{}, malformed("filing stub period instruction is missing required fields")
	}
	transitional, err := parseTransitionalPeriod(raw.TransitionalPeriod)
	if err != nil {
		return Instruction{}, err
	}
	return Instruction{
		Kind:              InstructionStub,
		Reference:         raw.Reference,
		TaxpayerReference: raw.Taxpayer,
		PreviousYearEnd:   raw.PreviousYearEnd,
		NewYearEnd:        raw.NewYearEnd,
		EffectiveDate:     raw.EffectiveDate,
		Transitional:      transitional,
		Time:              eventTime(event.Time, raw.CreatedAt),
	}, nil
}

func buildYearEndInstructions(event Event, raw rawInstruction) ([]Instruction, error) {
	var nested rawYearEndPayload
	if len(raw.Payload) > 0 {
		if err := json.Unmarshal(raw.Payload, &nested); err != nil {
			return nil, malformed("decode year end payload: %v", err)
		}
	}
	previous := firstNonEmpty(raw.PreviousYearEnd, nested.PreviousYearEnd)
	next := firstNonEmpty(raw.NewYearEnd, nested.NewYearEnd)
	taxpayer := firstNonEmpty(raw.TaxpayerReference, raw.Taxpayer)
	if taxpayer == "" || !validYearEnd(previous) || !validYearEnd(next) {
		return nil, malformed("filing year end instruction is missing required fields")
	}
	ref := firstNonEmpty(raw.Reference, event.ID, raw.Action)
	if ref == "" {
		return nil, malformed("filing year end instruction has no reference")
	}
	transitional, err := parseTransitionalPeriod(raw.TransitionalPeriod)
	if err != nil {
		return nil, err
	}
	base := Instruction{
		Kind:              InstructionYearEnd,
		Reference:         ref,
		TaxpayerReference: taxpayer,
		PreviousYearEnd:   previous,
		NewYearEnd:        next,
		EffectiveDate:     raw.EffectiveDate,
		Transitional:      transitional,
		Time:              eventTime(event.Time, raw.CreatedAt),
	}
	if transitional == nil {
		return []Instruction{base}, nil
	}
	instructions := []Instruction{base}
	stub := base
	stub.Kind = InstructionStub
	instructions = append(instructions, stub)
	return instructions, nil
}

type rawYearEndPayload struct {
	PreviousYearEnd string `json:"previous_year_end"`
	NewYearEnd      string `json:"new_year_end"`
}

func parseTransitionalPeriod(raw *rawYearEndPeriod) (*ComparisonPeriod, error) {
	if raw == nil {
		return nil, nil
	}
	if !validDay(raw.Start) || !validDay(raw.End) || raw.End < raw.Start || raw.Months < 1 {
		return nil, malformed("filing transitional period is invalid")
	}
	return &ComparisonPeriod{Start: raw.Start, End: raw.End}, nil
}

func validYearEnd(value string) bool {
	if len(value) != 5 {
		return false
	}
	parsed, err := time.Parse("01-02", value)
	return err == nil && parsed.Format("01-02") == value
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func eventTime(event, payload time.Time) time.Time {
	if !payload.IsZero() {
		return payload.UTC()
	}
	if !event.IsZero() {
		return event.UTC()
	}
	return time.Time{}
}

func startInstructionFromViewEvent(event Event, payload inboxPayload, view RegistrationView, now time.Time) Instruction {
	return Instruction{
		Kind:                  InstructionStart,
		Reference:             event.ID,
		RegistrationReference: view.RegistrationReference,
		TaxpayerReference:     firstNonEmpty(payload.TaxpayerReference, view.TaxpayerReference),
		TaxType:               firstNonEmpty(payload.TaxType, view.TaxType),
		EffectiveDate:         firstNonEmpty(payload.EffectiveDate, view.EffectiveStart),
		Frequency:             firstNonEmpty(payload.FilingCadence, view.Frequency),
		FiscalYearStart:       payload.FiscalYearStart,
		Time:                  eventTime(event.Time, now),
	}
}

func recordInstructionComparison(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack,
	instr Instruction, sourceEvent string, now time.Time,
) error {
	facts, err := loadInstructionFacts(ctx, tx, instr)
	if err != nil {
		return err
	}
	asOf := now.Format(time.DateOnly)
	if pack != nil {
		if day, dayErr := pack.LocalDay(now); dayErr == nil {
			asOf = day
		}
	}
	instructionPeriods, derivedPeriods, result, err := compareInstruction(instr, facts, pack, asOf)
	if err != nil {
		return fmt.Errorf("compare %s instruction %s: %w", instr.Kind, instr.Reference, err)
	}
	encodedInstruction, err := json.Marshal(instructionPeriods)
	if err != nil {
		return fmt.Errorf("encode instruction periods: %w", err)
	}
	encodedDerived, err := json.Marshal(derivedPeriods)
	if err != nil {
		return fmt.Errorf("encode derived periods: %w", err)
	}
	registration := instr.RegistrationReference
	if registration == "" && facts.hasView {
		registration = facts.view.RegistrationReference
	}
	_, err = tx.Exec(ctx,
		`INSERT INTO derivation_comparison
		 (instruction_kind, instruction_reference, registration_reference,
		  instruction_periods, derived_periods, result, source_event, recorded_at)
		 VALUES ($1, $2, $3, $4::jsonb, $5::jsonb, $6, $7, $8)
		 ON CONFLICT (instruction_kind, instruction_reference) DO NOTHING`,
		instr.Kind, instr.Reference, registration, encodedInstruction, encodedDerived,
		result, sourceEvent, now.UTC(),
	)
	if err != nil {
		return fmt.Errorf("record derivation comparison for %s %s: %w", instr.Kind, instr.Reference, err)
	}
	return nil
}

func loadInstructionFacts(ctx context.Context, tx pgx.Tx, instr Instruction) (instructionFacts, error) {
	var facts instructionFacts
	var err error
	if instr.RegistrationReference != "" {
		facts.view, facts.hasView, err = loadViewByReference(ctx, tx, instr.RegistrationReference)
	} else if instr.TaxpayerReference != "" {
		facts.view, facts.hasView, err = loadViewByTaxpayer(ctx, tx, instr.TaxpayerReference)
	}
	if err != nil {
		return instructionFacts{}, err
	}
	if facts.hasView {
		facts.activeDay, facts.suspendedDay, err = loadStateFactDays(ctx, tx, facts.view.RegistrationReference)
		if err != nil {
			return instructionFacts{}, err
		}
	}
	return facts, nil
}

func loadViewByReference(ctx context.Context, tx pgx.Tx, ref string) (RegistrationView, bool, error) {
	view, err := scanRegistrationView(tx.QueryRow(ctx,
		`SELECT `+registrationViewColumns+` FROM registration_view WHERE registration_reference = $1`, ref))
	if errors.Is(err, pgx.ErrNoRows) {
		return RegistrationView{}, false, nil
	}
	if err != nil {
		return RegistrationView{}, false, fmt.Errorf("load registration view %s: %w", ref, err)
	}
	return view, true, nil
}

func loadViewByTaxpayer(ctx context.Context, tx pgx.Tx, taxpayer string) (RegistrationView, bool, error) {
	view, err := scanRegistrationView(tx.QueryRow(ctx,
		`SELECT `+registrationViewColumns+` FROM registration_view
		 WHERE taxpayer_reference = $1 ORDER BY registration_reference LIMIT 1`, taxpayer))
	if errors.Is(err, pgx.ErrNoRows) {
		return RegistrationView{}, false, nil
	}
	if err != nil {
		return RegistrationView{}, false, fmt.Errorf("load registration view for taxpayer %s: %w", taxpayer, err)
	}
	return view, true, nil
}

func loadStateFactDays(ctx context.Context, tx pgx.Tx, registration string) (string, string, error) {
	var activeDay, suspendedDay string
	err := tx.QueryRow(ctx,
		`SELECT
		   COALESCE((SELECT effective_from FROM registration_view_fact
		             WHERE registration_reference = $1 AND kind = $2
		               AND value->>'state' = 'active'
		               AND COALESCE(value->>'parent_state', 'active') = 'active'
		             ORDER BY id DESC LIMIT 1), ''),
		   COALESCE((SELECT effective_from FROM registration_view_fact
		             WHERE registration_reference = $1 AND kind = $2
		               AND (value->>'state' = 'suspended' OR value->>'parent_state' = 'suspended')
		             ORDER BY id DESC LIMIT 1), '')`,
		registration, FactState).Scan(&activeDay, &suspendedDay)
	if err != nil {
		return "", "", fmt.Errorf("load state fact days for %s: %w", registration, err)
	}
	return activeDay, suspendedDay, nil
}
