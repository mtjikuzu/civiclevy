package registration

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

func requiresTypeHold(eligibility, action string) bool {
	return holdTaxType(eligibility) && (action == ActionTypeRegistrationSuspended || action == ActionTypeRegistrationClosed)
}

func holdTaxType(eligibility string) bool {
	return eligibility == countrypack.TaxTypeVAT || eligibility == countrypack.TaxTypeCustomsExcise
}

func (s *Service) publishParentHold(ctx context.Context, tx pgx.Tx, in historyInput) error {
	if in.action != ActionTaxpayerSuspended && in.action != ActionTaxpayerDeregistered {
		return nil
	}
	var types []string
	for _, tax := range s.pack.Taxes.Types {
		if holdTaxType(tax.Eligibility) {
			types = append(types, tax.Code)
		}
	}
	var covered bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM type_registration
 WHERE taxpayer=$1 AND type=ANY($2) AND state IN ('active','suspended'))`, in.target, types).Scan(&covered)
	if err != nil || !covered {
		return err
	}
	return s.publishHold(ctx, tx, in, in.target)
}

func (s *Service) publishHold(ctx context.Context, tx pgx.Tx, in historyInput, taxpayer string) error {
	available, err := lockHoldReceiver(ctx, tx)
	if err != nil {
		return err
	}
	now := s.clock.Now().UTC()
	deadline := now.Add(time.Duration(s.pack.CustomsHoldSeconds) * time.Second)
	_, err = tx.Exec(ctx, `INSERT INTO customs_hold(target,revision,action,taxpayer,pack_version,queued_at,deadline)
 VALUES ($1,$2,$3,$4,$5,$6,$7) ON CONFLICT (target,revision,action) DO NOTHING`, in.target, in.revision, in.action, taxpayer, s.pack.Edition, now, deadline)
	if err != nil {
		return err
	}
	return s.deliverHolds(ctx, tx, available)
}

// DispatchCustomsHolds retries the oldest committed instructions on startup and each poll.
func (s *Service) DispatchCustomsHolds(ctx context.Context) error {
	return s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		available, err := lockHoldReceiver(ctx, tx)
		if err != nil {
			return err
		}
		return s.deliverHolds(ctx, tx, available)
	})
}

func lockHoldReceiver(ctx context.Context, tx pgx.Tx) (bool, error) {
	var available bool
	err := tx.QueryRow(ctx, "SELECT available FROM customs_hold_receiver FOR UPDATE").Scan(&available)
	return available, err
}

func (s *Service) deliverHolds(ctx context.Context, tx pgx.Tx, available bool) error {
	now := s.clock.Now().UTC()
	missed, err := tx.Exec(ctx, `UPDATE customs_hold SET missed_deadline=true
 WHERE delivered_at IS NULL AND NOT missed_deadline AND deadline<$1
 AND NOT EXISTS (SELECT 1 FROM customs_hold_receipt r WHERE r.position=customs_hold.position)`, now)
	if err != nil {
		return err
	}
	if count := missed.RowsAffected(); count > 0 {
		slog.WarnContext(ctx, "customs hold deadline missed", slog.Int64("count", count))
	}
	if _, allowed := s.customsPartyGrant(now); !available || !allowed {
		return nil
	}
	_, err = tx.Exec(ctx, `WITH pending AS (
 SELECT h.position,h.taxpayer,h.queued_at,r.received_at FROM customs_hold h
 LEFT JOIN customs_hold_receipt r USING (position)
 WHERE h.delivered_at IS NULL ORDER BY h.position LIMIT 100
 ), received AS (
 INSERT INTO customs_hold_receipt(position,trader_id,instruction,received_at,elapsed_ms)
 SELECT p.position,t.tin,'hold_new_declarations',$1::timestamptz,
 greatest(0,floor(extract(epoch FROM ($1::timestamptz-p.queued_at))*1000))
 FROM pending p JOIN taxpayer t ON t.reference=p.taxpayer WHERE p.received_at IS NULL ORDER BY p.position
 )
 UPDATE customs_hold h SET delivered_at=coalesce(p.received_at,$1) FROM pending p WHERE h.position=p.position`, now)
	return err
}
