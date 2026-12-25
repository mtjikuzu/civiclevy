package filing

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	// DefaultObligationLimit is used when an obligation list omits limit.
	DefaultObligationLimit = 50
	// MaxObligationLimit is the largest page an obligation list may return.
	MaxObligationLimit = 200
)

var obligationStaffRoles = []auth.Role{
	auth.RoleMaker, auth.RoleChecker, auth.RoleAuditor,
	auth.RoleSupervisor, auth.RoleCommissioner, auth.RoleService,
}

// ObligationFilter narrows an obligation list. An empty Limit uses the default;
// due bounds compare the effective due date and are exclusive.
type ObligationFilter struct {
	State     string
	TaxType   string
	DueBefore string
	DueAfter  string
	Limit     int
	Cursor    *ObligationCursor
}

// ObligationCursor is the opaque keyset position of the last obligation on a
// page, ordered by effective due date, period start and reference.
type ObligationCursor struct {
	Due         string `json:"d"`
	PeriodStart string `json:"p"`
	Reference   string `json:"r"`
}

// EncodeObligationCursor returns the opaque query value for a keyset position.
func EncodeObligationCursor(cursor ObligationCursor) string {
	raw, err := json.Marshal(cursor)
	if err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}

// DecodeObligationCursor parses an opaque keyset cursor from a list query.
func DecodeObligationCursor(raw string) (ObligationCursor, error) {
	if raw == "" {
		return ObligationCursor{}, nil
	}
	data, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return ObligationCursor{}, fmt.Errorf("invalid cursor")
	}
	var cursor ObligationCursor
	if err := json.Unmarshal(data, &cursor); err != nil ||
		cursor.Due == "" || cursor.PeriodStart == "" || cursor.Reference == "" {
		return ObligationCursor{}, fmt.Errorf("invalid cursor")
	}
	if _, err := time.Parse(time.DateOnly, cursor.Due); err != nil {
		return ObligationCursor{}, fmt.Errorf("invalid cursor")
	}
	return cursor, nil
}

// ObligationHistoryEntry is one append-only state history row of an obligation.
type ObligationHistoryEntry struct {
	Sequence    int       `json:"sequence"`
	FromState   string    `json:"from_state"`
	ToState     string    `json:"to_state"`
	Cause       string    `json:"cause"`
	SourceEvent string    `json:"source_event"`
	Actor       string    `json:"actor"`
	RecordedAt  time.Time `json:"recorded_at"`
}

// ObligationView is the served shape of one obligation with its live clock
// state, due dates, extension, day count, return reference and view freshness.
type ObligationView struct {
	Reference               string                   `json:"reference"`
	RegistrationReference   string                   `json:"registration_reference"`
	ReturnType              string                   `json:"return_type"`
	TaxType                 string                   `json:"tax_type"`
	PeriodStart             string                   `json:"period_start"`
	PeriodEnd               string                   `json:"period_end"`
	OpensOn                 string                   `json:"opens_on"`
	StatutoryDueDate        string                   `json:"statutory_due_date"`
	EffectiveDueDate        string                   `json:"effective_due_date"`
	Extended                bool                     `json:"extended"`
	ExtendedDueDate         string                   `json:"extended_due_date,omitempty"`
	FinalPeriod             bool                     `json:"final_period"`
	OriginalPeriodEnd       string                   `json:"original_period_end,omitempty"`
	ReviewFlag              string                   `json:"review_flag,omitempty"`
	ExtensionsUsed          int                      `json:"extensions_used"`
	ExtensionOverride       bool                     `json:"extension_override,omitempty"`
	ExtensionReasonCategory string                   `json:"extension_reason_category,omitempty"`
	State                   string                   `json:"state"`
	DaysRemaining           *int                     `json:"days_remaining,omitempty"`
	DaysOverdue             *int                     `json:"days_overdue,omitempty"`
	FiledReturn             string                   `json:"filed_return,omitempty"`
	Revision                int                      `json:"revision"`
	ViewStale               bool                     `json:"view_stale"`
	History                 []ObligationHistoryEntry `json:"history,omitempty"`
}

// ObligationPage is one keyset-paginated page of obligations. ViewStale is true
// when any visible registration view on the page is stale.
type ObligationPage struct {
	Obligations []ObligationView `json:"obligations"`
	NextCursor  string           `json:"next_cursor,omitempty"`
	HasMore     bool             `json:"has_more"`
	ViewStale   bool             `json:"view_stale"`
}

// ObligationQueryer is the read capability the obligation reader needs. Filing
// transactions and the Filing store both satisfy it.
type ObligationQueryer interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// ObligationReader serves obligation reads through Filing's own schema. Reads
// apply clock moves in memory and never write.
type ObligationReader struct {
	store ObligationQueryer
	pack  *countrypack.Pack
	clock clock.Clock
}

// NewObligationReader builds the obligation read service over a Filing store.
func NewObligationReader(st ObligationQueryer, pack *countrypack.Pack, c clock.Clock) *ObligationReader {
	if c == nil {
		c = clock.RealClock{}
	}
	return &ObligationReader{store: st, pack: pack, clock: c}
}

type obligationRecord struct {
	Obligation
	TaxpayerReference       string
	TaxType                 string
	ViewState               string
	OwnerPrincipal          string
	Office                  string
	Segment                 string
	ExtensionsUsed          int
	ExtensionOverride       bool
	ExtensionReasonCategory string
}

const obligationReadColumns = `o.reference, o.registration_reference, o.return_type,
	o.period_start, o.period_end, o.opens_on, o.statutory_due_date, o.effective_due_date,
	o.extended_due_date, o.state, o.cancel_reason, o.final_period, o.original_period_end,
	o.filed_return, o.first_filed_on, o.escalated_on, o.review_flag, o.revision,
	rv.tax_type, rv.view_state, rv.owner_principal, rv.office, rv.segment,
	(SELECT count(*) FROM obligation_extension oe WHERE oe.obligation = o.reference),
	COALESCE((SELECT oe.override FROM obligation_extension oe
	          WHERE oe.obligation = o.reference
	          ORDER BY oe.new_due_date DESC, oe.recorded_at DESC, oe.request DESC LIMIT 1), false),
	COALESCE((SELECT oe.reason_category FROM obligation_extension oe
	          WHERE oe.obligation = o.reference
	          ORDER BY oe.new_due_date DESC, oe.recorded_at DESC, oe.request DESC LIMIT 1), ''),
	rv.taxpayer_reference`

// ListByTaxpayer returns every obligation visible to actor for one taxpayer TIN,
// sorted by effective due date. The owner sees all of their registrations; staff
// see the registrations in their office and segment; others see not found.
func (s *ObligationReader) ListByTaxpayer(ctx context.Context, actor auth.Principal,
	tin string, filter ObligationFilter,
) (ObligationPage, error) {
	staff, err := s.authorizeActor(actor)
	if err != nil {
		return ObligationPage{}, err
	}
	views, err := s.loadViewsByTIN(ctx, tin)
	if err != nil {
		return ObligationPage{}, err
	}
	if len(views) == 0 {
		return ObligationPage{}, domain.ErrNotFound
	}
	refs, stale, err := s.visibleTaxpayerRegistrations(ctx, actor, views, staff)
	if err != nil {
		return ObligationPage{}, err
	}
	page, err := s.listObligations(ctx, obligationScope{registrations: refs}, filter)
	if err != nil {
		return ObligationPage{}, err
	}
	page.ViewStale = stale
	return page, nil
}

// ListByRegistration returns one registration's obligations when actor may see
// its taxpayer record and scope. A missing or bootstrapping view answers 409
// registration_view_not_ready; a stale view still reads with view_stale true.
func (s *ObligationReader) ListByRegistration(ctx context.Context, actor auth.Principal,
	ref string, filter ObligationFilter,
) (ObligationPage, error) {
	staff, err := s.authorizeActor(actor)
	if err != nil {
		return ObligationPage{}, err
	}
	view, found, err := s.loadView(ctx, ref)
	if err != nil {
		return ObligationPage{}, err
	}
	if !found || view.ViewState == ViewBootstrapping {
		return ObligationPage{}, registrationViewNotReady()
	}
	if err := s.access().authorizeObligationRead(ctx, actor, view, staff); err != nil {
		return ObligationPage{}, err
	}
	page, err := s.listObligations(ctx, obligationScope{registration: ref}, filter)
	if err != nil {
		return ObligationPage{}, err
	}
	page.ViewStale = view.ViewState == ViewStale
	return page, nil
}

// Get returns one obligation with due dates, extension, live state and its
// history when actor may see it.
func (s *ObligationReader) Get(ctx context.Context, actor auth.Principal,
	ref string,
) (ObligationView, error) {
	staff, err := s.authorizeActor(actor)
	if err != nil {
		return ObligationView{}, err
	}
	record, found, err := s.loadObligation(ctx, ref)
	if err != nil {
		return ObligationView{}, err
	}
	if !found {
		return ObligationView{}, domain.ErrNotFound
	}
	if record.ViewState == ViewBootstrapping {
		return ObligationView{}, registrationViewNotReady()
	}
	if err := s.access().authorizeObligationRead(ctx, actor, RegistrationView{
		OwnerPrincipal: record.OwnerPrincipal, Office: record.Office, Segment: record.Segment,
		TaxpayerReference: record.TaxpayerReference, TaxType: record.TaxType,
	}, staff); err != nil {
		return ObligationView{}, err
	}
	view, err := s.buildObligationView(record)
	if err != nil {
		return ObligationView{}, err
	}
	history, err := s.loadHistory(ctx, ref)
	if err != nil {
		return ObligationView{}, err
	}
	view.History = history
	return view, nil
}

func (s *ObligationReader) authorizeActor(actor auth.Principal) (bool, error) {
	applicant := actor.HasRole(auth.RoleApplicant)
	staff := actor.HasAnyRole(obligationStaffRoles...)
	if actor.ID == "" || (!applicant && !staff) {
		return false, domain.NewForbidden(domain.ReasonRoleMissing, "/roles",
			"caller lacks a role that may read obligations")
	}
	if staff && !applicant && (actor.Office == "" || !actor.OfficeScoped(actor.Office)) {
		return false, domain.NewForbidden(domain.ReasonOfficeScope, "/office",
			"principal has no assigned active office")
	}
	return staff, nil
}

func (s *ObligationReader) access() accessChecker {
	return accessChecker{q: s.store, pack: s.pack, clock: s.clock}
}

func (s *ObligationReader) visibleTaxpayerRegistrations(ctx context.Context,
	actor auth.Principal, views []RegistrationView, staff bool,
) ([]string, bool, error) {
	for _, view := range views {
		if isTaxpayerOwner(actor, view) {
			return ownerRegistrationRefs(views)
		}
	}
	if staff {
		return s.staffRegistrationRefs(actor, views)
	}
	return s.mandatedRegistrationRefs(ctx, actor, views)
}

func (s *ObligationReader) mandatedRegistrationRefs(ctx context.Context,
	actor auth.Principal, views []RegistrationView,
) ([]string, bool, error) {
	taxTypes, err := s.access().allowedTaxTypes(ctx, actor, views[0].TaxpayerReference,
		MandateActionReadObligations)
	if err != nil {
		return nil, false, err
	}
	allowed := make(map[string]bool, len(taxTypes))
	for _, taxType := range taxTypes {
		allowed[taxType] = true
	}
	refs, stale := visibleViewRefs(views, func(view RegistrationView) bool {
		return allowed[view.TaxType]
	})
	if len(refs) == 0 && allViewsBootstrapping(views) {
		return nil, false, registrationViewNotReady()
	}
	return refs, stale, nil
}

func allViewsBootstrapping(views []RegistrationView) bool {
	for _, view := range views {
		if view.ViewState != ViewBootstrapping {
			return false
		}
	}
	return true
}

func ownerRegistrationRefs(views []RegistrationView) ([]string, bool, error) {
	refs, stale := visibleViewRefs(views, func(RegistrationView) bool { return true })
	if len(refs) == 0 {
		return nil, false, registrationViewNotReady()
	}
	return refs, stale, nil
}

func (s *ObligationReader) staffRegistrationRefs(actor auth.Principal,
	views []RegistrationView,
) ([]string, bool, error) {
	refs, stale := visibleViewRefs(views, func(view RegistrationView) bool {
		return StaffScopeAllows(actor, Assignment{Office: view.Office, Segment: view.Segment}, s.pack)
	})
	if len(refs) == 0 {
		return nil, false, domain.ErrNotFound
	}
	return refs, stale, nil
}

func visibleViewRefs(views []RegistrationView,
	allowed func(RegistrationView) bool,
) ([]string, bool) {
	refs := make([]string, 0, len(views))
	stale := false
	for _, view := range views {
		if view.ViewState == ViewBootstrapping || !allowed(view) {
			continue
		}
		refs = append(refs, view.RegistrationReference)
		stale = stale || view.ViewState == ViewStale
	}
	return refs, stale
}

func isTaxpayerOwner(actor auth.Principal, view RegistrationView) bool {
	return actor.HasRole(auth.RoleApplicant) && actor.ID != "" &&
		view.OwnerPrincipal != "" && string(actor.ID) == view.OwnerPrincipal
}

func registrationViewNotReady() error {
	return domain.NewConflict(domain.ReasonRegistrationViewNotReady, "/registration_reference",
		"registration view is missing or not ready")
}

func (s *ObligationReader) loadView(ctx context.Context, ref string) (RegistrationView, bool, error) {
	return LoadRegistrationView(ctx, s.store, ref)
}

func (s *ObligationReader) loadViewsByTIN(ctx context.Context, tin string) ([]RegistrationView, error) {
	if s.store == nil {
		return nil, errors.New("filing store unavailable")
	}
	rows, err := s.store.Query(ctx,
		`SELECT `+registrationViewColumns+` FROM registration_view WHERE tin = $1
		 ORDER BY registration_reference`, tin)
	if err != nil {
		return nil, fmt.Errorf("list registration views for %s: %w", tin, err)
	}
	defer rows.Close()
	var views []RegistrationView
	for rows.Next() {
		view, err := scanRegistrationView(rows)
		if err != nil {
			return nil, fmt.Errorf("scan registration view for %s: %w", tin, err)
		}
		views = append(views, view)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate registration views for %s: %w", tin, err)
	}
	return views, nil
}

func (s *ObligationReader) loadObligation(ctx context.Context, ref string) (obligationRecord, bool, error) {
	if s.store == nil {
		return obligationRecord{}, false, errors.New("filing store unavailable")
	}
	record, err := scanObligationRecord(s.store.QueryRow(ctx,
		`SELECT `+obligationReadColumns+`
		 FROM obligation o JOIN registration_view rv
		   ON rv.registration_reference = o.registration_reference
		 WHERE o.reference = $1`, ref))
	if errors.Is(err, pgx.ErrNoRows) {
		return obligationRecord{}, false, nil
	}
	if err != nil {
		return obligationRecord{}, false, fmt.Errorf("load obligation %s: %w", ref, err)
	}
	return record, true, nil
}

func scanObligationRecord(row pgx.Row) (obligationRecord, error) {
	var record obligationRecord
	err := row.Scan(
		&record.Reference, &record.RegistrationReference, &record.ReturnType,
		&record.PeriodStart, &record.PeriodEnd, &record.OpensOn,
		&record.StatutoryDueDate, &record.EffectiveDueDate, &record.ExtendedDueDate,
		&record.State, &record.CancelReason, &record.FinalPeriod,
		&record.OriginalPeriodEnd, &record.FiledReturn, &record.FirstFiledOn,
		&record.EscalatedOn, &record.ReviewFlag, &record.Revision,
		&record.TaxType, &record.ViewState, &record.OwnerPrincipal,
		&record.Office, &record.Segment, &record.ExtensionsUsed,
		&record.ExtensionOverride, &record.ExtensionReasonCategory,
		&record.TaxpayerReference)
	return record, err
}

type obligationScope struct {
	registration  string
	registrations []string
}

func (s *ObligationReader) listObligations(ctx context.Context, scope obligationScope,
	filter ObligationFilter,
) (ObligationPage, error) {
	if s.store == nil {
		return ObligationPage{}, errors.New("filing store unavailable")
	}
	day, err := s.pack.LocalDay(s.clock.Now())
	if err != nil {
		return ObligationPage{}, fmt.Errorf("filing obligations local day: %w", err)
	}
	limit := normalizeObligationLimit(filter.Limit)
	query, args := buildObligationListQuery(scope, filter, day, limit+1)
	rows, err := s.store.Query(ctx, query, args...)
	if err != nil {
		return ObligationPage{}, fmt.Errorf("list obligations: %w", err)
	}
	defer rows.Close()
	records, err := scanObligationRecords(rows)
	if err != nil {
		return ObligationPage{}, err
	}
	page := ObligationPage{Obligations: make([]ObligationView, 0, min(len(records), limit))}
	hasMore := len(records) > limit
	if hasMore {
		records = records[:limit]
	}
	for _, record := range records {
		view, err := s.buildObligationView(record)
		if err != nil {
			return ObligationPage{}, err
		}
		page.Obligations = append(page.Obligations, view)
	}
	if hasMore && len(records) > 0 {
		last := records[len(records)-1]
		page.NextCursor = EncodeObligationCursor(ObligationCursor{
			Due: last.EffectiveDueDate, PeriodStart: last.PeriodStart, Reference: last.Reference,
		})
	}
	page.HasMore = hasMore
	return page, nil
}

func normalizeObligationLimit(limit int) int {
	if limit <= 0 {
		return DefaultObligationLimit
	}
	if limit > MaxObligationLimit {
		return MaxObligationLimit
	}
	return limit
}

func scanObligationRecords(rows pgx.Rows) ([]obligationRecord, error) {
	var records []obligationRecord
	for rows.Next() {
		record, err := scanObligationRecord(rows)
		if err != nil {
			return nil, fmt.Errorf("scan obligation: %w", err)
		}
		records = append(records, record)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate obligations: %w", err)
	}
	return records, nil
}

func buildObligationListQuery(scope obligationScope, filter ObligationFilter, day string,
	limit int,
) (string, []any) {
	var args []any
	conditions := make([]string, 0, 7)
	add := func(value any) string {
		args = append(args, value)
		return "$" + strconv.Itoa(len(args))
	}
	if scope.registration != "" {
		conditions = append(conditions, "o.registration_reference = "+add(scope.registration))
	} else {
		conditions = append(conditions, "o.registration_reference = ANY("+add(scope.registrations)+")")
	}
	if filter.TaxType != "" {
		conditions = append(conditions, "rv.tax_type = "+add(filter.TaxType))
	}
	if filter.DueBefore != "" {
		conditions = append(conditions, "o.effective_due_date < "+add(filter.DueBefore))
	}
	if filter.DueAfter != "" {
		conditions = append(conditions, "o.effective_due_date > "+add(filter.DueAfter))
	}
	if condition := obligationStateCondition(filter.State, add, day); condition != "" {
		conditions = append(conditions, condition)
	}
	if filter.Cursor != nil {
		placeholder := add(filter.Cursor.Due)
		start := add(filter.Cursor.PeriodStart)
		ref := add(filter.Cursor.Reference)
		conditions = append(conditions,
			"(o.effective_due_date, o.period_start, o.reference) > ("+placeholder+", "+start+", "+ref+")")
	}
	var builder strings.Builder
	builder.WriteString("SELECT ")
	builder.WriteString(obligationReadColumns)
	builder.WriteString(" FROM obligation o JOIN registration_view rv")
	builder.WriteString(" ON rv.registration_reference = o.registration_reference WHERE ")
	builder.WriteString(strings.Join(conditions, " AND "))
	builder.WriteString(" ORDER BY o.effective_due_date, o.period_start, o.reference LIMIT ")
	builder.WriteString(add(limit))
	return builder.String(), args
}

func obligationStateCondition(state string, add func(any) string, day string) string {
	const timeStates = "o.state IN ('scheduled', 'open', 'overdue', 'escalated')"
	switch state {
	case "":
		return ""
	case obligationStateScheduled:
		return timeStates + " AND o.opens_on > " + add(day)
	case obligationStateOpen:
		return timeStates + " AND o.opens_on <= " + add(day) + " AND o.effective_due_date >= " + add(day)
	case obligationStateOverdue:
		return timeStates + " AND o.opens_on <= " + add(day) + " AND o.effective_due_date < " + add(day)
	case obligationStateEscalated:
		return "o.state = 'escalated' AND o.opens_on <= " + add(day) + " AND o.effective_due_date < " + add(day)
	default:
		return "o.state = " + add(state)
	}
}

func (s *ObligationReader) buildObligationView(record obligationRecord) (ObligationView, error) {
	day, err := s.pack.LocalDay(s.clock.Now())
	if err != nil {
		return ObligationView{}, fmt.Errorf("filing obligations local day: %w", err)
	}
	escalationDays := 0
	if s.pack != nil {
		escalationDays = s.pack.EscalationDays(record.TaxType, record.Segment)
	}
	clock, err := ClockObligation(record.Obligation, day, escalationDays)
	if err != nil {
		return ObligationView{}, err
	}
	return ObligationView{
		Reference:               record.Reference,
		RegistrationReference:   record.RegistrationReference,
		ReturnType:              record.ReturnType,
		TaxType:                 record.TaxType,
		PeriodStart:             record.PeriodStart,
		PeriodEnd:               record.PeriodEnd,
		OpensOn:                 record.OpensOn,
		StatutoryDueDate:        record.StatutoryDueDate,
		EffectiveDueDate:        record.EffectiveDueDate,
		Extended:                record.ExtendedDueDate != "",
		ExtendedDueDate:         record.ExtendedDueDate,
		FinalPeriod:             record.FinalPeriod,
		OriginalPeriodEnd:       record.OriginalPeriodEnd,
		ReviewFlag:              record.ReviewFlag,
		ExtensionsUsed:          record.ExtensionsUsed,
		ExtensionOverride:       record.ExtensionOverride,
		ExtensionReasonCategory: record.ExtensionReasonCategory,
		State:                   clock.State,
		DaysRemaining:           clock.DaysRemaining,
		DaysOverdue:             clock.DaysOverdue,
		FiledReturn:             record.FiledReturn,
		Revision:                record.Revision,
		ViewStale:               record.ViewState == ViewStale,
	}, nil
}

func (s *ObligationReader) loadHistory(ctx context.Context, ref string) ([]ObligationHistoryEntry, error) {
	rows, err := s.store.Query(ctx,
		`SELECT sequence, from_state, to_state, cause, source_event, actor, recorded_at
		 FROM obligation_history WHERE obligation = $1 ORDER BY sequence`, ref)
	if err != nil {
		return nil, fmt.Errorf("list obligation history %s: %w", ref, err)
	}
	defer rows.Close()
	var history []ObligationHistoryEntry
	for rows.Next() {
		var entry ObligationHistoryEntry
		if err := rows.Scan(&entry.Sequence, &entry.FromState, &entry.ToState,
			&entry.Cause, &entry.SourceEvent, &entry.Actor, &entry.RecordedAt); err != nil {
			return nil, fmt.Errorf("scan obligation history %s: %w", ref, err)
		}
		history = append(history, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate obligation history %s: %w", ref, err)
	}
	return history, nil
}
