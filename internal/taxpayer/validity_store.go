package taxpayer

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// Select only registered business names. Never fall back to an individual's
// display name, including when a sole trader holds a VAT account.
func lookupNumber(ctx context.Context, db store.DBTX, number string, vat bool) (lookupRow, error) {
	const projection = `SELECT t.status, to_char(t.registered_on,'YYYY-MM-DD'),
 COALESCE(to_char(t.terminal_event_date,'YYYY-MM-DD'),''),
 p.kind='organisation',
 CASE WHEN p.kind='organisation' THEN p.display_name
 WHEN $3 THEN COALESCE(v.profile->'trading_names'->>0,'') ELSE '' END,
 COALESCE(r.state,''), COALESCE(to_char(r.effective_start,'YYYY-MM-DD'),''),
 COALESCE(to_char(r.effective_end,'YYYY-MM-DD'),'')
 FROM taxpayer t
 JOIN party p ON p.reference=t.party
 JOIN party_profile_version v ON v.party=p.reference AND v.revision=p.revision
 LEFT JOIN type_registration r ON r.taxpayer=t.reference AND r.fin=$1 AND r.type=$2
 WHERE `
	query := projection + "t.tin=$1"
	if vat {
		query = projection + "r.fin=$1"
	}
	var row lookupRow
	err := db.QueryRow(ctx, query, number, countrypack.TaxTypeVAT, vat).Scan(&row.parent, &row.start, &row.end, &row.business, &row.name, &row.state, &row.vatStart, &row.vatEnd)
	if errors.Is(err, pgx.ErrNoRows) {
		return lookupRow{}, nil
	}
	return row, err
}
