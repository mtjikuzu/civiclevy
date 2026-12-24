package registration_test

import (
	"context"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/registration"
	simulatedfiling "github.com/mtjikuzu/civiclevy/internal/simulated/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func init() {
	registration.TestNewFilingSimulation = func() registration.FilingSimulationFixture {
		return simulatedfiling.NewLocalFilingSimulation()
	}
	registration.TestNewSuspensionFilingAdapter = func() registration.SuspensionFilingFixture {
		return simulatedfiling.NewLocalSuspensionFilingAdapter()
	}
	registration.ErrStaleFilingResumption = simulatedfiling.ErrStaleFilingResumption
	registration.TestNewYearEndFilingConsumer = func(st *store.Store, c clock.Clock) registration.YearEndFilingConsumerFixture {
		return yearEndConsumerBridge{YearEndConsumer: simulatedfiling.NewYearEndConsumer(st, c)}
	}
	registration.TestNewFilingResumptionConsumer = func(st *store.Store, c clock.Clock) registration.FilingResumptionConsumerFixture {
		return resumptionConsumerBridge{ResumptionConsumer: simulatedfiling.NewResumptionConsumer(st, c)}
	}
	registration.TestNewFilingRegistrationConsumer = func(st *store.Store, c clock.Clock) registration.FilingRegistrationConsumerFixture {
		return registrationConsumerBridge{RegistrationConsumer: simulatedfiling.NewRegistrationConsumer(st, c)}
	}
	registration.TestNewOpenedPeriodsPort = func() registration.OpenedPeriodsPort {
		return simulatedfiling.NewLocalScheduleProjection()
	}
}

type yearEndConsumerBridge struct {
	*simulatedfiling.YearEndConsumer
}

func (b yearEndConsumerBridge) Instructions(ctx context.Context) ([]registration.FilingYearEndInstruction, error) {
	items, err := b.YearEndConsumer.Instructions(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]registration.FilingYearEndInstruction, 0, len(items))
	for _, item := range items {
		out = append(out, registration.FilingYearEndInstruction{
			Reference: item.Reference, EventID: item.EventID, Amendment: item.Amendment,
			Taxpayer: item.Taxpayer, PreviousYearEnd: item.PreviousYearEnd, NewYearEnd: item.NewYearEnd,
			TaxpayerRevision: item.TaxpayerRevision, Instruction: item.Instruction,
			CreatedAt: item.CreatedAt, YearEndPeriod: item.YearEndPeriod,
		})
	}
	return out, nil
}

type resumptionConsumerBridge struct {
	*simulatedfiling.ResumptionConsumer
}

func (b resumptionConsumerBridge) Entries(ctx context.Context, taxType string) ([]registration.FilingScheduleEntry, error) {
	items, err := b.ResumptionConsumer.Entries(ctx, taxType)
	if err != nil {
		return nil, err
	}
	out := make([]registration.FilingScheduleEntry, 0, len(items))
	for _, item := range items {
		out = append(out, registration.FilingScheduleEntry{
			TaxType: item.TaxType, Period: item.Period, PeriodStart: item.PeriodStart,
			EffectiveDate: item.EffectiveDate, Registration: item.Registration,
			EventID: item.EventID, AppliedAt: item.AppliedAt,
		})
	}
	return out, nil
}

type registrationConsumerBridge struct {
	*simulatedfiling.RegistrationConsumer
}

func (b registrationConsumerBridge) Instructions(ctx context.Context) ([]registration.FilingRegistrationInstruction, error) {
	items, err := b.RegistrationConsumer.Instructions(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]registration.FilingRegistrationInstruction, 0, len(items))
	for _, item := range items {
		out = append(out, registration.FilingRegistrationInstruction{
			FilingCadence: item.FilingCadence, FiscalYearStart: item.FiscalYearStart,
			Reference: item.Reference, EventID: item.EventID, Application: item.Application,
			Registration: item.Registration, Taxpayer: item.Taxpayer, TaxType: item.TaxType,
			EffectiveDate: item.EffectiveDate, TIN: item.TIN, AppliedAt: item.AppliedAt,
		})
	}
	return out, nil
}

func (b registrationConsumerBridge) BackPeriods(ctx context.Context, ref string) ([]registration.FilingBackPeriod, error) {
	items, err := b.RegistrationConsumer.BackPeriods(ctx, ref)
	if err != nil {
		return nil, err
	}
	out := make([]registration.FilingBackPeriod, 0, len(items))
	for _, item := range items {
		out = append(out, registration.FilingBackPeriod{
			Registration: item.Registration, Period: item.Period, TaxType: item.TaxType,
			Taxpayer: item.Taxpayer, TIN: item.TIN, PeriodStart: item.PeriodStart,
			PeriodEnd: item.PeriodEnd, EffectiveDate: item.EffectiveDate,
			EventID: item.EventID, AppliedAt: item.AppliedAt,
		})
	}
	return out, nil
}
