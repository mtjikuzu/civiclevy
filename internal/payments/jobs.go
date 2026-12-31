package payments

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// BankStatementLoadedAction and BankStatementLoadedType identify the
// Accounting event that starts bank line matching.
const (
	BankStatementLoadedAction    = "bank_statement_loaded"
	BankStatementLoadedEventType = "io.civiclevy.accounting.bank_statement_loaded"
)

// JobTrigger names how a Payments job is scheduled.
type JobTrigger string

const (
	// TriggerHourly runs at each UTC hour boundary.
	TriggerHourly JobTrigger = "hourly"
	// TriggerDaily runs with the service daily scheduler.
	TriggerDaily JobTrigger = "daily"
	// TriggerEvent runs when its named event is delivered.
	TriggerEvent JobTrigger = "event"
)

// JobRegistration describes one registered Payments job and its trigger.
type JobRegistration struct {
	Kind      string
	Trigger   JobTrigger
	EventType string
}

// Registrations returns the Payments background jobs registered with the
// service scheduler and event dispatcher.
func Registrations() []JobRegistration {
	return []JobRegistration{
		{Kind: JobSurgeWatch, Trigger: TriggerHourly},
		{Kind: JobRefundHoldResolution, Trigger: TriggerHourly},
		{Kind: JobBankLineMatching, Trigger: TriggerEvent, EventType: BankStatementLoadedEventType},
		{Kind: JobReportBuild, Trigger: TriggerDaily},
		{Kind: JobInstructionAnswerAlert, Trigger: TriggerDaily},
		{Kind: JobPayoutAccountCooling, Trigger: TriggerDaily},
		{Kind: JobTouristExpiry, Trigger: TriggerDaily},
		{Kind: JobRefundClock, Trigger: TriggerDaily},
		{Kind: JobLiabilityBackfill, Trigger: TriggerDaily},
		{Kind: JobBulkTouristClaims, Trigger: TriggerDaily},
		{Kind: JobAssessmentRefunds, Trigger: TriggerDaily},
		{Kind: JobRefundRiskScoring, Trigger: TriggerDaily},
		{Kind: JobOrderExpiry, Trigger: TriggerDaily},
		{Kind: JobPlanWatch, Trigger: TriggerDaily},
		{Kind: JobBankLineMatching, Trigger: TriggerDaily},
		{Kind: JobEnrichmentTimeout, Trigger: TriggerHourly},
		{Kind: JobProviderSettlementWatch, Trigger: TriggerDaily},
		{Kind: JobLedgerParity, Trigger: TriggerDaily},
		{Kind: JobPayoutHandoff, Trigger: TriggerHourly},
		{Kind: JobClosureRefundReadback, Trigger: TriggerDaily},
	}
}

// HourlyJobKinds returns the registered hourly Payments job kinds.
func HourlyJobKinds() []string {
	return registeredKinds(TriggerHourly)
}

// DailyJobKinds returns the registered daily Payments job kinds.
func DailyJobKinds() []string {
	return registeredKinds(TriggerDaily)
}

func registeredKinds(trigger JobTrigger) []string {
	var kinds []string
	for _, registration := range Registrations() {
		if registration.Trigger == trigger {
			kinds = append(kinds, registration.Kind)
		}
	}
	return kinds
}

func isHourlyKind(kind string) bool {
	for _, candidate := range HourlyJobKinds() {
		if candidate == kind {
			return true
		}
	}
	return false
}

func eventJobKind(eventType string) (string, bool) {
	for _, registration := range Registrations() {
		if registration.Trigger == TriggerEvent && registration.EventType == eventType {
			return registration.Kind, true
		}
	}
	return "", false
}

// JobService runs the registered Payments jobs. Job bodies are added by the
// job items that own them; registration runs them to completion without work.
type JobService struct {
	worker         *JobWorker
	ledger         LedgerFacts
	pack           *countrypack.Pack
	BankLines      *BankLineMatching
	PayoutHandoffs *PayoutBatchService
}

// NewJobService builds the registered Payments job runner on its bounded pool.
func NewJobService(ctx context.Context, db *Store, c clock.Clock) (*JobService, error) {
	worker, err := NewJobWorker(ctx, db, c)
	if err != nil {
		return nil, err
	}
	return &JobService{worker: worker}, nil
}

// SetRefundLedger supplies the lookup used by the hourly hold resolver.
func (s *JobService) SetRefundLedger(ledger LedgerFacts) { s.ledger = ledger }

// SetPack supplies the active pack used by the hourly surge watch and
// enrichment timeout jobs.
func (s *JobService) SetPack(pack *countrypack.Pack) { s.pack = pack }

// RunHourly starts one named hourly job for the given hour boundary.
func (s *JobService) RunHourly(ctx context.Context, kind string, window time.Time) error {
	if !isHourlyKind(kind) {
		return fmt.Errorf("payments: %q is not an hourly job", kind)
	}
	return s.runTrigger(ctx, kind, window)
}

// RunEvent starts the job registered for an event type at the event time.
func (s *JobService) RunEvent(ctx context.Context, eventType string, at time.Time) error {
	kind, ok := eventJobKind(eventType)
	if !ok {
		return fmt.Errorf("payments: no job for event %q", eventType)
	}
	if s != nil && kind == JobBankLineMatching && s.BankLines != nil {
		return s.BankLines.run(ctx, at)
	}
	return s.runTrigger(ctx, kind, at)
}

func (s *JobService) runTrigger(ctx context.Context, kind string, cutoff time.Time) error {
	if s == nil || s.worker == nil {
		return domain.ErrUnavailable
	}
	if kind == JobEnrichmentTimeout && s.pack == nil {
		return domain.ErrUnavailable
	}
	run, err := s.worker.Start(ctx, kind, cutoff)
	if err != nil {
		return err
	}
	if kind == JobRefundHoldResolution && s.ledger != nil {
		claims := refundClaims{ledger: s.ledger, writer: audit.NewWriter(s.worker.clock)}
		return s.worker.Run(ctx, kind, run.ID, claims.resolveHold)
	}
	if kind == JobSurgeWatch && s.pack != nil {
		watch := surgeWatch{pack: s.pack, writer: audit.NewWriter(s.worker.clock)}
		return s.worker.Run(ctx, kind, run.ID, watch.next)
	}
	if kind == JobEnrichmentTimeout {
		claims := refundClaims{db: s.worker.db, pack: s.pack, clock: s.worker.clock,
			writer: audit.NewWriter(s.worker.clock)}
		return s.worker.Run(ctx, kind, run.ID, claims.expireEnrichment)
	}
	if kind == JobPayoutHandoff && s.PayoutHandoffs != nil {
		return s.worker.Run(ctx, kind, run.ID, func(ctx context.Context, _ pgx.Tx, _ JobRun) (string, error) {
			if err := s.PayoutHandoffs.RetryHandoffs(ctx); err != nil {
				return "", err
			}
			return "", nil
		})
	}
	return s.worker.Run(ctx, kind, run.ID, func(context.Context, pgx.Tx, JobRun) (string, error) {
		return "", nil
	})
}

func runDailyItems(ctx context.Context, db *Store, c clock.Clock, name string, item JobItem) error {
	worker, err := NewJobWorker(ctx, db, c)
	if err != nil {
		return err
	}
	run, err := worker.Start(ctx, name, c.Now().UTC())
	if err != nil {
		return err
	}
	return worker.Run(ctx, name, run.ID, item)
}
