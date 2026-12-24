package registration

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// DocumentaryRequest decides one offline provider check on the submitted revision.
type DocumentaryRequest struct {
	Revision *int    `json:"revision"`
	Provider string  `json:"provider"`
	Reason   *string `json:"reason"`
	Evidence string  `json:"evidence"`
	Outcome  string  `json:"outcome"`
}

func (r DocumentaryRequest) validate(app Application) error {
	var issues issueList
	revision := parseRevisionValue(r.Revision, &issues)
	parseRequiredReason(r.Reason, &issues)
	if strings.TrimSpace(r.Evidence) == "" {
		issues.add("/evidence", reasonMissing, "documentary evidence is required")
	}
	if strings.TrimSpace(r.Provider) == "" {
		issues.add(pointerProvider, reasonMissing, "provider is required")
	}
	if r.Outcome != passed && r.Outcome != failed {
		issues.add("/outcome", reasonUnknownCode, "expected passed or failed")
	}
	if len(issues) > 0 {
		return validationError(issues)
	}
	if revision != app.Revision {
		return ErrStaleRevision
	}
	if app.State != StateHeld {
		return domain.NewConflict(domain.ReasonInvalidState, pointerState, "application is not held")
	}
	return nil
}

// ReviewDocumentary applies only the reviewed check. Approval remains a separate command.
func (s *Service) ReviewDocumentary(ctx context.Context, actor auth.Principal, requestID, reference string, req DocumentaryRequest) (Application, error) {
	return s.execute(ctx, actor, requestID, purposeDecision, func(ctx context.Context, tx pgx.Tx) (result, error) {
		app, _, err := s.loadForChecker(ctx, tx, actor, reference)
		if err != nil {
			return result{}, err
		}
		if err := req.validate(app); err != nil {
			return result{}, refuse(app.Reference, app.Office, err)
		}
		latest, err := loadLatestChecks(ctx, tx, reference, app.Revision)
		if err != nil {
			return result{}, err
		}
		attempt := latest[req.Provider]
		check, ok := s.checkForProvider(app, req.Provider)
		if !ok || !check.required || !offlineAttempt(attempt) {
			return result{}, refuse(app.Reference, app.Office, domain.NewConflict(domain.ReasonNotAllowed, pointerProvider, "offline check reply is not available for this provider"))
		}
		rc := holdReconcile{Actor: actor.ID, Now: s.clock.Now().UTC(), RequestID: requestID, Channel: channelStaff}
		if err := s.saveDocumentaryReview(ctx, tx, app, attempt, req, rc); err != nil {
			return result{}, err
		}
		if err := s.reconcileApplicationHolds(ctx, tx, &app, rc); err != nil {
			return result{}, err
		}
		return result{app: app}, nil
	})
}

// An initial asynchronous request alone is not an outage. An in-flight
// retry follows a transient failure and may race with the reviewer.
func offlineAttempt(a CheckAttempt) bool {
	return retryableCheckOutcome(a.Outcome) || (a.Outcome == pendingCheck && (a.Attempt > 1 || a.Cycle > 1))
}

func (s *Service) saveDocumentaryReview(ctx context.Context, tx pgx.Tx, app Application, a CheckAttempt, r DocumentaryRequest, rc holdReconcile) error {
	sealed, err := s.protectedKey.Seal([]byte(r.Evidence))
	if err != nil {
		return fmt.Errorf("protect documentary evidence: %w", err)
	}
	_, err = tx.Exec(ctx, `INSERT INTO verification_review
		 (application, revision, provider, cycle, attempt, outcome, decided_by, reason, sealed_evidence, decided_at)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
		a.Application, a.Revision, a.Provider, a.Cycle, a.Attempt, r.Outcome, rc.Actor, *r.Reason, sealed, rc.Now)
	if err != nil {
		return fmt.Errorf("record documentary decision: %w", err)
	}
	if err := clearStaleSchedule(ctx, tx, a.ID, rc.Now); err != nil {
		return err
	}
	return s.audit.WriteHistory(ctx, tx, audit.HistoryRecord{
		Target: app.Reference, TargetRevision: app.Revision, Action: "verification_documentary_review",
		Actor: rc.Actor, Office: app.Office, Outcome: r.Outcome, Reason: *r.Reason, Purpose: a.Provider,
		Channel: rc.Channel, CorrelationReference: rc.RequestID, BasisReference: app.PackVersion,
		ChangedFields: []string{"outcome", "evidence"},
	})
}

func reviewedDelivery(ctx context.Context, db store.DBTX, d CheckResultDelivery) (bool, error) {
	var reviewed bool
	err := db.QueryRow(ctx, `SELECT EXISTS (
		 SELECT 1 FROM verification_review JOIN verification_check c USING (application, revision, provider)
		 WHERE application=$1 AND revision=$2 AND provider=$3 AND c.cycle=$4 AND c.attempt=$5)`,
		d.Application, d.Revision, d.Provider, d.Cycle, d.Attempt).Scan(&reviewed)
	if err != nil {
		return false, fmt.Errorf("check documentary decision: %w", err)
	}
	return reviewed, nil
}
