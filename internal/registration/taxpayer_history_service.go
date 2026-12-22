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
	now := s.clock.Now().UTC()
	h := TaxpayerHistory{Date: resolveEffectiveDate(day, now), Cutoff: now}
	var issues issueList
	if !s.pack.TINRule().ValidTIN(tin) {
		issues.add(tinPointer, reasonInvalidFormat, detailInvalidTIN)
	}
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
		return TaxpayerHistory{}, validationError(issues)
	}
	h.Cutoff = h.Cutoff.Truncate(time.Microsecond)
	return h, nil
}

// TaxpayerHistoryAsOf authorizes against today's assignment even for historical reads.
func (s *Service) TaxpayerHistoryAsOf(ctx context.Context, actor auth.Principal, requestID, tin, day, recorded string) (TaxpayerHistory, error) {
	tin = s.pack.TINRule().SearchTIN(tin)
	query, validation := s.historyQuery(actor, tin, day, recorded)
	// Another writer can advance the chain head after our repeatable-read
	// snapshot. Only retry a serialization abort, which rolls back the audit
	// too. Recheck scope and rebuild the projection from the original cutoff.
	const maxAttempts = 10
	for attempt := 1; ; attempt++ {
		h, err := s.auditedHistory(ctx, actor, requestID, tin, query, validation)
		var pgErr *pgconn.PgError
		if attempt == maxAttempts || !errors.As(err, &pgErr) || pgErr.Code != "40001" {
			return h, err
		}
	}
}

func (s *Service) auditedHistory(ctx context.Context, actor auth.Principal, requestID, tin string, h TaxpayerHistory, denied error) (TaxpayerHistory, error) {
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := historySnapshot(ctx, tx); err != nil {
			return err
		}
		event := auditReadInput{office: refusalOffice(actor), requestID: requestID, purpose: audit.PurposeReadHistory, targetKind: targetKindProfile}
		if denied == nil {
			var err error
			denied, err = s.readHistorySnapshot(ctx, tx, actor, tin, &h)
			if err != nil {
				return err
			}
		}
		if denied != nil {
			event.reason = refusalReason(denied)
			return s.recordReadDenied(ctx, tx, actor, event)
		}
		event.target = h.Party
		event.reason = "taxpayer_history"
		return s.recordRead(ctx, tx, actor, event)
	})
	if err != nil {
		return TaxpayerHistory{}, err
	}
	if denied != nil {
		return TaxpayerHistory{}, denied
	}
	return h, nil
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
	return nil, s.loadHistoryDetails(ctx, tx, taxpayer.Reference, h)
}

func (s *Service) loadHistoryDetails(ctx context.Context, tx pgx.Tx, taxpayer string, h *TaxpayerHistory) error {
	var err error
	h.BankRevision, h.Profile.BankReference, err = bankRevisionAt(ctx, tx, h.Party, h.Date, h.Cutoff)
	if err != nil {
		return err
	}
	owner, payload, err := ownershipAt(ctx, tx, taxpayer, h.Date, h.Cutoff)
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
	h.Registrations, err = registrationsAt(ctx, tx, taxpayer, h.Date, h.Cutoff)
	if err != nil {
		return err
	}
	h.projectForStaff()
	return nil
}
