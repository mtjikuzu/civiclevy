package registration

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const clearancePending = "pending"

// Only a cleared suspension can execute. Rechecks may both clear a
// previously blocked case and block a case that had passed all checks.
func (c SuspensionCase) transition(next string) (historyInput, error) {
	permitted := map[string][]string{
		clearancePending:                  {SuspensionCaseStateOpened},
		SuspensionCaseStateOpened:         {SuspensionCaseStateChecksRecorded, SuspensionCaseStateBlocked, SuspensionCaseStateCleared, SuspensionCaseStateRejected, SuspensionCaseStateWithdrawn},
		SuspensionCaseStateChecksRecorded: {SuspensionCaseStateBlocked, SuspensionCaseStateCleared, SuspensionCaseStateRejected, SuspensionCaseStateWithdrawn},
		SuspensionCaseStateBlocked:        {SuspensionCaseStateChecksRecorded, SuspensionCaseStateCleared, SuspensionCaseStateRejected, SuspensionCaseStateWithdrawn},
		SuspensionCaseStateCleared:        {SuspensionCaseStateBlocked, SuspensionCaseStateExecuted, SuspensionCaseStateRejected, SuspensionCaseStateWithdrawn},
	}
	if !slices.Contains(permitted[c.State], next) {
		return historyInput{}, domain.NewConflict(domain.ReasonSuspensionStateRefused, "/suspension_case", "suspension case state does not allow this action")
	}
	if next == SuspensionCaseStateCleared || next == SuspensionCaseStateExecuted {
		if nextSuspensionCaseState(c.Checks) != SuspensionCaseStateCleared {
			return historyInput{}, &SuspensionBlockedError{Blocking: blockingCheckNames(c.Checks)}
		}
	}
	return clearanceEvent(c.Reference, c.Revision+1, c.State, next), nil
}

func clearanceEvent(target string, revision int, from, next string) historyInput {
	return historyInput{targetKind: "clearance-case", target: target, previousRevision: revision - 1, revision: revision, action: "clearance_" + next, previous: from, next: next, changed: []string{fieldState}, purpose: "clearance"}
}

func (s *Service) writeClearance(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID string, event historyInput) error {
	event.actor, event.office, event.requestID, event.channel = actor.ID, string(actor.Office), requestID, channelForActor(actor)
	return s.writeHistory(ctx, tx, event)
}

func (s *Service) recordOpenedCase(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID string, c SuspensionCase) error {
	initial := SuspensionCase{Reference: c.Reference, State: clearancePending}
	event, err := initial.transition(c.State)
	if err != nil {
		return err
	}
	return s.writeClearance(ctx, tx, actor, requestID, event)
}

func (s *Service) advanceChecks(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID string, c *SuspensionCase, now time.Time) error {
	next := nextSuspensionCaseState(c.Checks)
	if next == c.State {
		return nil
	}
	event, err := c.transition(next)
	if err != nil {
		return err
	}
	updated, err := transitionSuspensionCaseState(ctx, tx, c.Reference, c.Revision, c.State, next, now)
	if err != nil {
		return err
	}
	if !updated {
		return &SuspensionCaseClosedError{Reference: c.Reference, State: c.State}
	}
	c.State, c.Revision, c.UpdatedAt = next, event.revision, now
	return s.writeClearance(ctx, tx, actor, requestID, event)
}

func (c DeregistrationClearance) transition(next string) (historyInput, error) {
	permitted := map[string][]string{
		clearancePending:                    {DeregistrationClearanceStateBlocked, DeregistrationClearanceStateCleared},
		DeregistrationClearanceStateBlocked: {DeregistrationClearanceStateCleared},
		DeregistrationClearanceStateCleared: {DeregistrationClearanceStateBlocked},
	}
	if !slices.Contains(permitted[c.State], next) {
		return historyInput{}, domain.NewConflict(domain.ReasonClearanceBlocked, pointerClearance, "deregistration clearance state does not allow this action")
	}
	return clearanceEvent("clearance:"+c.CaseReference, c.Revision+1, c.State, next), nil
}
