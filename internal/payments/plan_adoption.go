package payments

import (
	"context"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Terms and history values used when the real module adopts a plan the ledger
// already holds. The ledger does not keep the pack's track or method labels
// for an older plan, so the adopted record names them explicitly.
const (
	planAdoptedTrack       = "adopted"
	planAdoptedMethod      = "adopted"
	planLedgerStateSettled = "settled"
)

type adoptedPlanSchedule struct {
	stored     []storedPlanInstalment
	references []string
	views      []PlanInstalment
	totalMinor int64
}

type planAdoptionHistory struct {
	actor     auth.Principal
	requestID string
	before    *Plan
	after     Plan
}

func (s *SenderFamilyService) adoptPlanInTx(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, requestID, reference string,
) error {
	position, err := s.planLedger.PlanPosition(ctx, reference)
	if err != nil {
		return err
	}
	row, found, err := lockPlanByReference(ctx, tx, reference)
	if err != nil {
		return err
	}
	if found {
		return s.syncAdoptedPlan(ctx, tx, actor, requestID, row, position)
	}
	record, err := buildAdoptedPlanRecord(s.pack, actor, reference, position, s.clock.Now().UTC())
	if err != nil {
		return err
	}
	if err := insertPlan(ctx, tx, record.row); err != nil {
		return err
	}
	if err := insertPlanInstalments(ctx, tx, record.instalments); err != nil {
		return err
	}
	view, err := record.view()
	if err != nil {
		return err
	}
	return writeAdoptedPlanHistory(ctx, tx, s.writer, planAdoptionHistory{
		actor: actor, requestID: requestID, after: view,
	})
}

func (s *SenderFamilyService) syncAdoptedPlan(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, requestID string, row storedPlan, position PlanPosition,
) error {
	schedule, state, err := validateAdoptedPosition(s.pack, row.Reference, row.TermMonths, position)
	if err != nil {
		return err
	}
	if row.State == state && slices.Equal(row.InstalmentLiabilityReferences, schedule.references) {
		return nil
	}
	record, err := loadPlanRecord(ctx, tx, row)
	if err != nil {
		return err
	}
	before, err := record.view()
	if err != nil {
		return err
	}
	updated := row
	updated.State = state
	updated.InstalmentLiabilityReferences = schedule.references
	updated.RefusalReason = ""
	updated.Revision++
	updated.UpdatedAt = s.clock.Now().UTC()
	if err := updatePlanRow(ctx, tx, updated, row.Revision); err != nil {
		return err
	}
	updatedRecord := planRecord{row: updated, covers: record.covers, instalments: record.instalments}
	after, err := updatedRecord.view()
	if err != nil {
		return err
	}
	return writeAdoptedPlanHistory(ctx, tx, s.writer, planAdoptionHistory{
		actor: actor, requestID: requestID, before: &before, after: after,
	})
}

func buildAdoptedPlanRecord(pack *countrypack.Pack, actor auth.Principal, reference string,
	position PlanPosition, now time.Time,
) (planRecord, error) {
	if pack == nil || strings.TrimSpace(string(actor.ID)) == "" {
		return planRecord{}, domain.ErrUnavailable
	}
	schedule, state, err := validateAdoptedPosition(pack, reference, 0, position)
	if err != nil {
		return planRecord{}, err
	}
	arrears, err := domain.NewMoney(position.Currency, pack.FractionalDigits, schedule.totalMinor)
	if err != nil {
		return planRecord{}, domain.ErrUnavailable
	}
	zero, err := domain.NewMoney(position.Currency, pack.FractionalDigits, 0)
	if err != nil {
		return planRecord{}, domain.ErrUnavailable
	}
	digest, err := planTermsDigest(planTerms{
		Track: planAdoptedTrack, Instalments: len(schedule.stored), Method: planAdoptedMethod,
		Arrears: arrears.String(), DownPayment: zero.String(), NotYetDue: zero.String(),
		CoveredLiabilities: []PlanCover{}, Schedule: schedule.views,
	})
	if err != nil {
		return planRecord{}, domain.ErrUnavailable
	}
	row := storedPlan{
		Reference: reference, AccountReference: position.AccountReference,
		RegistrationReference: position.RegistrationReference,
		TaxpayerReference:     position.TaxpayerReference, TaxType: position.TaxType,
		Currency: position.Currency, FractionalDigits: pack.FractionalDigits,
		Track: planAdoptedTrack, TermMonths: len(schedule.stored), Method: planAdoptedMethod,
		ArrearsMinor: schedule.totalMinor, AcceptedTerms: true, TermsSHA256: digest,
		State: state, Maker: actor.ID, InstalmentLiabilityReferences: schedule.references,
		PackVersion: pack.Edition, Revision: 1, CreatedAt: now, UpdatedAt: now,
	}
	return planRecord{row: row, instalments: schedule.stored}, nil
}

func validateAdoptedPosition(pack *countrypack.Pack, reference string, expected int,
	position PlanPosition,
) (adoptedPlanSchedule, string, error) {
	state, ok := adoptedPlanState(position.State)
	if !ok || pack == nil || !adoptedPositionMatchesPack(pack, position) ||
		(expected > 0 && len(position.Instalments) != expected) {
		return adoptedPlanSchedule{}, "", domain.ErrUnavailable
	}
	schedule, err := buildAdoptedPlanSchedule(pack, reference, position.Instalments)
	if err != nil {
		return adoptedPlanSchedule{}, "", err
	}
	return schedule, state, nil
}

func adoptedPositionMatchesPack(pack *countrypack.Pack, position PlanPosition) bool {
	return pack.Currency == position.Currency &&
		strings.TrimSpace(position.AccountReference) != "" &&
		strings.TrimSpace(position.RegistrationReference) != "" &&
		strings.TrimSpace(position.TaxpayerReference) != "" &&
		strings.TrimSpace(position.TaxType) != ""
}

func adoptedPlanState(state string) (string, bool) {
	switch state {
	case PlanStateActive:
		return PlanStateActive, true
	case planLedgerStateSettled:
		return PlanStateCompleted, true
	default:
		return "", false
	}
}

func buildAdoptedPlanSchedule(pack *countrypack.Pack, reference string,
	items []PlanInstalmentFact,
) (adoptedPlanSchedule, error) {
	if pack == nil || len(items) == 0 {
		return adoptedPlanSchedule{}, domain.ErrUnavailable
	}
	zero, err := domain.NewMoney(pack.Currency, pack.FractionalDigits, 0)
	if err != nil {
		return adoptedPlanSchedule{}, domain.ErrUnavailable
	}
	schedule := adoptedPlanSchedule{
		stored:     make([]storedPlanInstalment, len(items)),
		references: make([]string, len(items)),
		views:      make([]PlanInstalment, len(items)),
	}
	seen := make(map[string]bool, len(items))
	for index, item := range items {
		entry, err := adoptedPlanInstalment(pack, reference, index, item, seen, zero.String())
		if err != nil {
			return adoptedPlanSchedule{}, err
		}
		if entry.stored.CapitalMinor > math.MaxInt64-schedule.totalMinor {
			return adoptedPlanSchedule{}, domain.ErrUnavailable
		}
		schedule.totalMinor += entry.stored.CapitalMinor
		schedule.stored[index] = entry.stored
		schedule.references[index] = item.LiabilityReference
		schedule.views[index] = PlanInstalment{
			Number: item.Number, DueDate: item.DueDate,
			Capital: entry.capital, Interest: entry.interest,
		}
	}
	return schedule, nil
}

type adoptedInstalment struct {
	stored   storedPlanInstalment
	capital  string
	interest string
}

func adoptedPlanInstalment(pack *countrypack.Pack, reference string, index int,
	item PlanInstalmentFact, seen map[string]bool, zeroInterest string,
) (adoptedInstalment, error) {
	referenceText := strings.TrimSpace(item.LiabilityReference)
	if item.Number != index+1 || referenceText == "" || seen[referenceText] {
		return adoptedInstalment{}, domain.ErrUnavailable
	}
	if _, err := time.Parse(time.DateOnly, item.DueDate); err != nil {
		return adoptedInstalment{}, domain.ErrUnavailable
	}
	_, minor, err := domain.ParseMoneyInput(item.Amount, pack.FractionalDigits)
	if err != nil || minor <= 0 {
		return adoptedInstalment{}, domain.ErrUnavailable
	}
	capital, err := domain.NewMoney(pack.Currency, pack.FractionalDigits, minor)
	if err != nil {
		return adoptedInstalment{}, domain.ErrUnavailable
	}
	seen[referenceText] = true
	return adoptedInstalment{
		stored: storedPlanInstalment{
			PlanReference: reference, Number: item.Number, DueDate: item.DueDate,
			CapitalMinor: minor,
		},
		capital: capital.String(), interest: zeroInterest,
	}, nil
}

func writeAdoptedPlanHistory(ctx context.Context, tx pgx.Tx, writer *audit.Writer,
	change planAdoptionHistory,
) error {
	previousRevision := 0
	previousState := ""
	var before any
	if change.before != nil {
		previousRevision = change.before.Revision
		previousState = change.before.State
		before = *change.before
	}
	return WriteHistory(ctx, tx, writer, HistoryChange{
		Record: audit.HistoryRecord{
			Target: change.after.Reference, TargetKind: planTargetKind,
			TargetRevision: change.after.Revision, PreviousRevision: previousRevision,
			TaxpayerReference: change.after.TaxpayerReference, Action: planActionAdopted,
			PreviousState: previousState, NextState: change.after.State,
			Actor: change.actor.ID, Office: string(change.actor.Office),
			Channel: channelForPaymentActor(change.actor), Outcome: audit.OutcomeSuccess,
			ChangedFields:        []string{planFieldState, planFieldRevision, planFieldReferences},
			CorrelationReference: change.requestID,
		},
		Before: before, After: change.after,
	})
}
