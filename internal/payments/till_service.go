package payments

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// TillDeps are the dependencies for the till service.
type TillDeps struct {
	Store  *Store
	Pack   *countrypack.Pack
	Clock  clock.Clock
	Writer *audit.Writer
}

// TillService creates tills and moves cashier sessions through their states.
type TillService struct {
	store  *Store
	pack   *countrypack.Pack
	clock  clock.Clock
	writer *audit.Writer
}

// NewTillService builds the till service.
func NewTillService(deps TillDeps) *TillService {
	writer := deps.Writer
	if writer == nil && deps.Clock != nil {
		writer = audit.NewWriter(deps.Clock)
	}
	return &TillService{
		store: deps.Store, pack: deps.Pack, clock: deps.Clock, writer: writer,
	}
}

func (s *TillService) available() error {
	if s == nil || s.store == nil || s.pack == nil || s.clock == nil || s.writer == nil {
		return domain.ErrUnavailable
	}
	return nil
}

func (s *TillService) permitted(actor auth.Principal, permission string) bool {
	return packPermits(s.pack, actor, permission)
}

func packPermits(pack *countrypack.Pack, actor auth.Principal, permission string) bool {
	if pack == nil {
		return false
	}
	return slices.ContainsFunc(pack.Permissions[permission], func(role string) bool {
		return actor.HasRole(auth.Role(role))
	})
}

func (s *TillService) requireSupervisor(actor auth.Principal) error {
	if actor.ID == "" {
		return domain.ErrForbidden
	}
	if !s.permitted(actor, PermissionSuperviseTill) {
		return domain.NewForbidden(domain.ReasonRoleMissing, tillRolesPointer,
			tillSupervisorRoleDetail)
	}
	return nil
}

// CreateTill registers a till in the caller's office.
func (s *TillService) CreateTill(ctx context.Context, actor auth.Principal,
	requestID string,
) (Till, error) {
	if err := s.available(); err != nil {
		return Till{}, err
	}
	if err := s.requireSupervisor(actor); err != nil {
		return Till{}, err
	}
	office := strings.TrimSpace(string(actor.Office))
	if office == "" {
		return Till{}, domain.NewForbidden(domain.ReasonRoleMissing, tillOfficePointer,
			tillOfficeRequiredDetail)
	}
	row := storedTill{Reference: newTillReference(), Office: office, CreatedAt: s.clock.Now().UTC()}
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := insertTill(ctx, tx, row); err != nil {
			return err
		}
		return s.writeHistory(ctx, tx, tillRecord(row, actor, requestID, s.pack.Edition), row)
	})
	if err != nil {
		return Till{}, err
	}
	return tillView(row), nil
}

// prepareSessionInput carries the supervisor's prepared session command.
type prepareSessionInput struct {
	Actor         auth.Principal
	RequestID     string
	TillReference string
	Amount        string
}

// PrepareSession prepares a cashier session on a till with an opening float.
func (s *TillService) PrepareSession(ctx context.Context, actor auth.Principal,
	requestID, tillRef string, request PrepareTillSessionRequest,
) (TillSession, error) {
	if err := s.available(); err != nil {
		return TillSession{}, err
	}
	if err := s.requireSupervisor(actor); err != nil {
		return TillSession{}, err
	}
	amount, issue := tillFloatAmount(s.pack, request.Float)
	if issue != nil {
		return TillSession{}, newPayoutValidationError(*issue)
	}
	in := prepareSessionInput{
		Actor: actor, RequestID: requestID,
		TillReference: strings.TrimSpace(tillRef), Amount: amount,
	}
	return s.runTillSessionTx(ctx, func(ctx context.Context, tx pgx.Tx) (TillSession, error) {
		return s.prepareSessionTx(ctx, tx, in)
	})
}

func (s *TillService) prepareSessionTx(ctx context.Context, tx pgx.Tx,
	in prepareSessionInput,
) (TillSession, error) {
	till, found, err := loadTill(ctx, tx, in.TillReference)
	if err != nil {
		return TillSession{}, err
	}
	if !found {
		return TillSession{}, domain.ErrNotFound
	}
	open, err := tillHasOpenSession(ctx, tx, till.Reference, "")
	if err != nil {
		return TillSession{}, err
	}
	if open {
		return TillSession{}, domain.NewConflict(domain.ReasonTillAlreadyOpen, tillPointer,
			tillAlreadyOpenDetail)
	}
	row := s.preparedSessionRow(till.Reference, string(in.Actor.ID), in.Amount)
	if err := insertTillSession(ctx, tx, row); err != nil {
		return TillSession{}, err
	}
	record := tillSessionRecord(row, in.Actor, in.RequestID, tillSessionPreparedAction, "",
		[]string{tillTillField, tillFloatField, tillStateField})
	if err := s.writeHistory(ctx, tx, record, row); err != nil {
		return TillSession{}, err
	}
	return tillSessionView(row, true), nil
}

func (s *TillService) preparedSessionRow(till, supervisor, amount string) storedTillSession {
	now := s.clock.Now().UTC()
	return storedTillSession{
		Reference: newTillSessionReference(), Till: till, Supervisor: supervisor,
		FloatAmount: amount, ExpectedCash: amount, PackVersion: s.pack.Edition,
		State: string(TillSessionStatePrepared), Revision: 1,
		PreparedAt: now, UpdatedAt: now,
	}
}

// sessionMove carries one cashier session state change.
type sessionMove struct {
	Actor     auth.Principal
	RequestID string
	Reference string
}

// OpenSession opens a prepared session for the calling cashier.
func (s *TillService) OpenSession(ctx context.Context, actor auth.Principal,
	requestID, sessionRef string,
) (TillSession, error) {
	if err := s.available(); err != nil {
		return TillSession{}, err
	}
	in := sessionMove{Actor: actor, RequestID: requestID, Reference: strings.TrimSpace(sessionRef)}
	return s.runTillSessionTx(ctx, func(ctx context.Context, tx pgx.Tx) (TillSession, error) {
		return s.openSessionTx(ctx, tx, in)
	})
}

func (s *TillService) openSessionTx(ctx context.Context, tx pgx.Tx,
	in sessionMove,
) (TillSession, error) {
	row, err := lockSession(ctx, tx, in.Reference)
	if err != nil {
		return TillSession{}, err
	}
	if err := s.authorizeCashier(in.Actor, row); err != nil {
		return TillSession{}, err
	}
	action, err := TillSessionState(row.State).Transition(TillSessionStateOpen)
	if err != nil {
		return TillSession{}, err
	}
	updated, err := s.openedSession(ctx, tx, row, string(in.Actor.ID))
	if err != nil {
		return TillSession{}, err
	}
	if err := updateTillSession(ctx, tx, row.Revision, updated); err != nil {
		return TillSession{}, err
	}
	record := tillSessionRecord(updated, in.Actor, in.RequestID, action, row.State,
		[]string{tillStateField, tillCashierField, tillOpenedAtField})
	if err := s.writeHistory(ctx, tx, record, updated); err != nil {
		return TillSession{}, err
	}
	return tillSessionView(updated, false), nil
}

func lockSession(ctx context.Context, tx pgx.Tx, reference string) (storedTillSession, error) {
	row, found, err := lockTillSession(ctx, tx, reference)
	if err != nil {
		return storedTillSession{}, err
	}
	if !found {
		return storedTillSession{}, domain.ErrNotFound
	}
	return row, nil
}

func (s *TillService) openedSession(ctx context.Context, tx pgx.Tx, row storedTillSession,
	cashier string,
) (storedTillSession, error) {
	if err := s.ensureTillAvailable(ctx, tx, row); err != nil {
		return storedTillSession{}, err
	}
	if err := s.ensureCashierAvailable(ctx, tx, cashier, row.Reference); err != nil {
		return storedTillSession{}, err
	}
	return openedSessionRow(row, cashier, s.clock.Now().UTC()), nil
}

func (s *TillService) ensureTillAvailable(ctx context.Context, tx pgx.Tx,
	row storedTillSession,
) error {
	open, err := tillHasOpenSession(ctx, tx, row.Till, row.Reference)
	if err != nil {
		return err
	}
	if open {
		return domain.NewConflict(domain.ReasonTillAlreadyOpen, tillPointer, tillAlreadyOpenDetail)
	}
	return nil
}

func (s *TillService) ensureCashierAvailable(ctx context.Context, tx pgx.Tx,
	cashier, reference string,
) error {
	open, err := cashierHasOpenSession(ctx, tx, cashier, reference)
	if err != nil {
		return err
	}
	if open {
		return domain.NewConflict(domain.ReasonCashierHasOpenTill, tillCashierPointer,
			tillCashierHasOpenTillDetail)
	}
	return nil
}

func openedSessionRow(row storedTillSession, cashier string, at time.Time) storedTillSession {
	opened := at
	row.State = string(TillSessionStateOpen)
	row.Cashier = cashier
	row.OpenedAt = &opened
	row.SuspendedAt = nil
	row.SuspensionCause = ""
	row.UpdatedAt = at
	row.Revision++
	return row
}

// SuspendSession suspends an open session. The session's cashier suspends it
// manually or on logout, while a till supervisor may force-suspend it.
func (s *TillService) SuspendSession(ctx context.Context, actor auth.Principal,
	requestID, sessionRef string, request SuspendTillSessionRequest,
) (TillSession, error) {
	if err := s.available(); err != nil {
		return TillSession{}, err
	}
	in := sessionMove{Actor: actor, RequestID: requestID, Reference: strings.TrimSpace(sessionRef)}
	return s.runTillSessionTx(ctx, func(ctx context.Context, tx pgx.Tx) (TillSession, error) {
		return s.suspendSessionTx(ctx, tx, in, request.Cause)
	})
}

func (s *TillService) suspendSessionTx(ctx context.Context, tx pgx.Tx,
	in sessionMove, rawCause string,
) (TillSession, error) {
	row, err := lockSession(ctx, tx, in.Reference)
	if err != nil {
		return TillSession{}, err
	}
	forced, err := s.authorizeSuspend(in.Actor, row)
	if err != nil {
		return TillSession{}, err
	}
	cause, ok := tillSuspensionCause(rawCause, forced)
	if !ok {
		return TillSession{}, newPayoutValidationError(api.FieldError{
			Pointer: tillCausePointer, Reason: tillInvalidCauseReason,
			Detail: tillInvalidCauseDetail,
		})
	}
	action, err := TillSessionState(row.State).Transition(TillSessionStateSuspended)
	if err != nil {
		return TillSession{}, err
	}
	updated := suspendedSessionRow(row, cause, s.clock.Now().UTC())
	if err := updateTillSession(ctx, tx, row.Revision, updated); err != nil {
		return TillSession{}, err
	}
	record := tillSessionRecord(updated, in.Actor, in.RequestID, action, row.State,
		[]string{tillStateField, tillSuspendedAtField, tillSuspensionCauseField})
	if err := s.writeHistory(ctx, tx, record, updated); err != nil {
		return TillSession{}, err
	}
	return tillSessionView(updated, forced), nil
}

func suspendedSessionRow(row storedTillSession, cause string, at time.Time) storedTillSession {
	suspended := at
	row.State = string(TillSessionStateSuspended)
	row.SuspendedAt = &suspended
	row.SuspensionCause = cause
	row.UpdatedAt = at
	row.Revision++
	return row
}

// ResumeSession resumes a suspended session for its cashier.
func (s *TillService) ResumeSession(ctx context.Context, actor auth.Principal,
	requestID, sessionRef string,
) (TillSession, error) {
	if err := s.available(); err != nil {
		return TillSession{}, err
	}
	in := sessionMove{Actor: actor, RequestID: requestID, Reference: strings.TrimSpace(sessionRef)}
	return s.runTillSessionTx(ctx, func(ctx context.Context, tx pgx.Tx) (TillSession, error) {
		return s.resumeSessionTx(ctx, tx, in)
	})
}

func (s *TillService) resumeSessionTx(ctx context.Context, tx pgx.Tx,
	in sessionMove,
) (TillSession, error) {
	row, err := lockSession(ctx, tx, in.Reference)
	if err != nil {
		return TillSession{}, err
	}
	if err := s.authorizeCashier(in.Actor, row); err != nil {
		return TillSession{}, err
	}
	action, err := TillSessionState(row.State).Transition(TillSessionStateOpen)
	if err != nil {
		return TillSession{}, err
	}
	if err := s.ensureTillAvailable(ctx, tx, row); err != nil {
		return TillSession{}, err
	}
	if err := s.ensureCashierAvailable(ctx, tx, row.Cashier, row.Reference); err != nil {
		return TillSession{}, err
	}
	updated := resumedSessionRow(row, s.clock.Now().UTC())
	if err := updateTillSession(ctx, tx, row.Revision, updated); err != nil {
		return TillSession{}, err
	}
	record := tillSessionRecord(updated, in.Actor, in.RequestID, action, row.State,
		[]string{tillStateField, tillSuspendedAtField, tillSuspensionCauseField})
	if err := s.writeHistory(ctx, tx, record, updated); err != nil {
		return TillSession{}, err
	}
	return tillSessionView(updated, false), nil
}

func resumedSessionRow(row storedTillSession, at time.Time) storedTillSession {
	row.State = string(TillSessionStateOpen)
	row.SuspendedAt = nil
	row.SuspensionCause = ""
	row.UpdatedAt = at
	row.Revision++
	return row
}

// GetSession returns one session. The float is shown only to a till
// supervisor and never to a cashier.
func (s *TillService) GetSession(ctx context.Context, actor auth.Principal,
	sessionRef string,
) (TillSession, error) {
	if err := s.available(); err != nil {
		return TillSession{}, err
	}
	row, found, err := loadTillSession(ctx, s.store, strings.TrimSpace(sessionRef))
	if err != nil {
		return TillSession{}, err
	}
	if !found {
		return TillSession{}, domain.ErrNotFound
	}
	showFloat, err := s.authorizeRead(actor, row)
	if err != nil {
		return TillSession{}, err
	}
	return tillSessionView(row, showFloat), nil
}

func (s *TillService) authorizeCashier(actor auth.Principal, row storedTillSession) error {
	return authorizeSessionCashier(s.pack, actor, row)
}

func authorizeSessionCashier(pack *countrypack.Pack, actor auth.Principal,
	row storedTillSession,
) error {
	if actor.ID == "" {
		return domain.ErrForbidden
	}
	if string(actor.ID) == row.Supervisor {
		return domain.NewForbidden(domain.ReasonSupervisorIsCashier, tillSupervisorPointer,
			tillSupervisorIsCashierDetail)
	}
	if !packPermits(pack, actor, PermissionOperateTill) {
		return domain.NewForbidden(domain.ReasonRoleMissing, tillRolesPointer,
			tillCashierRoleDetail)
	}
	if row.Cashier != "" && string(actor.ID) != row.Cashier {
		return domain.NewForbidden(domain.ReasonRoleMissing, tillRolesPointer,
			tillSessionOwnershipDetail)
	}
	return nil
}

func (s *TillService) authorizeSuspend(actor auth.Principal, row storedTillSession) (bool, error) {
	if actor.ID == "" {
		return false, domain.ErrForbidden
	}
	if s.permitted(actor, PermissionSuperviseTill) {
		return true, nil
	}
	if string(actor.ID) == row.Supervisor {
		return false, domain.NewForbidden(domain.ReasonSupervisorIsCashier, tillSupervisorPointer,
			tillSupervisorIsCashierDetail)
	}
	if !s.permitted(actor, PermissionOperateTill) {
		return false, domain.NewForbidden(domain.ReasonRoleMissing, tillRolesPointer,
			tillCashierRoleDetail)
	}
	if string(actor.ID) != row.Cashier {
		return false, domain.NewForbidden(domain.ReasonRoleMissing, tillRolesPointer,
			tillSessionOwnershipDetail)
	}
	return false, nil
}

func (s *TillService) authorizeRead(actor auth.Principal, row storedTillSession) (bool, error) {
	if actor.ID == "" {
		return false, domain.ErrForbidden
	}
	if s.permitted(actor, PermissionSuperviseTill) {
		return true, nil
	}
	if string(actor.ID) == row.Supervisor {
		return false, domain.NewForbidden(domain.ReasonSupervisorIsCashier, tillSupervisorPointer,
			tillSupervisorIsCashierDetail)
	}
	if !s.permitted(actor, PermissionOperateTill) {
		return false, domain.NewForbidden(domain.ReasonRoleMissing, tillRolesPointer,
			tillCashierRoleDetail)
	}
	if row.Cashier == "" || string(actor.ID) != row.Cashier {
		return false, domain.NewForbidden(domain.ReasonRoleMissing, tillRolesPointer,
			tillSessionOwnershipDetail)
	}
	return false, nil
}

func (s *TillService) runTillSessionTx(ctx context.Context,
	run func(context.Context, pgx.Tx) (TillSession, error),
) (TillSession, error) {
	var out TillSession
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		result, err := run(ctx, tx)
		if err != nil {
			return err
		}
		out = result
		return nil
	})
	if err != nil {
		return TillSession{}, err
	}
	return out, nil
}

func (s *TillService) writeHistory(ctx context.Context, tx pgx.Tx,
	record audit.HistoryRecord, after any,
) error {
	return WriteHistory(ctx, tx, s.writer, HistoryChange{Record: record, After: after})
}

func tillRecord(row storedTill, actor auth.Principal, requestID, edition string) audit.HistoryRecord {
	return audit.HistoryRecord{
		Target: row.Reference, TargetKind: tillTargetKind, TargetRevision: 1,
		Action: tillCreatedAction, Actor: actor.ID, Office: string(actor.Office),
		Outcome: audit.OutcomeSuccess, ChangedFields: []string{fieldOffice},
		Purpose: tillPurpose, BasisReference: edition,
		Channel: channelForPaymentActor(actor), CorrelationReference: requestID,
	}
}

func tillSessionRecord(row storedTillSession, actor auth.Principal, requestID,
	action, previous string, changed []string,
) audit.HistoryRecord {
	return audit.HistoryRecord{
		Target: row.Reference, TargetKind: tillSessionTargetKind,
		TargetRevision: row.Revision, Action: action, Actor: actor.ID,
		Office: string(actor.Office), Outcome: audit.OutcomeSuccess,
		PreviousState: previous, NextState: row.State, ChangedFields: changed,
		Purpose: tillSessionPurpose, BasisReference: row.PackVersion,
		Channel: channelForPaymentActor(actor), CorrelationReference: requestID,
	}
}
