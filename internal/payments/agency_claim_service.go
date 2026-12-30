package payments

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const agencyClaimRoleDetail = "A refund officer role is required."

// AgencyClaimDeps are the dependencies for the agency claim service.
type AgencyClaimDeps struct {
	Store  *Store
	Pack   *countrypack.Pack
	Clock  clock.Clock
	Writer *audit.Writer
}

// AgencyClaimService records, reads and decides agency claims.
type AgencyClaimService struct {
	store  *Store
	pack   *countrypack.Pack
	clock  clock.Clock
	writer *audit.Writer
}

// NewAgencyClaimService builds the agency claim service.
func NewAgencyClaimService(deps AgencyClaimDeps) *AgencyClaimService {
	writer := deps.Writer
	if writer == nil && deps.Clock != nil {
		writer = audit.NewWriter(deps.Clock)
	}
	return &AgencyClaimService{
		store: deps.Store, pack: deps.Pack, clock: deps.Clock, writer: writer,
	}
}

func (s *AgencyClaimService) enabled() bool {
	return s != nil && s.pack != nil && s.pack.AgencyOffsetsEnabled()
}

func (s *AgencyClaimService) available() error {
	if s == nil || s.store == nil || s.pack == nil || s.clock == nil || s.writer == nil {
		return domain.ErrUnavailable
	}
	return nil
}

// Create records a proposed agency claim submitted by a refund officer.
func (s *AgencyClaimService) Create(ctx context.Context, actor auth.Principal,
	requestID string, req CreateAgencyClaimRequest,
) (AgencyClaim, error) {
	if !s.enabled() {
		return AgencyClaim{}, domain.ErrNotFound
	}
	if err := s.available(); err != nil {
		return AgencyClaim{}, err
	}
	if !canRecordAgencyClaim(actor) {
		return AgencyClaim{}, domain.NewForbidden(domain.ReasonRoleMissing, agencyClaimRolesPointer,
			agencyClaimRoleDetail)
	}
	values, issues := validateAgencyClaim(s.pack, req)
	if len(issues) > 0 {
		return AgencyClaim{}, newPayoutValidationError(issues...)
	}
	now := s.clock.Now().UTC()
	row := storedAgencyClaim{
		Reference: newAgencyClaimReference(), Agency: values.agency, Taxpayer: values.taxpayer,
		AmountOutstandingMinor: values.amountMinor, Basis: values.basis,
		EvidenceSHA256: values.evidenceSHA256, State: AgencyClaimStateProposed,
		Maker: actor.ID, PackVersion: s.pack.Edition, Revision: 1,
		CreatedAt: now, UpdatedAt: now,
	}
	var created AgencyClaim
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := insertAgencyClaim(ctx, tx, row); err != nil {
			return err
		}
		view, err := agencyClaimView(row, s.pack)
		if err != nil {
			return err
		}
		created = view
		return s.writeHistory(ctx, tx, agencyClaimHistoryChange{
			actor: actor, requestID: requestID, after: view,
			action: agencyClaimActionRecorded,
		})
	})
	if err != nil {
		return AgencyClaim{}, err
	}
	return created, nil
}

// Get returns one agency claim to a Payments officer and records the read.
func (s *AgencyClaimService) Get(ctx context.Context, actor auth.Principal,
	requestID, reference string,
) (AgencyClaim, error) {
	if !s.enabled() {
		return AgencyClaim{}, domain.ErrNotFound
	}
	if err := s.available(); err != nil {
		return AgencyClaim{}, err
	}
	if !canReadAgencyClaim(actor) {
		return AgencyClaim{}, domain.NewForbidden(domain.ReasonRoleMissing, agencyClaimRolesPointer,
			agencyClaimRoleDetail)
	}
	reference = strings.TrimSpace(reference)
	if reference == "" {
		return AgencyClaim{}, domain.ErrNotFound
	}
	var claim AgencyClaim
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		row, found, err := loadAgencyClaim(ctx, tx, reference)
		if err != nil || !found {
			if err != nil {
				return err
			}
			return domain.ErrNotFound
		}
		view, err := agencyClaimView(row, s.pack)
		if err != nil {
			return err
		}
		claim = view
		return s.writer.RecordRead(ctx, tx, audit.Event{
			Actor: actor.ID, Office: string(actor.Office), Channel: audit.ChannelStaff,
			Purpose: audit.PurposeReadDetail, Correlation: requestID,
			Target: reference, TargetKind: agencyClaimTargetKind,
		})
	})
	if err != nil {
		return AgencyClaim{}, err
	}
	return claim, nil
}

// Decide approves, rejects or withdraws one agency claim.
func (s *AgencyClaimService) Decide(ctx context.Context, actor auth.Principal,
	requestID, reference string, req AgencyClaimDecisionRequest,
) (AgencyClaim, error) {
	if !s.enabled() {
		return AgencyClaim{}, domain.ErrNotFound
	}
	if err := s.available(); err != nil {
		return AgencyClaim{}, err
	}
	if !canDecideAgencyClaim(actor) {
		return AgencyClaim{}, domain.NewForbidden(domain.ReasonRoleMissing, agencyClaimRolesPointer,
			agencyClaimRoleDetail)
	}
	reference = strings.TrimSpace(reference)
	if reference == "" {
		return AgencyClaim{}, domain.ErrNotFound
	}
	var updated AgencyClaim
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		updated, err = s.decideInTx(ctx, tx, actor, requestID, reference, req)
		return err
	})
	if err != nil {
		return AgencyClaim{}, err
	}
	return updated, nil
}

func (s *AgencyClaimService) decideInTx(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID, reference string, req AgencyClaimDecisionRequest,
) (AgencyClaim, error) {
	row, found, err := loadAgencyClaimForUpdate(ctx, tx, reference)
	if err != nil {
		return AgencyClaim{}, err
	}
	if !found {
		return AgencyClaim{}, domain.ErrNotFound
	}
	current, err := agencyClaimView(row, s.pack)
	if err != nil {
		return AgencyClaim{}, err
	}
	decision, err := decideAgencyClaim(current, actor.ID, req)
	if err != nil {
		return AgencyClaim{}, err
	}
	if decision.state == AgencyClaimStateWithdrawn {
		pending, err := agencyOffsetPending(ctx, tx, reference)
		if err != nil {
			return AgencyClaim{}, err
		}
		if pending {
			return AgencyClaim{}, agencyClaimInvalidState()
		}
	}
	next := applyAgencyClaimDecision(row, decision, s.clock.Now().UTC())
	if err := updateAgencyClaim(ctx, tx, next); err != nil {
		return AgencyClaim{}, err
	}
	view, err := agencyClaimView(next, s.pack)
	if err != nil {
		return AgencyClaim{}, err
	}
	err = s.writeHistory(ctx, tx, agencyClaimHistoryChange{
		actor: actor, requestID: requestID, before: current, after: view,
		action: decision.action, reason: decision.reason,
	})
	if err != nil {
		return AgencyClaim{}, err
	}
	return view, nil
}

func applyAgencyClaimDecision(row storedAgencyClaim, decision agencyClaimDecision,
	at time.Time,
) storedAgencyClaim {
	row.State = decision.state
	row.DecidedBy = decision.decidedBy
	row.WithdrawalRequestedBy = decision.withdrawalRequestedBy
	row.Revision++
	row.UpdatedAt = at
	return row
}

type agencyClaimHistoryChange struct {
	actor     auth.Principal
	requestID string
	before    AgencyClaim
	after     AgencyClaim
	action    string
	reason    string
}

func (s *AgencyClaimService) writeHistory(ctx context.Context, tx pgx.Tx,
	change agencyClaimHistoryChange,
) error {
	var before any
	if change.before.Reference != "" {
		before = change.before
	}
	return WriteHistory(ctx, tx, s.writer, HistoryChange{
		Record: audit.HistoryRecord{
			Target: change.after.Reference, TargetKind: agencyClaimTargetKind,
			TargetRevision: change.after.Revision, PreviousRevision: change.before.Revision,
			Action: change.action, Actor: change.actor.ID, Office: string(change.actor.Office),
			Outcome: audit.OutcomeSuccess, PreviousState: change.before.State,
			NextState: change.after.State, Reason: change.reason,
			ChangedFields: []string{instructionStateField, agencyClaimRevisionField},
			Purpose:       agencyClaimPurpose, BasisReference: s.pack.Edition,
			Channel: audit.ChannelStaff, CorrelationReference: change.requestID,
			TaxpayerReference: change.after.TaxpayerReference,
		},
		Before: before, After: change.after,
	})
}

func agencyClaimView(row storedAgencyClaim, pack *countrypack.Pack) (AgencyClaim, error) {
	money, err := domain.NewMoney(pack.Currency, pack.FractionalDigits, row.AmountOutstandingMinor)
	if err != nil {
		return AgencyClaim{}, err
	}
	return AgencyClaim{
		Reference: row.Reference, Agency: row.Agency, TaxpayerReference: row.Taxpayer,
		AmountOutstanding: money.String(), Basis: row.Basis, EvidenceSHA256: row.EvidenceSHA256,
		State: row.State, Maker: row.Maker, DecidedBy: row.DecidedBy,
		WithdrawalRequestedBy: row.WithdrawalRequestedBy, Revision: row.Revision,
		CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
	}, nil
}
