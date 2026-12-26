package registration_test

import (
	"github.com/mtjikuzu/civiclevy/internal/registration"
	simulatedfiling "github.com/mtjikuzu/civiclevy/internal/simulated/filing"
)

func init() {
	registration.TestNewFilingSimulation = func() registration.FilingSimulationFixture {
		return simulatedfiling.NewLocalFilingSimulation()
	}
	registration.TestNewSuspensionFilingAdapter = func() registration.SuspensionFilingFixture {
		return simulatedfiling.NewLocalSuspensionFilingAdapter()
	}
	registration.TestNewOpenedPeriodsPort = func() registration.OpenedPeriodsFixture {
		return simulatedfiling.NewLocalScheduleProjection()
	}
}
