package registration

import "context"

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

// TestNewOpenedPeriodsPort builds the Filing opened-periods port for the test
// harness.
var TestNewOpenedPeriodsPort func() OpenedPeriodsPort
