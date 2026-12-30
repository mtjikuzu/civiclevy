package payments

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	settlementAlertKind   = "provider_settlement_alert"
	settlementAlertAction = "provider_settlement_alert_raised"
)

// ProviderSettlementWatch records one alert when a cleared callback is still
// missing from its provider's statements after the channel's grace period.
type ProviderSettlementWatch struct {
	Store *Store
	Pack  *countrypack.Pack
	Clock clock.Clock
}

// Name identifies the daily job in Payments history.
func (ProviderSettlementWatch) Name() string { return JobProviderSettlementWatch }

// RunDaily uses the local clearance day, including for deferred clearances.
func (j ProviderSettlementWatch) RunDaily(ctx context.Context, _ string) error {
	if j.Store == nil || j.Pack == nil || j.Clock == nil {
		return domain.ErrUnavailable
	}
	scan := settlementScan{pack: j.Pack, writer: audit.NewWriter(j.Clock)}
	for _, ch := range j.Pack.Payments.Channels {
		if ch.SettlementDays > 0 {
			scan.channels = append(scan.channels, ch.Code)
			scan.providers = append(scan.providers, ch.Provider)
			scan.accounts = append(scan.accounts, ch.BankAccount)
			scan.days = append(scan.days, ch.SettlementDays)
		}
	}
	if len(scan.channels) == 0 {
		return nil
	}
	return runDailyItems(ctx, j.Store, j.Clock, j.Name(), scan.next)
}

type settlementScan struct {
	pack                          *countrypack.Pack
	writer                        *audit.Writer
	channels, providers, accounts []string
	days                          []int
}

func (s settlementScan) next(ctx context.Context, tx pgx.Tx, run JobRun) (string, error) {
	var payment, provider, reference, account string
	var days int
	var cleared time.Time
	err := tx.QueryRow(ctx, `SELECT p.reference, e.provider, e.provider_reference, p.bank_account,
			p.updated_at, c.days
		FROM unnest($1::text[], $2::text[], $3::text[], $4::bigint[]) AS c(channel, provider, account, days)
		JOIN payments.payment p ON p.channel=c.channel AND p.bank_account=c.account
		JOIN payments.payment_part pt ON pt.payment_reference=p.reference AND pt.provider=c.provider
		JOIN payments.provider_event e ON e.provider=pt.provider AND e.provider_reference=pt.provider_reference
		WHERE p.state='cleared' AND p.reference > $5
		  AND $7::text::date - (p.updated_at AT TIME ZONE $6)::date > c.days
		  AND NOT EXISTS (SELECT FROM payments.bank_line b WHERE b.bank_account=p.bank_account
			AND b.entry_reference=e.provider_reference AND b.payment_reference=p.reference AND b.outcome='matched')
		  AND NOT EXISTS (SELECT FROM core.history_record h
			WHERE h.target_kind=$8 AND h.target=p.reference AND h.action=$9)
		ORDER BY p.reference LIMIT 1`,
		s.channels, s.providers, s.accounts, s.days, run.Checkpoint, s.pack.Timezone,
		countrypack.StatutoryDay(s.pack, run.Cutoff), settlementAlertKind, settlementAlertAction).
		Scan(&payment, &provider, &reference, &account, &cleared, &days)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	runID := strconv.FormatInt(run.ID, 10)
	alert := map[string]any{
		"provider": provider, callbackReferenceKey: reference, paymentFieldBankAccount: account,
		"cleared_at": cleared.UTC(), "settlement_days": days,
	}
	err = WriteHistory(ctx, tx, s.writer, HistoryChange{
		Record: audit.HistoryRecord{
			Target: payment, TargetKind: settlementAlertKind, Action: settlementAlertAction,
			Actor: domain.PrincipalID(Source), Channel: audit.ChannelService,
			ChangedFields: []string{callbackReferenceKey}, Reason: "provider_settlement_missing",
			Purpose: settlementAlertKind, BasisReference: s.pack.Edition,
			CorrelationReference: "payments-job-" + runID, Metadata: alert,
		},
		After: alert, JobRun: runID,
	})
	return payment, err
}
