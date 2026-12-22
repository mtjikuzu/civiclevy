package credential

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
)

// Keep the serial-specific reference in the basis and order replacement
// events on the same subject even when a new serial sorts before the old one.
func (c Credential) record(ctx context.Context, tx pgx.Tx, action, next string, now time.Time) error {
	var revision int
	err := tx.QueryRow(ctx, `INSERT INTO credential_stream (taxpayer,revision) VALUES ($1,1)
 ON CONFLICT (taxpayer) DO UPDATE SET revision=credential_stream.revision+1 RETURNING revision`, c.Taxpayer).Scan(&revision)
	if err != nil {
		return err
	}
	actor, ok := auth.PrincipalFrom(ctx)
	if !ok {
		actor = auth.Principal{ID: "credential-service", Roles: []auth.Role{auth.RoleService}}
		ctx = auth.WithPrincipal(ctx, actor)
	}
	mc := audit.MutationContextFor(ctx, actor.ID, "", action)
	correlation := api.RequestID(ctx)
	if correlation == "" {
		correlation = c.Reference
	}
	return audit.NewWriter(clock.NewFixedClock(now.UTC())).WriteHistory(ctx, tx, audit.HistoryRecord{
		Target: "credentials:" + c.Taxpayer, TargetKind: "credential", TargetRevision: revision,
		Action: action, Actor: actor.ID, Office: string(actor.Office), Outcome: "success", Channel: mc.Channel, Reason: action,
		PreviousState: c.Status, NextState: next, ChangedFields: []string{"status"},
		BasisReference: c.Reference, CorrelationReference: correlation, Purpose: "credential",
	})
}

type currentCredential struct {
	Credential
	revision int
}

// Lock before deciding so expiry, replacement and closure cannot consume
// the same version. Callers select only the applicable credential family.
func lockCredentials(ctx context.Context, tx pgx.Tx, query string, args ...any) ([]currentCredential, error) {
	rows, err := tx.Query(ctx, `SELECT reference,taxpayer,revision,
 CASE WHEN expiry_recorded_at IS NULL THEN status ELSE 'expired' END
 FROM issued_credential WHERE status='valid' AND `+query+` ORDER BY taxpayer,reference FOR UPDATE`, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (currentCredential, error) {
		var c currentCredential
		err := row.Scan(&c.Reference, &c.Taxpayer, &c.revision, &c.Status)
		return c, err
	})
}

func revoke(ctx context.Context, tx pgx.Tx, items []currentCredential, date string, now time.Time) ([]Credential, error) {
	out := make([]Credential, 0, len(items))
	for _, c := range items {
		action, err := c.transition(StatusInvalid)
		if err != nil {
			return nil, err
		}
		updated, err := scanCredential(tx.QueryRow(ctx, `UPDATE issued_credential SET status='invalid',
 invalidated_at=$3,invalidation_effective_date=$4::date,updated_at=$3,revision=revision+1
 WHERE reference=$1 AND revision=$2 AND status='valid'
 RETURNING reference,taxpayer,tax_type,kind,serial,status,issued_at,invalidated_at,
 to_char(invalidation_effective_date,'YYYY-MM-DD'),created_at,updated_at`, c.Reference, c.revision, now.UTC(), date))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, errTransition
		}
		if err != nil {
			return nil, err
		}
		if err := c.record(ctx, tx, action, StatusInvalid, now); err != nil {
			return nil, err
		}
		out = append(out, updated)
	}
	return out, nil
}

func invalidate(ctx context.Context, tx pgx.Tx, taxpayer, taxType, date string, now time.Time) ([]Credential, error) {
	items, err := lockCredentials(ctx, tx, `taxpayer=$1 AND ($2='' OR tax_type=$2)
 AND kind NOT IN ('deregistration_notice','deregistration_certificate')`, taxpayer, taxType)
	if err != nil {
		return nil, err
	}
	return revoke(ctx, tx, items, date, now)
}

// RevokeRefundTx retires the current signed VAT refund certificate.
func RevokeRefundTx(ctx context.Context, tx pgx.Tx, ref, date string, now time.Time) error {
	items, err := lockCredentials(ctx, tx, `registration_reference=$1 AND kind='vat_refund'`, ref)
	if err != nil {
		return err
	}
	_, err = revoke(ctx, tx, items, date, now)
	return err
}

// RecordExpiryTx records the first daily observation after the inclusive
// validity date. Verification still derives lapse from the signed date.
func RecordExpiryTx(ctx context.Context, tx pgx.Tx, day string, now time.Time) error {
	items, err := lockCredentials(ctx, tx, `valid_until<$1::date AND expiry_recorded_at IS NULL AND credential<>''`, day)
	if err != nil {
		return err
	}
	for _, c := range items {
		action, err := c.transition(statusExpired)
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE issued_credential SET expiry_recorded_at=$3,updated_at=$3,revision=revision+1
 WHERE reference=$1 AND revision=$2 AND status='valid' AND expiry_recorded_at IS NULL`, c.Reference, c.revision, now.UTC())
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return errTransition
		}
		if err := c.record(ctx, tx, action, statusExpired, now); err != nil {
			return err
		}
	}
	return nil
}
