package paper

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
)

const (
	prepopulatedReferencePrefix = "prepop-"
	prepopulatedTokenPrefix     = "barcode-"
)

type prepopulatedObligation struct {
	reference             string
	registrationReference string
	returnType            string
	periodStart           string
	periodEnd             string
	state                 string
	filedReturn           string
	taxpayerReference     string
	tin                   string
	office                string
	segment               string
	viewState             string
}

type prepopulatedRecord struct {
	view      PrepopulatedReturnView
	office    string
	segment   string
	viewState string
}

// CreatePrepopulated issues a pre-populated return for an obligation in the
// created state. It refuses filed obligations and an obligation that already
// has a pre-populated return.
func (s *Service) CreatePrepopulated(ctx context.Context, actor auth.Principal,
	obligationRef string,
) (PrepopulatedReturnView, error) {
	if err := s.requireAvailable(); err != nil {
		return PrepopulatedReturnView{}, err
	}
	if err := requirePaperStaff(actor, "issue a pre-populated return"); err != nil {
		return PrepopulatedReturnView{}, err
	}
	var out PrepopulatedReturnView
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		record, err := lockPrepopulatedObligation(ctx, tx, obligationRef)
		if err != nil {
			return err
		}
		if record.viewState != filing.ViewReady {
			return registrationViewNotReady()
		}
		if err := s.authorizePrepopulatedActor(actor, record.office, record.segment); err != nil {
			return err
		}
		if err := refusePrepopulatedObligation(record); err != nil {
			return err
		}
		view, err := insertPrepopulatedReturn(ctx, tx, record)
		if err != nil {
			return err
		}
		out = view
		return nil
	})
	if err != nil {
		return PrepopulatedReturnView{}, err
	}
	return out, nil
}

func lockPrepopulatedObligation(ctx context.Context, tx pgx.Tx,
	obligationRef string,
) (prepopulatedObligation, error) {
	var record prepopulatedObligation
	err := tx.QueryRow(ctx,
		`SELECT o.reference, o.registration_reference, o.return_type, o.period_start,
		        o.period_end, o.state, o.filed_return,
		        COALESCE(rv.taxpayer_reference, ''), COALESCE(rv.tin, ''),
		        COALESCE(rv.office, ''), COALESCE(rv.segment, ''),
		        COALESCE(rv.view_state, '')
		 FROM obligation o
		 LEFT JOIN registration_view rv
		   ON rv.registration_reference = o.registration_reference
		 WHERE o.reference = $1
		 FOR UPDATE OF o`, obligationRef).
		Scan(&record.reference, &record.registrationReference, &record.returnType,
			&record.periodStart, &record.periodEnd, &record.state, &record.filedReturn,
			&record.taxpayerReference, &record.tin, &record.office, &record.segment,
			&record.viewState)
	if errors.Is(err, pgx.ErrNoRows) {
		return prepopulatedObligation{}, domain.ErrNotFound
	}
	if err != nil {
		return prepopulatedObligation{}, fmt.Errorf("lock obligation %s for pre-populated return: %w",
			obligationRef, err)
	}
	return record, nil
}

func refusePrepopulatedObligation(record prepopulatedObligation) error {
	if record.state == obligationStateFiled || record.filedReturn != "" {
		return obligationFiled()
	}
	switch record.state {
	case filing.ObligationCancelled:
		return domain.NewConflict(domain.ReasonObligationCancelled, pointerObligation,
			"the obligation has been cancelled")
	case filing.ObligationWaived:
		return domain.NewConflict(domain.ReasonObligationWaived, pointerObligation,
			"the obligation has been waived")
	default:
		return nil
	}
}

func obligationFiled() error {
	return domain.NewConflict(domain.ReasonObligationFiled, pointerObligation,
		"the obligation is already filed")
}

func alreadyIssued() error {
	return domain.NewConflict(domain.ReasonAlreadyIssued, pointerObligation,
		"a pre-populated return already exists for this obligation")
}

func insertPrepopulatedReturn(ctx context.Context, tx pgx.Tx,
	record prepopulatedObligation,
) (PrepopulatedReturnView, error) {
	reference := prepopulatedReferencePrefix + strings.ToLower(rand.Text())
	token := prepopulatedTokenPrefix + strings.ToLower(rand.Text())
	tag, err := tx.Exec(ctx,
		`INSERT INTO prepopulated_return
		 (reference, obligation, state, barcode_token, print_count)
		 VALUES ($1, $2, $3, $4, 0)
		 ON CONFLICT (obligation) DO NOTHING`,
		reference, record.reference, PrepopulatedStateCreated, token)
	if err != nil {
		return PrepopulatedReturnView{}, fmt.Errorf(
			"insert pre-populated return for %s: %w", record.reference, err)
	}
	if tag.RowsAffected() != 1 {
		return PrepopulatedReturnView{}, alreadyIssued()
	}
	return prepopulatedView(record, reference, token), nil
}

func prepopulatedView(record prepopulatedObligation, reference, token string) PrepopulatedReturnView {
	return PrepopulatedReturnView{
		Reference:             reference,
		Obligation:            record.reference,
		RegistrationReference: record.registrationReference,
		TaxpayerReference:     record.taxpayerReference,
		TIN:                   record.tin,
		ReturnType:            record.returnType,
		PeriodStart:           record.periodStart,
		PeriodEnd:             record.periodEnd,
		State:                 PrepopulatedStateCreated,
		BarcodeToken:          token,
		PrintCount:            0,
	}
}

func (s *Service) authorizePrepopulatedActor(actor auth.Principal,
	office, segment string,
) error {
	assignment := filing.Assignment{Office: office, Segment: segment}
	if !filing.StaffScopeAllows(actor, assignment, s.pack) {
		return domain.NewForbidden(domain.ReasonOfficeScope, pointerOffice,
			"caller office or segment scope does not cover this pre-populated return")
	}
	return nil
}

// PrintPrepopulated records one print of a pre-populated return. The first
// print moves it from created to issued; later prints leave its state alone.
func (s *Service) PrintPrepopulated(ctx context.Context, actor auth.Principal,
	ref string,
) (PrepopulatedPrintView, error) {
	if err := s.requireAvailable(); err != nil {
		return PrepopulatedPrintView{}, err
	}
	if err := requirePaperStaff(actor, "print a pre-populated return"); err != nil {
		return PrepopulatedPrintView{}, err
	}
	now := s.clock.Now().UTC()
	var out PrepopulatedPrintView
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		record, err := lockPrepopulatedReturn(ctx, tx, ref)
		if err != nil {
			return err
		}
		if record.viewState == filing.ViewBootstrapping {
			return registrationViewNotReady()
		}
		if err := s.authorizePrepopulatedActor(actor, record.office, record.segment); err != nil {
			return err
		}
		view, err := recordPrepopulatedPrint(ctx, tx, record, actor, now)
		if err != nil {
			return err
		}
		out = view
		return nil
	})
	if err != nil {
		return PrepopulatedPrintView{}, err
	}
	return out, nil
}

func lockPrepopulatedReturn(ctx context.Context, tx pgx.Tx,
	ref string,
) (prepopulatedRecord, error) {
	var record prepopulatedRecord
	view := &record.view
	err := tx.QueryRow(ctx,
		`SELECT p.reference, p.obligation, p.state, p.barcode_token, p.print_count,
		        o.registration_reference, o.return_type, o.period_start, o.period_end,
		        COALESCE(rv.taxpayer_reference, ''), COALESCE(rv.tin, ''),
		        COALESCE(rv.office, ''), COALESCE(rv.segment, ''),
		        COALESCE(rv.view_state, '')
		 FROM prepopulated_return p
		 JOIN obligation o ON o.reference = p.obligation
		 LEFT JOIN registration_view rv
		   ON rv.registration_reference = o.registration_reference
		 WHERE p.reference = $1
		 FOR UPDATE OF p`, ref).
		Scan(&view.Reference, &view.Obligation, &view.State, &view.BarcodeToken,
			&view.PrintCount, &view.RegistrationReference, &view.ReturnType,
			&view.PeriodStart, &view.PeriodEnd, &view.TaxpayerReference, &view.TIN,
			&record.office, &record.segment, &record.viewState)
	if errors.Is(err, pgx.ErrNoRows) {
		return prepopulatedRecord{}, domain.ErrNotFound
	}
	if err != nil {
		return prepopulatedRecord{}, fmt.Errorf("lock pre-populated return %s: %w", ref, err)
	}
	return record, nil
}

func recordPrepopulatedPrint(ctx context.Context, tx pgx.Tx, record prepopulatedRecord,
	actor auth.Principal, now time.Time,
) (PrepopulatedPrintView, error) {
	next := record.view.PrintCount + 1
	var state string
	err := tx.QueryRow(ctx,
		`UPDATE prepopulated_return
		 SET state = CASE WHEN state = $2 THEN $3 ELSE state END,
		     print_count = $4
		 WHERE reference = $1
		 RETURNING state`,
		record.view.Reference, PrepopulatedStateCreated, PrepopulatedStateIssued, next).
		Scan(&state)
	if err != nil {
		return PrepopulatedPrintView{}, fmt.Errorf("record pre-populated print %s: %w",
			record.view.Reference, err)
	}
	if err := recordPrintEvent(ctx, tx, record.view.Reference, next, actor, now); err != nil {
		return PrepopulatedPrintView{}, err
	}
	record.view.State = state
	record.view.PrintCount = next
	return buildPrepopulatedPrintView(record.view, next, actor, now), nil
}

func buildPrepopulatedPrintView(view PrepopulatedReturnView, next int,
	actor auth.Principal, now time.Time,
) PrepopulatedPrintView {
	copyNumber := 0
	if next > 1 {
		copyNumber = next
	}
	return PrepopulatedPrintView{
		PrepopulatedReturnView: view,
		PrintNumber:            next,
		Copy:                   next > 1,
		CopyNumber:             copyNumber,
		PrintedBy:              actor.ID.String(),
		PrintedAt:              now,
	}
}
