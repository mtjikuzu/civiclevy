package registration

import (
	"context"
	"errors"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// FilingSimulationFixture is the fixture surface of the wired Filing
// simulation, available to registration tests through the test harness.
type FilingSimulationFixture interface {
	FilingSimulation
	DraftReturnsPort
	SeedReturn(taxpayer, taxType string, item OutstandingReturn)
	SeedMissingReturn(taxpayer, taxType string, item OutstandingReturn)
	PreparedReturns() []OutstandingReturn
	FiledReturns(taxpayer, taxType string) []OutstandingReturn
	MarkFiled(taxpayer, taxType, obligation string)
	SeedDraftReturn(taxpayer, taxType, reference string)
}

// SuspensionFilingFixture is the fixture surface of the wired suspension
// Filing adapter, available to registration tests through the test harness.
type SuspensionFilingFixture interface {
	SuspensionFilingPort
	DeregistrationFilingPort
	SeedUnpostedReturn(taxpayer, taxType string, item UnpostedReturn)
	MarkPosted(taxpayer, taxType, obligation string)
	PauseInstructions() []FilingPauseInstruction
	FinalPeriodInstructions() []FilingFinalPeriodInstruction
	RestoreInstructions() []FilingRestoreInstruction
	StoredInstructionCount(ctx context.Context, st *store.Store,
		instruction, caseRef, taxpayer, registrationRef string) (int64, error)
	StoredInstructionDelivery(ctx context.Context, st *store.Store,
		instruction, caseRef, taxpayer string) (int64, bool, error)
	StoredFinalPeriodInstruction(ctx context.Context, st *store.Store,
		caseRef string) (FilingFinalPeriodInstruction, error)
	StoredRestoreInstruction(ctx context.Context, st *store.Store,
		caseRef string) (FilingRestoreInstruction, error)
	ReceiveRestoreInstruction(reference string, instruction FilingRestoreInstruction)
	ReceiveFinalPeriodInstruction(ctx context.Context, reference string,
		instruction FilingFinalPeriodInstruction, prepare func(context.Context, FilingFinalPeriodInstruction) error) error
	DeliveryCount() int
	DeliveryOrder(reference string) int
}

// TestNewFilingSimulation builds the Filing simulation for the test harness.
var TestNewFilingSimulation func() FilingSimulationFixture

// TestNewSuspensionFilingAdapter builds the suspension Filing adapter for the
// test harness.
var TestNewSuspensionFilingAdapter func() SuspensionFilingFixture

// FilingInstructionYearEndStub mirrors the simulated consumer instruction
// kind for registration tests.
const FilingInstructionYearEndStub = "stub_period"

// FilingYearEndInstruction mirrors the simulated year end receipt for
// registration tests.
type FilingYearEndInstruction struct {
	Reference        string
	EventID          string
	Amendment        string
	Taxpayer         string
	PreviousYearEnd  string
	NewYearEnd       string
	TaxpayerRevision int
	Instruction      string
	CreatedAt        time.Time
	YearEndPeriod    *domain.YearEndPeriod
}

// FilingScheduleEntry mirrors the simulated schedule projection entry.
type FilingScheduleEntry struct {
	TaxType       string
	Period        string
	PeriodStart   string
	EffectiveDate string
	Registration  string
	EventID       string
	AppliedAt     time.Time
}

// FilingRegistrationInstruction mirrors the simulated registration start
// receipt for registration tests.
type FilingRegistrationInstruction struct {
	FilingCadence   string
	FiscalYearStart string
	Reference       string
	EventID         string
	Application     string
	Registration    string
	Taxpayer        string
	TaxType         string
	EffectiveDate   string
	TIN             string
	AppliedAt       time.Time
}

// FilingBackPeriod mirrors one simulated back-period projection.
type FilingBackPeriod struct {
	Registration  string
	Period        string
	TaxType       string
	Taxpayer      string
	TIN           string
	PeriodStart   string
	PeriodEnd     string
	EffectiveDate string
	EventID       string
	AppliedAt     time.Time
}

// FilingResumptionOutcome mirrors the simulated resumption outcome.
type FilingResumptionOutcome string

const (
	// FilingResumptionApplied mirrors the simulated applied outcome.
	FilingResumptionApplied FilingResumptionOutcome = "applied"
	// FilingResumptionDuplicate mirrors the simulated duplicate outcome.
	FilingResumptionDuplicate FilingResumptionOutcome = "duplicate"
)

// ErrStaleFilingResumption is assigned the simulated consumer's sentinel error
// by the external test bridge.
var ErrStaleFilingResumption = errors.New("stale filing resumption")

// YearEndFilingConsumerFixture is the simulated year end consumer surface.
type YearEndFilingConsumerFixture interface {
	Receive(ctx context.Context, destination string, event outbox.Event) error
	Instructions(ctx context.Context) ([]FilingYearEndInstruction, error)
}

// FilingResumptionConsumerFixture is the simulated resumption consumer surface.
type FilingResumptionConsumerFixture interface {
	Receive(ctx context.Context, destination string, event outbox.Event) error
	Entries(ctx context.Context, taxType string) ([]FilingScheduleEntry, error)
}

// FilingRegistrationConsumerFixture is the simulated registration start
// consumer surface.
type FilingRegistrationConsumerFixture interface {
	Receive(ctx context.Context, destination string, event outbox.Event) error
	Instructions(ctx context.Context) ([]FilingRegistrationInstruction, error)
	BackPeriods(ctx context.Context, registration string) ([]FilingBackPeriod, error)
}

// TestNewYearEndFilingConsumer builds the simulated year end consumer.
var TestNewYearEndFilingConsumer func(*store.Store, clock.Clock) YearEndFilingConsumerFixture

// TestNewFilingResumptionConsumer builds the simulated resumption consumer.
var TestNewFilingResumptionConsumer func(*store.Store, clock.Clock) FilingResumptionConsumerFixture

// TestNewFilingRegistrationConsumer builds the simulated registration start
// consumer.
var TestNewFilingRegistrationConsumer func(*store.Store, clock.Clock) FilingRegistrationConsumerFixture

// NewYearEndFilingConsumer reaches the simulated consumer through the bridge.
func NewYearEndFilingConsumer(st *store.Store, c clock.Clock) YearEndFilingConsumerFixture {
	if TestNewYearEndFilingConsumer == nil {
		panic("year end Filing consumer test harness is not wired")
	}
	return TestNewYearEndFilingConsumer(st, c)
}

// NewFilingResumptionConsumer reaches the simulated consumer through the bridge.
func NewFilingResumptionConsumer(st *store.Store, c clock.Clock) FilingResumptionConsumerFixture {
	if TestNewFilingResumptionConsumer == nil {
		panic("resumption Filing consumer test harness is not wired")
	}
	return TestNewFilingResumptionConsumer(st, c)
}

// NewFilingRegistrationConsumer reaches the simulated consumer through the bridge.
func NewFilingRegistrationConsumer(st *store.Store, c clock.Clock) FilingRegistrationConsumerFixture {
	if TestNewFilingRegistrationConsumer == nil {
		panic("registration start Filing consumer test harness is not wired")
	}
	return TestNewFilingRegistrationConsumer(st, c)
}

// TestNewOpenedPeriodsPort builds the Filing opened-periods port for the test
// harness.
var TestNewOpenedPeriodsPort func() OpenedPeriodsPort
