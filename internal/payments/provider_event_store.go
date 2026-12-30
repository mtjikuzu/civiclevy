package payments

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	providerEventTable       = "payments.provider_event"
	providerEventAmountField = "amount"
	providerEventColumns     = `provider, provider_reference, amount_minor, content_sha256,
		body, signature, signed_at, received_at`
)

type storedProviderEvent struct {
	Provider          string
	ProviderReference string
	AmountMinor       int64
	ContentSHA256     string
	Body              []byte
	Signature         string
	SignedAt          time.Time
	ReceivedAt        time.Time
}

func scanProviderEvent(scanner rowScanner) (storedProviderEvent, error) {
	var event storedProviderEvent
	err := scanner.Scan(&event.Provider, &event.ProviderReference, &event.AmountMinor,
		&event.ContentSHA256, &event.Body, &event.Signature, &event.SignedAt, &event.ReceivedAt)
	return event, err
}

func (e storedProviderEvent) receipt() ProviderCallbackReceipt {
	return ProviderCallbackReceipt{
		Provider: e.Provider, ProviderReference: e.ProviderReference,
		State: ProviderEventRecorded, ReceivedAt: e.ReceivedAt.UTC(),
	}
}

func insertProviderEvent(ctx context.Context, tx pgx.Tx, event providerEvent) (storedProviderEvent, bool, error) {
	row, err := scanProviderEvent(tx.QueryRow(ctx, `INSERT INTO `+providerEventTable+`
		(provider, provider_reference, amount_minor, content_sha256, body, signature, signed_at, received_at)
		VALUES ($1, $2, $3, $4, $5::jsonb, $6, $7, $8)
		ON CONFLICT (provider, provider_reference) DO NOTHING
		RETURNING `+providerEventColumns,
		event.Provider, event.ProviderReference, event.AmountMinor, event.ContentSHA256,
		string(event.CanonicalBody), event.Signature, event.SignedAt.UTC(), event.ReceivedAt.UTC()))
	if errors.Is(err, pgx.ErrNoRows) {
		return storedProviderEvent{}, false, nil
	}
	if err != nil {
		return storedProviderEvent{}, false, fmt.Errorf("insert provider event: %w", err)
	}
	return row, true, nil
}

func loadProviderEvent(ctx context.Context, tx pgx.Tx, provider, reference string) (storedProviderEvent, error) {
	row, err := scanProviderEvent(tx.QueryRow(ctx, `SELECT `+providerEventColumns+`
		FROM `+providerEventTable+`
		WHERE provider = $1 AND provider_reference = $2`, provider, reference))
	if errors.Is(err, pgx.ErrNoRows) {
		return storedProviderEvent{}, domain.ErrNotFound
	}
	if err != nil {
		return storedProviderEvent{}, fmt.Errorf("load provider event: %w", err)
	}
	return row, nil
}

func writeProviderEventHistory(ctx context.Context, tx pgx.Tx, row storedProviderEvent, at time.Time) error {
	writer := audit.NewWriter(clock.NewFixedClock(at))
	return WriteHistory(ctx, tx, writer, HistoryChange{
		Record: audit.HistoryRecord{
			Target: row.Provider + ":" + row.ProviderReference, TargetKind: providerEventTargetKind,
			TargetRevision: 1, Action: providerEventAction,
			Actor: domain.PrincipalID(Source), Channel: audit.ChannelService,
			Outcome: audit.OutcomeSuccess, NextState: ProviderEventRecorded,
			ChangedFields: []string{"provider", "provider_reference", providerEventAmountField, "body", "signature"},
			Purpose:       "provider_callback", BasisReference: row.Provider,
		},
		After: row,
	})
}
