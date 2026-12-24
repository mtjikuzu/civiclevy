package registration

import (
	"context"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
)

// retryDispatcher is the internal principal the event-delivery loop uses for
// verification and risk alert retries. It has no office, so it is not limited
// to one serving office.
var retryDispatcher = auth.Principal{ID: "retry_dispatcher", Roles: []auth.Role{auth.RoleService}}

// DispatchDueChecks is the event-delivery loop hook for R11c. On each poll it
// expires verification attempts past their deadline and dispatches retries
// whose retry instant has arrived.
func (s *Service) DispatchDueChecks(ctx context.Context) error {
	_, err := s.ProcessDueChecks(ctx, retryDispatcher, s.retryPassID("verification-retry"))
	return err
}

// DispatchDueRiskDeliveries is the event-delivery loop hook for R12b. On each
// poll it retries pending or withheld review alerts whose retry instant has
// arrived, rechecking sharing authority before every attempt.
func (s *Service) DispatchDueRiskDeliveries(ctx context.Context) error {
	_, err := s.ProcessDueRiskDeliveries(ctx, retryDispatcher, s.retryPassID("risk-delivery-retry"))
	return err
}

// retryPassID correlates every history row one poll writes.
func (s *Service) retryPassID(kind string) string {
	return kind + "-" + s.clock.Now().In(time.UTC).Format(time.RFC3339Nano)
}
