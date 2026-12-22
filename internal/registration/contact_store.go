package registration

import (
	"context"
	"encoding/base64"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/party"
	"github.com/mtjikuzu/civiclevy/internal/protected"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func advisoryContactOnly(ctx context.Context, tx pgx.Tx, app Application) (bool, error) {
	var allowed bool
	err := tx.QueryRow(ctx, `SELECT coalesce(bool_or(criterion IN ('email_equal','phone_equal') AND match_band='advisory' AND resolution='open')
 AND NOT bool_or(match_band IN ('','blocking') AND resolution<>'distinct'),false)
 FROM review_candidate WHERE application=$1 AND revision=$2`, app.Reference, app.Revision).Scan(&allowed)
	return allowed, err
}

func listSharedContacts(ctx context.Context, tx pgx.Tx, office string, email, phone bool, segments []string) ([]SharedContact, error) {
	rows, err := tx.Query(ctx, `SELECT field.kind,min(v.profile #>> '{channels,cipher}'),array_agg(p.reference ORDER BY p.reference)
 FROM party p JOIN party_profile_version v ON v.party=p.reference AND v.revision=p.revision
 CROSS JOIN LATERAL (VALUES ('email',v.profile #>> '{channels,email}',$2::boolean),('phone',v.profile #>> '{channels,phone}',$3::boolean)) AS field(kind,idx,allowed)
 WHERE p.office=$1 AND `+store.AssignmentSegmentSQL+` = ANY($4) AND field.allowed AND field.idx IS NOT NULL
 GROUP BY field.kind,field.idx HAVING count(*)>1 ORDER BY field.kind,field.idx`, office, email, phone, segments)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (SharedContact, error) {
		var item SharedContact
		var cipher string
		if err := row.Scan(&item.Kind, &cipher, &item.Parties); err != nil {
			return item, err
		}
		raw, err := base64.StdEncoding.DecodeString(cipher)
		if err != nil {
			return item, err
		}
		c, err := party.OpenChannels(tx, raw)
		if err != nil {
			return item, err
		}
		item.Value = stringValue(c.Email)
		if item.Kind == "phone" {
			item.Value = stringValue(c.Phone)
		}
		item.Value = protected.MaskField(item.Kind, item.Value)
		return item, nil
	})
}
