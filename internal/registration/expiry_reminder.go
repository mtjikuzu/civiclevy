package registration

import (
	"context"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/credential"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

// Lock current rows until the notices commit so a concurrent replacement
// cannot retire a serial between selection and enqueueing.
const certificateReminders = `
 SELECT c.serial, p.owner, to_char(c.valid_until,'YYYY-MM-DD'), offset_days
 FROM unnest($2::int[]) AS offset_days
 JOIN issued_credential c ON c.valid_until = $1::date + offset_days
 JOIN taxpayer t ON t.reference=c.taxpayer
 JOIN party p ON p.reference=t.party
 WHERE c.kind=$3 AND c.status='valid' AND c.credential<>'' AND p.owner<>''
 FOR SHARE OF c`

// Only select the recorded date from the current identity snapshot.
const identityReminders = `
 SELECT p.reference, p.owner, v.profile #>> '{identity,document_expiry}', offset_days
 FROM party p JOIN party_profile_version v ON v.party=p.reference AND v.revision=p.revision
 JOIN unnest($2::int[]) AS offset_days
 ON v.profile #>> '{identity,document_expiry}' = to_char($1::date + offset_days,'YYYY-MM-DD')
 WHERE p.owner<>''
 FOR SHARE OF p`

type expiryReminder struct {
	Target, Owner, Expiry string
	Offset                int
}

func (s *Service) queueExpiryReminders(ctx context.Context, tx pgx.Tx, day string, now time.Time) error {
	if err := credential.RecordExpiryTx(ctx, tx, day, now); err != nil {
		return err
	}
	for kind, policy := range s.pack.Credential.Validity {
		if len(policy.ReminderDays) == 0 {
			continue
		}
		rows, err := tx.Query(ctx, certificateReminders, day, policy.ReminderDays, kind)
		if err != nil {
			return err
		}
		if err := appendReminders(ctx, tx, rows, countrypack.CertificateExpiry, now); err != nil {
			return err
		}
	}
	offsets := s.pack.Credential.IdentityReminderDays
	if len(offsets) == 0 {
		return nil
	}
	rows, err := tx.Query(ctx, identityReminders, day, offsets)
	if err != nil {
		return err
	}
	return appendReminders(ctx, tx, rows, countrypack.IdentityExpiry, now)
}

func appendReminders(ctx context.Context, tx pgx.Tx, rows pgx.Rows, action string, now time.Time) error {
	due, err := pgx.CollectRows(rows, pgx.RowToStructByPos[expiryReminder])
	if err != nil {
		return err
	}
	for _, r := range due {
		key := strconv.Itoa(r.Offset)
		if action == countrypack.IdentityExpiry {
			key = r.Expiry + ":" + key
		}
		_, err := outbox.AppendOwnerNotice(ctx, tx, outbox.OwnerNotice{
			TargetKind: action, Kind: action, Purpose: action, Request: r.Target, Reference: key,
			Owner: r.Owner, EffectiveDate: r.Expiry, Time: now,
		})
		if err != nil {
			return err
		}
	}
	return nil
}
