package wiring

import (
	"context"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
)

type filingHandoffHistory struct {
	service *filing.HandoffService
}

func (h filingHandoffHistory) HandoffRequest(ctx context.Context, reference string) ([]byte, error) {
	return h.service.HandoffRequestForService(ctx, reference)
}

// RunAccountingImport replays the simulation's acknowledged handoffs into the
// real journal. Call it again to catch up while the simulation still answers.
func RunAccountingImport(ctx context.Context, stores *Stores, pack *countrypack.Pack, c clock.Clock) (accounting.JobRun, error) {
	if stores == nil || stores.Accounting == nil || stores.Filing == nil || pack == nil || c == nil {
		return accounting.JobRun{}, domain.ErrUnavailable
	}
	history := filingHandoffHistory{service: filing.NewHandoffService(stores.Filing, pack, c)}
	service, err := accountingMovements(stores.Accounting, c, pack, true)
	if err != nil {
		return accounting.JobRun{}, err
	}
	receiver := accounting.HandoffReceiver{Store: stores.Accounting, Service: service,
		Intake: accounting.HandoffIntake{Pack: pack, Clock: c}}
	return receiver.Import(ctx, history)
}
