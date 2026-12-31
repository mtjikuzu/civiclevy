package registration

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func (s *Service) historyQuery(actor auth.Principal, tin, day, recorded string) (TaxpayerHistory, error) {
	if actor.ID == "" || !actor.HasAnyRole(auth.RoleAuditor, auth.RoleChecker) || !s.validStaffOffice(actor) {
		return TaxpayerHistory{}, domain.ErrForbidden
	}
	at, err := s.registryQuery(tin, day, recorded)
	return TaxpayerHistory{Date: at.Date, Cutoff: at.Cutoff}, err
}

type registryTime struct {
	Date   string
	Cutoff time.Time
}

func (s *Service) registryQuery(tin, day, recorded string) (registryTime, error) {
	var issues issueList
	if !s.pack.TINRule().ValidTIN(tin) {
		issues.add(tinPointer, reasonInvalidFormat, detailInvalidTIN)
	}
	return s.resolveRegistryTime(day, recorded, issues)
}

func (s *Service) resolveRegistryTime(day, recorded string, issues issueList) (registryTime, error) {
	now := s.clock.Now().UTC()
	h := registryTime{Date: resolveEffectiveDate(day, now, s.pack), Cutoff: now}
	if !validDay(h.Date) {
		issues.add(datePointer, reasonInvalidDate, detailInvalidDate)
	}
	if recorded != "" {
		cutoff, err := time.Parse(time.RFC3339Nano, recorded)
		if err != nil {
			issues.add("/recorded_at", reasonInvalidFormat, "recorded_at must be an RFC 3339 timestamp")
		}
		h.Cutoff = cutoff.UTC()
	}
	if len(issues) > 0 {
		return registryTime{}, validationError(issues)
	}
	h.Cutoff = h.Cutoff.Truncate(time.Microsecond)
	return h, nil
}

// TaxpayerHistoryAsOf authorizes against today's assignment even for historical reads.
func (s *Service) TaxpayerHistoryAsOf(ctx context.Context, actor auth.Principal, requestID, tin, day, recorded string) (TaxpayerHistory, error) {
	tin = s.pack.TINRule().SearchTIN(tin)
	query, validation := s.historyQuery(actor, tin, day, recorded)
	event := auditReadInput{requestID: requestID, purpose: audit.PurposeReadHistory, targetKind: targetKindProfile, reason: "taxpayer_history"}
	return auditedSnapshot(ctx, s, actor, event, validation, func(ctx context.Context, tx pgx.Tx, event *auditReadInput) (TaxpayerHistory, error, error) {
		h := query
		denied, err := s.readHistorySnapshot(ctx, tx, actor, tin, &h)
		event.target = h.Party
		return h, denied, err
	})
}

func auditedSnapshot[T any](ctx context.Context, s *Service, actor auth.Principal, event auditReadInput, validation error, read snapshotRead[T]) (T, error) {
	// Another writer can advance the chain head after our repeatable-read
	// snapshot. Only retry a serialization abort, which rolls back the audit
	// too. Recheck scope and rebuild the projection from the original cutoff.
	// Concurrent event destinations can commit many audit rows during a burst
	// before this transaction gets its turn at the head.
	const maxAttempts = 100
	for attempt := 1; ; attempt++ {
		h, err := snapshotAttempt(ctx, s, actor, event, validation, read)
		var pgErr *pgconn.PgError
		if attempt == maxAttempts || !errors.As(err, &pgErr) || pgErr.Code != "40001" {
			return h, err
		}
	}
}

// A denial commits only the refusal audit. Any storage or audit failure
// rolls the transaction back and withholds the projection.
type snapshotRead[T any] func(context.Context, pgx.Tx, *auditReadInput) (view T, denied, err error)

func snapshotAttempt[T any](ctx context.Context, s *Service, actor auth.Principal, event auditReadInput, validation error, read snapshotRead[T]) (T, error) {
	var result, zero T
	event.office = refusalOffice(actor)
	denied := validation
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := historySnapshot(ctx, tx); err != nil {
			return err
		}
		if denied == nil {
			var err error
			result, denied, err = read(ctx, tx, &event)
			if err != nil {
				return err
			}
		}
		if denied != nil {
			event.reason = refusalReason(denied)
			return s.recordReadDenied(ctx, tx, actor, event)
		}
		return s.recordRead(ctx, tx, actor, event)
	})
	if err != nil {
		return zero, err
	}
	if denied != nil {
		return zero, denied
	}
	return result, nil
}

func (s *Service) readHistorySnapshot(ctx context.Context, tx pgx.Tx, actor auth.Principal, tin string, h *TaxpayerHistory) (denied, err error) {
	info, taxpayer, found, err := loadPartyByTIN(ctx, tx, tin)
	if err != nil {
		return nil, err
	}
	if !found || !s.assignmentMatches(actor, info.Office, info.segment) {
		return domain.ErrNotFound, nil
	}
	h.EffectiveProfile, found, err = loadEffectiveProfileAsOf(ctx, tx, info.Reference, h.Date, h.Cutoff)
	if err != nil {
		return nil, err
	}
	if !found {
		return domain.ErrNotFound, nil
	}
	return nil, s.loadHistoryDetails(ctx, tx, taxpayer, h)
}

func (s *Service) loadHistoryDetails(ctx context.Context, tx pgx.Tx, taxpayer TaxpayerSummary, h *TaxpayerHistory) error {
	var err error
	h.BankRevision, h.Profile.BankReference, err = bankRevisionAt(ctx, tx, h.Party, h.Date, h.Cutoff)
	if err != nil {
		return err
	}
	owner, payload, err := ownershipAt(ctx, tx, taxpayer.Reference, h.Date, h.Cutoff)
	if err != nil {
		return err
	}
	if owner != nil {
		owner.Parties, err = s.openOwnershipPayload(payload)
		if err != nil {
			return err
		}
		h.Ownership = owner
	}
	view, err := s.datedRegistrations(ctx, tx, taxpayer, registryTime{Date: h.Date, Cutoff: h.Cutoff}, "")
	if err != nil {
		return err
	}
	h.Registrations = make([]HistoricalRegistration, len(view.members))
	for i, reg := range view.members {
		h.Registrations[i] = HistoricalRegistration{Reference: reg.Reference, DatedFacts: view.facts(i), Eligibility: view.eligibility(i)}
	}
	h.projectForStaff()
	return nil
}
