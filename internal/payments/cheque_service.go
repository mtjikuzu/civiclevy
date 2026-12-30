package payments

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// ChequeDeps are the dependencies for the cheque register service.
type ChequeDeps struct {
	Store  *Store
	Pack   *countrypack.Pack
	Clock  clock.Clock
	Writer *audit.Writer
}

// ChequeService reads the cheque register.
type ChequeService struct {
	store  *Store
	pack   *countrypack.Pack
	clock  clock.Clock
	writer *audit.Writer
}

// NewChequeService builds the cheque register service.
func NewChequeService(deps ChequeDeps) *ChequeService {
	writer := deps.Writer
	if writer == nil && deps.Clock != nil {
		writer = audit.NewWriter(deps.Clock)
	}
	return &ChequeService{
		store: deps.Store, pack: deps.Pack, clock: deps.Clock, writer: writer,
	}
}

func (s *ChequeService) available() error {
	if s == nil || s.store == nil || s.clock == nil || s.writer == nil {
		return domain.ErrUnavailable
	}
	return nil
}

// Get returns one cheque from the register to Payments staff and records the
// read.
func (s *ChequeService) Get(ctx context.Context, actor auth.Principal,
	requestID, reference string,
) (Cheque, error) {
	if err := s.available(); err != nil {
		return Cheque{}, err
	}
	if !hasPaymentStaffRole(actor) {
		return Cheque{}, domain.NewForbidden(domain.ReasonRoleMissing,
			"/roles", paymentRoleRequiredDetail)
	}
	reference = strings.TrimSpace(reference)
	if reference == "" {
		return Cheque{}, domain.ErrNotFound
	}
	var view Cheque
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		loaded, found, err := loadChequeView(ctx, tx, reference)
		if err != nil {
			return err
		}
		if !found {
			return domain.ErrNotFound
		}
		view = loaded
		return s.writer.RecordRead(ctx, tx, audit.Event{
			Actor: actor.ID, Office: string(actor.Office),
			Channel: channelForPaymentActor(actor), Purpose: audit.PurposeReadDetail,
			Correlation: requestID, Target: reference, TargetKind: chequeTargetKind,
		})
	})
	if err != nil {
		return Cheque{}, err
	}
	return view, nil
}

// List returns every cheque in the register to Payments staff in stable order
// and records the read.
func (s *ChequeService) List(ctx context.Context, actor auth.Principal,
	requestID string,
) ([]Cheque, error) {
	if err := s.available(); err != nil {
		return nil, err
	}
	if !hasPaymentStaffRole(actor) {
		return nil, domain.NewForbidden(domain.ReasonRoleMissing,
			"/roles", paymentRoleRequiredDetail)
	}
	var cheques []Cheque
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		loaded, err := listChequeViews(ctx, tx)
		if err != nil {
			return err
		}
		cheques = loaded
		return s.writer.RecordRead(ctx, tx, audit.Event{
			Actor: actor.ID, Office: string(actor.Office),
			Channel: channelForPaymentActor(actor), Purpose: audit.PurposeReadSearch,
			Correlation: requestID, Target: "cheque-register", TargetKind: chequeTargetKind,
		})
	})
	if err != nil {
		return nil, err
	}
	return cheques, nil
}

// recordDepositedChequeTx registers one cheque as received and joins it to
// the counter payment's deposit slip so it becomes deposited.
func recordDepositedChequeTx(ctx context.Context, tx pgx.Tx, writer *audit.Writer,
	cmd counterPaymentCommand, paymentReference string,
) error {
	row := storedCheque{
		Reference: newChequeReference(), Payment: paymentReference,
		Drawer: cmd.value.Cheque.Drawer, DrawerBank: cmd.value.Cheque.DrawerBank,
		ChequeNumber: cmd.value.Cheque.ChequeNumber, Kind: cmd.value.Cheque.Kind,
		MaturityDay: cmd.value.Cheque.MaturityDay, State: string(ChequeStateReceived),
		Revision: 1, CreatedAt: cmd.now, UpdatedAt: cmd.now,
	}
	if err := insertChequeRow(ctx, tx, row); err != nil {
		return err
	}
	if err := writeChequeHistory(ctx, tx, writer, cmd, row, nil, chequeReceivedAction); err != nil {
		return err
	}
	after := row
	after.State = string(ChequeStateDeposited)
	after.Revision = row.Revision + 1
	after.UpdatedAt = cmd.now
	if err := updateChequeState(ctx, tx, after, row.Revision); err != nil {
		return err
	}
	return writeChequeHistory(ctx, tx, writer, cmd, after, &row, chequeDepositedAction)
}

func writeChequeHistory(ctx context.Context, tx pgx.Tx, writer *audit.Writer,
	cmd counterPaymentCommand, after storedCheque, before *storedCheque, action string,
) error {
	previous := ""
	if before != nil {
		previous = before.State
	}
	record := audit.HistoryRecord{
		Target: after.Reference, TargetKind: chequeTargetKind,
		TargetRevision: after.Revision, Action: action,
		Actor: cmd.actor.ID, Office: string(cmd.actor.Office),
		Outcome: audit.OutcomeSuccess, NextState: after.State,
		ChangedFields: []string{fieldState}, Purpose: chequePurpose,
		BasisReference: cmd.value.PackVersion, Channel: channelForPaymentActor(cmd.actor),
		CorrelationReference: cmd.requestID,
	}
	if before != nil {
		record.PreviousRevision = after.Revision - 1
		record.PreviousState = previous
	}
	return WriteHistory(ctx, tx, writer, HistoryChange{
		Record: record, Before: before, After: after,
	})
}

// clearChequeStateTx moves one deposited cheque to cleared with its history.
func clearChequeStateTx(ctx context.Context, tx pgx.Tx, writer *audit.Writer,
	row storedCheque, cmd clearCommand, packVersion string,
) error {
	action, err := ChequeState(row.State).Transition(ChequeStateCleared)
	if err != nil {
		return err
	}
	after := row
	after.State = string(ChequeStateCleared)
	after.Revision = row.Revision + 1
	after.UpdatedAt = cmd.now
	if err := updateChequeState(ctx, tx, after, row.Revision); err != nil {
		return err
	}
	record := audit.HistoryRecord{
		Target: after.Reference, TargetKind: chequeTargetKind,
		TargetRevision: after.Revision, PreviousRevision: row.Revision,
		Action: action, Actor: cmd.actor.ID, Office: string(cmd.actor.Office),
		Outcome: audit.OutcomeSuccess, PreviousState: row.State, NextState: after.State,
		ChangedFields: []string{fieldState}, Purpose: chequePurpose,
		BasisReference: packVersion, Channel: channelForPaymentActor(cmd.actor),
		CorrelationReference: cmd.requestID,
	}
	return WriteHistory(ctx, tx, writer, HistoryChange{
		Record: record, Before: row, After: after, JobRun: cmd.jobRun,
	})
}
