package registration

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// Suspension monitor states persisted on a type status request.
const (
	MonitorStateNone       = "none"
	MonitorStateMonitoring = "monitoring"
	MonitorStateReminded   = "reminded"
	MonitorStateSatisfied  = "satisfied"
	MonitorStateCancelled  = "cancelled"
)

const (
	defaultSuspensionReminderDays = 7
	defaultSuspensionCancelDays   = 15
	suspensionCancellationReason  = "auto_cancelled_outstanding_returns"
	suspensionReminderReason      = "suspension_reminder"
)

func positiveDays(value, fallback int) int {
	if value > 0 {
		return value
	}
	return fallback
}

// suspensionReminderDays returns the pack reminder delay, defaulting to the
// reference pack value when a custom pack leaves it unset.
func (s *Service) suspensionReminderDays() int {
	if s.pack == nil {
		return defaultSuspensionReminderDays
	}
	return positiveDays(s.pack.Scheduling.SuspensionReminderDays, defaultSuspensionReminderDays)
}

// suspensionCancelDays returns the pack cancellation delay, defaulting to the
// reference pack value when a custom pack leaves it unset.
func (s *Service) suspensionCancelDays() int {
	if s.pack == nil {
		return defaultSuspensionCancelDays
	}
	return positiveDays(s.pack.Scheduling.SuspensionCancelDays, defaultSuspensionCancelDays)
}

func addCalendarDays(day string, days int) (string, error) {
	parsed, err := parseDay(day)
	if err != nil {
		return "", err
	}
	return parsed.AddDate(0, 0, days).Format("2006-01-02"), nil
}

// prepareSuspensionMonitoring prepares any missing pre-populated returns
// through the proposed suspension date, then reads the prerequisite returns
// due through that date, exposes them on the request and starts the pack
// reminder and cancellation timers when anything remains outstanding.
func (s *Service) prepareSuspensionMonitoring(ctx context.Context, data typeActionContext,
	proposed, eventDate, today string, now time.Time, statusReq *TypeStatusRequest) error {
	if proposed != TypeStatusProposalSuspended {
		return nil
	}
	proposedDate := eventDate
	if proposedDate == "" {
		proposedDate = today
	}
	statusReq.EventDate = proposedDate
	acknowledgedAt := now.UTC()
	statusReq.AcknowledgedAt = &acknowledgedAt
	statusReq.MonitorState = MonitorStateNone
	if err := s.prepareMissingReturns(ctx, data.taxpayer.Reference, data.taxpayer.TIN,
		data.reg.Type, proposedDate); err != nil {
		return err
	}
	outstanding, err := s.loadOutstandingReturns(ctx, data.taxpayer.Reference, data.taxpayer.TIN,
		data.reg.Type, proposedDate)
	if err != nil {
		return err
	}
	statusReq.OutstandingReturns = outstanding
	if len(outstanding) == 0 {
		return nil
	}
	reminderDue, err := addCalendarDays(today, s.suspensionReminderDays())
	if err != nil {
		return err
	}
	cancelDue, err := addCalendarDays(today, s.suspensionCancelDays())
	if err != nil {
		return err
	}
	statusReq.ReminderDueDate = reminderDue
	statusReq.CancelDueDate = cancelDue
	statusReq.MonitorState = MonitorStateMonitoring
	return nil
}

func loadDueSuspensionMonitorRows(ctx context.Context, db store.DBTX, day string, packs ...*countrypack.Pack) ([]TypeStatusRequest, error) {
	parsed, err := parseDay(day)
	if err != nil {
		return nil, err
	}
	rows, err := db.Query(ctx,
		typeStatusRequestSelect+` WHERE decision_state = 'pending'
		   AND proposed_state = 'suspended'
		   AND cancel_due_on IS NOT NULL
		   AND monitor_closed_at IS NULL
		   AND (reminder_due_on <= $1 OR cancel_due_on <= $1)
		 ORDER BY created_at, reference
		 FOR UPDATE SKIP LOCKED`, parsed,
	)
	if err != nil {
		return nil, fmt.Errorf("load due suspension monitor requests: %w", err)
	}
	defer rows.Close()
	out := make([]TypeStatusRequest, 0)
	for rows.Next() {
		r, scanErr := scanTypeStatusRequest(rows, packs...)
		if scanErr != nil {
			return nil, fmt.Errorf("scan suspension monitor request: %w", scanErr)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate suspension monitor requests: %w", err)
	}
	return out, nil
}

func markStatusRequestReminded(ctx context.Context, db store.DBTX, reference string, now time.Time) (bool, error) {
	tag, err := db.Exec(ctx,
		`UPDATE type_registration_status_request
		 SET reminder_sent_at = $2, monitor_state = $3, updated_at = $2
		 WHERE reference = $1 AND decision_state = 'pending'
		   AND reminder_sent_at IS NULL AND monitor_closed_at IS NULL`,
		reference, now, MonitorStateReminded,
	)
	if err != nil {
		return false, fmt.Errorf("mark suspension reminder sent: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func closeStatusRequestMonitorSatisfied(ctx context.Context, db store.DBTX, reference string, now time.Time) error {
	_, err := db.Exec(ctx,
		`UPDATE type_registration_status_request
		 SET monitor_state = $2, monitor_closed_at = $3, updated_at = $3
		 WHERE reference = $1 AND decision_state = 'pending' AND monitor_closed_at IS NULL`,
		reference, MonitorStateSatisfied, now,
	)
	if err != nil {
		return fmt.Errorf("close satisfied suspension monitor: %w", err)
	}
	return nil
}

func cancelStatusRequestMonitor(ctx context.Context, db store.DBTX, reference string,
	actor domain.PrincipalID, reason string, now time.Time) (bool, error) {
	tag, err := db.Exec(ctx,
		`UPDATE type_registration_status_request
		 SET decision_state = $2, decided_by = $3, decided_at = $4,
		     decision_reason = $5, cancellation_sent_at = $4,
		     monitor_state = $6, monitor_closed_at = $4, updated_at = $4
		 WHERE reference = $1 AND decision_state = 'pending'
		   AND cancellation_sent_at IS NULL`,
		reference, TypeStatusRequestCancelled, string(actor), now, reason, MonitorStateCancelled,
	)
	if err != nil {
		return false, fmt.Errorf("cancel suspension request monitor: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func suspensionProposedDate(req TypeStatusRequest, day string, packs ...*countrypack.Pack) string {
	if validDay(req.EventDate) {
		return req.EventDate
	}
	if !req.CreatedAt.IsZero() {
		var pack *countrypack.Pack
		if len(packs) > 0 {
			pack = packs[0]
		}
		created := localDay(pack, req.CreatedAt)
		if validDay(created) {
			return created
		}
	}
	return day
}

func (s *Service) monitorSuspensionRequestsTx(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID, day string, now time.Time, result *DueWorkResult) error {
	due, err := loadDueSuspensionMonitorRows(ctx, tx, day, s.pack)
	if err != nil {
		return err
	}
	for i := range due {
		if err := s.monitorSuspensionRequestTx(ctx, tx, suspensionMonitorInput{actor: actor, requestID: requestID, day: day, now: now, result: result}, &due[i]); err != nil {
			return err
		}
	}
	return nil
}

func loadSuspensionMonitorTarget(ctx context.Context, tx pgx.Tx,
	statusReq *TypeStatusRequest) (TypeRegistration, TaxpayerSummary, partyRecord, bool, error) {
	reg, found, err := loadTypeRegistrationByReference(ctx, tx, statusReq.Registration, false)
	if err != nil || !found {
		return TypeRegistration{}, TaxpayerSummary{}, partyRecord{}, false, err
	}
	taxpayer, found, err := loadTaxpayerByReference(ctx, tx, reg.Taxpayer)
	if err != nil || !found {
		return TypeRegistration{}, TaxpayerSummary{}, partyRecord{}, false, err
	}
	partyInfo, found, err := loadPartyByReference(ctx, tx, taxpayer.Party, false)
	if err != nil || !found {
		return TypeRegistration{}, TaxpayerSummary{}, partyRecord{}, false, err
	}
	return reg, taxpayer, partyInfo, true, nil
}

func (s *Service) monitorSuspensionRequestTx(ctx context.Context, tx pgx.Tx, in suspensionMonitorInput, statusReq *TypeStatusRequest) error {
	actor, requestID, day, now, result := in.actor, in.requestID, in.day, in.now, in.result
	reg, taxpayer, partyInfo, found, err := loadSuspensionMonitorTarget(ctx, tx, statusReq)
	if err != nil {
		return err
	}
	if !found {
		return nil
	}
	proposedDate := suspensionProposedDate(*statusReq, day, s.pack)
	current, err := s.loadOutstandingReturns(ctx, reg.Taxpayer, taxpayer.TIN, reg.Type, proposedDate)
	if err != nil {
		return err
	}
	captured := trimOutstandingReturns(append([]OutstandingReturn(nil), statusReq.OutstandingReturns...))
	remaining := unfiledPrerequisites(captured, current)
	if len(remaining) == 0 {
		if err := closeStatusRequestMonitorSatisfied(ctx, tx, statusReq.Reference, now); err != nil {
			return err
		}
		return audit.WriteState(ctx, tx, audit.StateChange{Target: statusReq.Reference, Kind: "suspension_monitor", Action: "returns_satisfied", Before: statusReq.MonitorState, After: MonitorStateSatisfied, Correlation: requestID, At: now})
	}
	reminderDue := statusReq.ReminderDueDate != "" && statusReq.ReminderDueDate <= day && statusReq.ReminderSentAt == nil
	cancelDue := statusReq.CancelDueDate != "" && statusReq.CancelDueDate <= day && statusReq.CancellationSentAt == nil
	if reminderDue {
		if err := s.remindSuspensionRequestTx(ctx, tx, suspensionRequestMonitorInput{
			actor: actor, requestID: requestID, now: now, statusReq: statusReq, reg: reg,
			partyInfo: partyInfo, outstanding: remaining, result: result,
		}); err != nil {
			return err
		}
	}
	if cancelDue {
		if err := s.cancelSuspensionRequestTx(ctx, tx, suspensionRequestMonitorInput{
			actor: actor, requestID: requestID, now: now, statusReq: statusReq, reg: reg,
			partyInfo: partyInfo, outstanding: remaining, result: result,
		}); err != nil {
			return err
		}
	}
	return nil
}

type suspensionOwnerNoticeInput struct {
	statusReq   *TypeStatusRequest
	reg         TypeRegistration
	partyInfo   partyRecord
	outstanding []OutstandingReturn
	kind        string
	changed     []string
	previous    string
	next        string
	reason      string
	actor       domain.PrincipalID
	requestID   string
	now         time.Time
}

func (s *Service) appendSuspensionOwnerNoticeTx(ctx context.Context, tx pgx.Tx, in suspensionOwnerNoticeInput) error {
	statusReq, reg, partyInfo := in.statusReq, in.reg, in.partyInfo
	outstanding, kind, changed := in.outstanding, in.kind, in.changed
	previous, next, reason := in.previous, in.next, in.reason
	actor, requestID, now := in.actor, in.requestID, in.now
	_, err := outbox.AppendOwnerNotice(ctx, tx, outbox.OwnerNotice{
		Request:            statusReq.Reference,
		Registration:       reg.Reference,
		Owner:              partyInfo.Owner,
		TaxType:            reg.Type,
		Kind:               kind,
		OutstandingPeriods: outstandingPeriodLabels(outstanding),
		ChangedFields:      changed,
		PreviousState:      previous,
		NextState:          next,
		Revision:           1,
		Reason:             reason,
		Actor:              string(actor),
		Office:             officeOr(partyInfo.Office, fallbackOffice),
		RequestID:          requestID,
		Time:               now,
	})
	return err
}

type suspensionRequestMonitorInput struct {
	actor       auth.Principal
	requestID   string
	now         time.Time
	statusReq   *TypeStatusRequest
	reg         TypeRegistration
	partyInfo   partyRecord
	outstanding []OutstandingReturn
	result      *DueWorkResult
}

func (s *Service) remindSuspensionRequestTx(ctx context.Context, tx pgx.Tx, in suspensionRequestMonitorInput) error {
	actor, requestID, now := in.actor, in.requestID, in.now
	statusReq, reg, partyInfo := in.statusReq, in.reg, in.partyInfo
	outstanding, result := in.outstanding, in.result
	updated, err := markStatusRequestReminded(ctx, tx, statusReq.Reference, now)
	if err != nil {
		return err
	}
	if !updated {
		return nil
	}
	if err := s.appendSuspensionOwnerNoticeTx(ctx, tx, suspensionOwnerNoticeInput{
		statusReq: statusReq, reg: reg, partyInfo: partyInfo, outstanding: outstanding,
		kind: outbox.ActionSuspensionReminder, changed: []string{"reminder_sent_at", "monitor_state"},
		previous: TypeStatusRequestPending, next: TypeStatusRequestPending, reason: suspensionReminderReason,
		actor: actor.ID, requestID: requestID, now: now,
	}); err != nil {
		return err
	}
	if err := s.writeHistory(ctx, tx, historyInput{target: reg.Reference, revision: reg.Revision, action: ActionTypeStatusReminderSent, actor: actor.ID, office: partyInfo.Office, previous: reg.State, next: reg.State, changed: []string{"reminder_sent_at"}, reason: suspensionReminderReason, purpose: taxTypeRegistrationPurpose, channel: channelService, requestID: requestID}); err != nil {
		return err
	}
	statusReq.ReminderSentAt = &now
	if err := audit.WriteState(ctx, tx, audit.StateChange{Target: statusReq.Reference, Kind: "suspension_monitor", Action: ActionTypeStatusReminderSent, Before: statusReq.MonitorState, After: MonitorStateReminded, Reason: suspensionReminderReason, Correlation: requestID, At: now}); err != nil {
		return err
	}
	result.SuspensionRemindersSent++
	return nil
}

func (s *Service) cancelSuspensionRequestTx(ctx context.Context, tx pgx.Tx, in suspensionRequestMonitorInput) error {
	actor, requestID, now := in.actor, in.requestID, in.now
	statusReq, reg, partyInfo := in.statusReq, in.reg, in.partyInfo
	outstanding, result := in.outstanding, in.result
	updated, err := cancelStatusRequestMonitor(ctx, tx, statusReq.Reference, actor.ID,
		suspensionCancellationReason, now)
	if err != nil {
		return err
	}
	if !updated {
		return nil
	}
	if err := s.appendSuspensionOwnerNoticeTx(ctx, tx, suspensionOwnerNoticeInput{
		statusReq: statusReq, reg: reg, partyInfo: partyInfo, outstanding: outstanding,
		kind: outbox.ActionSuspensionCancelled, changed: []string{fieldDecisionState, "cancellation_sent_at", "monitor_state"},
		previous: TypeStatusRequestPending, next: TypeStatusRequestCancelled, reason: suspensionCancellationReason,
		actor: actor.ID, requestID: requestID, now: now,
	}); err != nil {
		return err
	}
	if err := s.writeHistory(ctx, tx, historyInput{target: reg.Reference, revision: reg.Revision, action: ActionTypeStatusCancelled, actor: actor.ID, office: partyInfo.Office, previous: reg.State, next: reg.State, changed: []string{}, reason: suspensionCancellationReason, purpose: taxTypeRegistrationPurpose, channel: channelService, requestID: requestID, registrationReference: reg.Reference, taxpayerReference: reg.Taxpayer, effectiveDate: localDay(s.pack, now)}); err != nil {
		return err
	}
	if err := s.recordTypeDecision(ctx, tx, typeDecisionInput{reg: reg, office: partyInfo.Office, action: DecisionStatusCancelled, actor: actor.ID, reason: suspensionCancellationReason, now: now}); err != nil {
		return err
	}
	if err := audit.WriteState(ctx, tx, audit.StateChange{Target: statusReq.Reference, Kind: "type_registration_status_request", Action: ActionTypeStatusCancelled, Before: TypeStatusRequestPending, After: TypeStatusRequestCancelled, Reason: suspensionCancellationReason, Correlation: requestID, At: now}); err != nil {
		return err
	}
	statusReq.CancellationSentAt = &now
	result.SuspensionCancellations++
	return nil
}
