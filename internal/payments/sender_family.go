package payments

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

// Sender family API paths.
const (
	SenderFamiliesPath        = "/api/v1/payment-sender-families"
	SenderFamilyAdoptionsPath = "/api/v1/payment-sender-families/{family}/adoptions"
	SenderFamilyTakeoverPath  = "/api/v1/payment-sender-families/{family}/takeover"
)

// Sender family states.
const (
	SenderFamilyStateSimulated = "simulated"
	SenderFamilyStateReal      = "real"
)

const (
	senderFamilyTargetKind         = "payment_sender_family"
	senderFamilyAdoptionTargetKind = "payment_sender_family_adoption"
	senderFamilyTakenOverAction    = "sender_family_taken_over"
	senderFamilyAdoptedAction      = "sender_family_adopted"
	senderFamilyAccessDescription  = "Payments staff may inspect sender families and take their message families over."
	senderFamilyReferencePointer   = "/reference"
	senderFamilyFieldFamily        = "family"
	senderFamilyFieldReference     = "reference"
	senderFamilyFieldState         = "state"
	senderFamilyFieldSwitchedAt    = "switched_at"
	senderFamilyFieldAdoptedAt     = "adopted_at"
	senderFamilyFieldRevision      = "revision"
	senderFamilyWorkProblem        = "problem"
)

// SenderFamily is one message family, its current sender state and any
// ledger work still open for it.
type SenderFamily struct {
	Family       string             `json:"family"`
	State        string             `json:"state"`
	SwitchedAt   *time.Time         `json:"switched_at,omitempty"`
	Revision     int                `json:"revision"`
	WorkInFlight []WorkInFlightItem `json:"work_in_flight,omitempty"`
}

// SenderFamilyAdoptionRequest names the existing reference to adopt.
type SenderFamilyAdoptionRequest struct {
	Reference string `json:"reference"`
}

// SenderFamilyAdoption is the Payments record wrapped around an existing reference.
type SenderFamilyAdoption struct {
	Family    string    `json:"family"`
	Reference string    `json:"reference"`
	AdoptedAt time.Time `json:"adopted_at"`
	Revision  int       `json:"revision"`
}

type senderFamilyRecord struct {
	Family     string
	State      string
	SwitchedAt *time.Time
	Revision   int
}

func (r senderFamilyRecord) view() SenderFamily {
	out := SenderFamily{Family: r.Family, State: r.State, Revision: r.Revision}
	if r.SwitchedAt != nil {
		switched := *r.SwitchedAt
		out.SwitchedAt = &switched
	}
	return out
}

type senderFamilyAdoptionRecord struct {
	Family    string
	Reference string
	AdoptedAt time.Time
	AdoptedBy string
	Revision  int
}

func (r senderFamilyAdoptionRecord) view() SenderFamilyAdoption {
	return SenderFamilyAdoption{
		Family: r.Family, Reference: r.Reference, AdoptedAt: r.AdoptedAt,
		Revision: r.Revision,
	}
}

// SenderFamilyLedger is Payments' published ledger work-in-flight port.
type SenderFamilyLedger interface {
	WorkInFlight(ctx context.Context, source string) ([]WorkInFlightItem, error)
}

// SenderFamilyPlanLedger reads a plan reference the ledger already holds.
type SenderFamilyPlanLedger interface {
	PlanPosition(ctx context.Context, planReference string) (PlanPosition, error)
}

// SenderFamilyRefundLedger reads a refund reference the ledger already holds.
type SenderFamilyRefundLedger interface {
	RefundLedger(ctx context.Context, refundReference string) (RefundLedger, error)
}

// SenderFamilyDeps are the dependencies for the sender family service.
type SenderFamilyDeps struct {
	Store        *Store
	Clock        clock.Clock
	Ledger       SenderFamilyLedger
	PlanLedger   SenderFamilyPlanLedger
	RefundLedger SenderFamilyRefundLedger
	Pack         *countrypack.Pack
	Writer       *audit.Writer
}

// SenderFamilyService lists sender families and performs takeover and adoption.
type SenderFamilyService struct {
	store        *Store
	clock        clock.Clock
	ledger       SenderFamilyLedger
	planLedger   SenderFamilyPlanLedger
	refundLedger SenderFamilyRefundLedger
	pack         *countrypack.Pack
	writer       *audit.Writer
}

// NewSenderFamilyService builds the sender family service.
func NewSenderFamilyService(deps SenderFamilyDeps) *SenderFamilyService {
	writer := deps.Writer
	if writer == nil && deps.Clock != nil {
		writer = audit.NewWriter(deps.Clock)
	}
	return &SenderFamilyService{
		store: deps.Store, clock: deps.Clock, ledger: deps.Ledger,
		planLedger: deps.PlanLedger, refundLedger: deps.RefundLedger,
		pack: deps.Pack, writer: writer,
	}
}

func (s *SenderFamilyService) familyAdoptable(family string) bool {
	switch family {
	case paymentcontract.FamilyPlan:
		return s.pack != nil && s.planLedger != nil && s.clock != nil
	case paymentcontract.FamilyRefund:
		return s.pack != nil && s.refundLedger != nil && s.clock != nil
	default:
		return true
	}
}

func (s *SenderFamilyService) available(needLedger bool) error {
	if s == nil || s.store == nil || s.clock == nil || s.writer == nil ||
		(needLedger && s.ledger == nil) {
		return domain.ErrUnavailable
	}
	return nil
}

// FamilyKnown reports whether family is one of the four switchable families.
func FamilyKnown(family string) bool {
	for _, known := range paymentcontract.SenderFamilies() {
		if family == known {
			return true
		}
	}
	return false
}

// List returns every sender family in the stable family order with the
// ledger work still open for it.
func (s *SenderFamilyService) List(ctx context.Context) ([]SenderFamily, error) {
	if err := s.available(true); err != nil {
		return nil, err
	}
	work, err := s.ledger.WorkInFlight(ctx, Source)
	if err != nil {
		return nil, err
	}
	var families []SenderFamily
	err = s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := listSenderFamilies(ctx, tx)
		if err != nil {
			return err
		}
		families = make([]SenderFamily, 0, len(rows))
		for _, row := range rows {
			view := row.view()
			view.WorkInFlight = workInFlightForView(work, row.Family)
			families = append(families, view)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return families, nil
}

// Takeover switches one family to real when no blocking work remains.
func (s *SenderFamilyService) Takeover(ctx context.Context, actor auth.Principal,
	requestID, family string,
) (SenderFamily, error) {
	if err := s.available(true); err != nil {
		return SenderFamily{}, err
	}
	if !FamilyKnown(family) {
		return SenderFamily{}, domain.ErrNotFound
	}
	var result SenderFamily
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		result, err = s.takeover(ctx, tx, actor, requestID, family)
		return err
	})
	if err != nil {
		return SenderFamily{}, err
	}
	return result, nil
}

func (s *SenderFamilyService) takeover(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, requestID, family string,
) (SenderFamily, error) {
	row, found, err := lockSenderFamily(ctx, tx, family, true)
	if err != nil {
		return SenderFamily{}, err
	}
	if !found {
		return SenderFamily{}, domain.ErrNotFound
	}
	if row.State == SenderFamilyStateReal {
		return SenderFamily{}, domain.NewConflict(domain.ReasonFamilyAlreadyReal, "/state",
			"The sender family is already real.")
	}
	// Only problem reports can create blocking work. The clearing lock
	// prevents further simulated sends. Read the ledger after delivery
	// checks so it includes reports committed before acknowledgement.
	if family == paymentcontract.FamilyClearing {
		subject, err := unacknowledgedProblemReport(ctx, tx)
		if err != nil {
			return SenderFamily{}, err
		}
		if subject != "" {
			return SenderFamily{}, domain.NewConflict(domain.ReasonWorkInFlight, "/",
				"Accounting has not acknowledged the simulated problem report for "+subject+".")
		}
	}
	items, err := s.ledger.WorkInFlight(ctx, Source)
	if err != nil {
		return SenderFamily{}, err
	}
	pending := workInFlightForFamily(items, family)
	if len(pending) > 0 {
		return SenderFamily{}, domain.NewConflict(domain.ReasonWorkInFlight, "/",
			workInFlightDetail(pending))
	}
	if familyNeedsLiabilityBackfill(family) {
		complete, err := liabilityBackfillCompleted(ctx, tx)
		if err != nil {
			return SenderFamily{}, err
		}
		if !complete {
			return SenderFamily{}, domain.NewConflict(domain.ReasonBackfillIncomplete, "/",
				"Liability backfill has not completed.")
		}
	}
	return s.switchFamily(ctx, tx, actor, requestID, row)
}

func (s *SenderFamilyService) switchFamily(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, requestID string, row senderFamilyRecord,
) (SenderFamily, error) {
	before := row.view()
	switched := s.clock.Now().UTC()
	row.State = SenderFamilyStateReal
	row.SwitchedAt = &switched
	row.Revision++
	if err := updateSenderFamily(ctx, tx, row); err != nil {
		return SenderFamily{}, err
	}
	if err := s.writeHistory(ctx, tx, senderFamilyHistory{
		Actor: actor, RequestID: requestID, Action: senderFamilyTakenOverAction,
		TargetKind: senderFamilyTargetKind, Target: row.Family, Before: before,
		After: row.view(), Changed: []string{
			senderFamilyFieldState, senderFamilyFieldSwitchedAt, senderFamilyFieldRevision,
		},
	}); err != nil {
		return SenderFamily{}, err
	}
	return row.view(), nil
}

// Adopt creates the Payments record around an existing reference in a family
// that has already been switched to real.
func (s *SenderFamilyService) Adopt(ctx context.Context, actor auth.Principal,
	requestID, family string, req SenderFamilyAdoptionRequest,
) (SenderFamilyAdoption, error) {
	if err := s.available(false); err != nil {
		return SenderFamilyAdoption{}, err
	}
	reference := strings.TrimSpace(req.Reference)
	if reference == "" {
		return SenderFamilyAdoption{}, newSenderFamilyValidationError(api.FieldError{
			Pointer: senderFamilyReferencePointer, Reason: "required",
			Detail: "A reference is required.",
		})
	}
	if !FamilyKnown(family) {
		return SenderFamilyAdoption{}, domain.ErrNotFound
	}
	if !s.familyAdoptable(family) {
		return SenderFamilyAdoption{}, domain.ErrUnavailable
	}
	var result SenderFamilyAdoption
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		result, err = s.adopt(ctx, tx, actor, requestID, family, reference)
		return err
	})
	if err != nil {
		return SenderFamilyAdoption{}, err
	}
	return result, nil
}

func (s *SenderFamilyService) adopt(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, requestID, family, reference string,
) (SenderFamilyAdoption, error) {
	row, found, err := lockSenderFamily(ctx, tx, family, false)
	if err != nil {
		return SenderFamilyAdoption{}, err
	}
	if !found {
		return SenderFamilyAdoption{}, domain.ErrNotFound
	}
	if row.State != SenderFamilyStateReal {
		return SenderFamilyAdoption{}, domain.NewConflict(domain.ReasonFamilyNotSwitched, "/state",
			"The sender family has not been switched to real.")
	}
	record := senderFamilyAdoptionRecord{
		Family: family, Reference: reference, AdoptedAt: s.clock.Now().UTC(),
		AdoptedBy: string(actor.ID), Revision: 1,
	}
	inserted, err := insertSenderFamilyAdoption(ctx, tx, record)
	if err != nil {
		return SenderFamilyAdoption{}, err
	}
	stored, found, err := loadSenderFamilyAdoption(ctx, tx, family, reference)
	if err != nil {
		return SenderFamilyAdoption{}, err
	}
	if !found {
		return SenderFamilyAdoption{}, domain.ErrUnavailable
	}
	if inserted {
		if err := s.adoptFamilyReference(ctx, tx, actor, requestID, family, reference); err != nil {
			return SenderFamilyAdoption{}, err
		}
		if err := s.recordAdoption(ctx, tx, actor, requestID, stored); err != nil {
			return SenderFamilyAdoption{}, err
		}
	}
	return stored.view(), nil
}

func (s *SenderFamilyService) adoptFamilyReference(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, requestID, family, reference string,
) error {
	switch family {
	case paymentcontract.FamilyPlan:
		return s.adoptPlanInTx(ctx, tx, actor, requestID, reference)
	case paymentcontract.FamilyRefund:
		return s.adoptRefundInTx(ctx, tx, actor, requestID, reference)
	default:
		return nil
	}
}

func (s *SenderFamilyService) recordAdoption(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, requestID string, record senderFamilyAdoptionRecord,
) error {
	return s.writeHistory(ctx, tx, senderFamilyHistory{
		Actor: actor, RequestID: requestID, Action: senderFamilyAdoptedAction,
		TargetKind: senderFamilyAdoptionTargetKind,
		Target:     record.Family + ":" + record.Reference,
		After:      record.view(), Changed: []string{
			senderFamilyFieldFamily, senderFamilyFieldReference,
			senderFamilyFieldAdoptedAt, senderFamilyFieldRevision,
		},
	})
}

type senderFamilyHistory struct {
	Actor      auth.Principal
	RequestID  string
	Action     string
	TargetKind string
	Target     string
	Before     any
	After      any
	Changed    []string
}

func (s *SenderFamilyService) writeHistory(ctx context.Context, tx pgx.Tx,
	change senderFamilyHistory,
) error {
	return WriteHistory(ctx, tx, s.writer, HistoryChange{
		Record: audit.HistoryRecord{
			Target: change.Target, TargetKind: change.TargetKind, TargetRevision: 1,
			Action: change.Action, Actor: change.Actor.ID, Office: string(change.Actor.Office),
			Outcome: audit.OutcomeSuccess, PreviousState: senderFamilyState(change.Before),
			NextState: senderFamilyState(change.After), ChangedFields: change.Changed,
			Channel:              channelForPaymentActor(change.Actor),
			CorrelationReference: change.RequestID,
		},
		Before: change.Before, After: change.After,
	})
}

func senderFamilyState(value any) string {
	if view, ok := value.(SenderFamily); ok {
		return view.State
	}
	return ""
}

func familyNeedsLiabilityBackfill(family string) bool {
	return family == paymentcontract.FamilyClearing
}

func workInFlightForFamily(items []WorkInFlightItem, family string) []WorkInFlightItem {
	var matching []WorkInFlightItem
	for _, item := range items {
		if workInFlightBelongsToFamily(family, item.Kind) {
			matching = append(matching, item)
		}
	}
	return matching
}

func workInFlightForView(items []WorkInFlightItem, family string) []WorkInFlightItem {
	var matching []WorkInFlightItem
	for _, item := range items {
		if (family == paymentcontract.FamilyClearing && item.Kind == senderFamilyWorkProblem) ||
			(family == paymentcontract.FamilyRefund && item.Kind == paymentcontract.FamilyRefund) ||
			(family == paymentcontract.FamilyPlan && item.Kind == paymentcontract.FamilyPlan) {
			matching = append(matching, item)
		}
	}
	return matching
}

func workInFlightBelongsToFamily(family, kind string) bool {
	switch family {
	case paymentcontract.FamilyClearing:
		return kind == senderFamilyWorkProblem
	case paymentcontract.FamilyRefund:
		// Open refund work is handed to the real module by adoption after the
		// switch, so it does not refuse the refund family takeover.
		return false
	case paymentcontract.FamilyPlan:
		// Active plans are handed to the real module by adoption after the
		// switch, so they do not refuse the plan family takeover.
		return false
	default:
		return false
	}
}

func workInFlightDetail(items []WorkInFlightItem) string {
	references := make([]string, 0, len(items))
	for _, item := range items {
		references = append(references, item.Reference)
	}
	sort.Strings(references)
	return "Work in flight: " + strings.Join(references, ", ") + "."
}

type senderFamilyValidationError struct {
	issues []api.FieldError
}

func (e *senderFamilyValidationError) Error() string {
	return "sender family validation failed"
}

func newSenderFamilyValidationError(issues ...api.FieldError) error {
	if len(issues) == 0 {
		return nil
	}
	return &senderFamilyValidationError{issues: issues}
}
