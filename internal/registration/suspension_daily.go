package registration

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
)

// recheckSuspensionClearanceTx re-evaluates every pending suspension case on
// the daily run: open Audit and Enforcement cases, unposted returns and
// balances. All task and notice writes share the daily transaction and their
// stable idempotency keys, so repeating or replaying the run converges on the
// same persisted tasks, escalations and case states.
func (s *Service) recheckSuspensionClearanceTx(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID string, now time.Time, result *DueWorkResult) error {
	cases, err := loadPendingSuspensionCases(ctx, tx)
	if err != nil {
		return err
	}
	for i := range cases {
		if err := ctx.Err(); err != nil {
			return err
		}
		c := cases[i]
		due := c.FinalChecker != "" && c.StartDate <= suspensionToday(now, s.pack)
		data, err := loadSuspensionContext(ctx, tx, c, due)
		if err != nil {
			return fmt.Errorf("recheck suspension case %s: %w", c.Reference, err)
		}
		evaluated, err := s.applySuspensionCaseEvaluationTx(ctx, tx, actor, requestID, c, data, now)
		if err != nil {
			return fmt.Errorf("recheck suspension case %s: %w", c.Reference, err)
		}
		if due && evaluated.State == SuspensionCaseStateCleared {
			if _, err := s.executeSuspensionTx(ctx, tx, suspensionExecuteInput{
				actor: actor, requestID: requestID, c: evaluated, data: data, checks: evaluated.Checks, now: now,
			}); err != nil {
				return fmt.Errorf("start suspension %s: %w", c.Reference, err)
			}
		}
		result.Order = append(result.Order, DailyWorkStep{
			Stage:     stageRecheckSuspensionClearance,
			Kind:      suspensionClearanceRecheckKind,
			Target:    evaluated.Reference,
			Reference: evaluated.Registration,
		})
	}
	return nil
}
