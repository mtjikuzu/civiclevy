package quality

import (
	"context"
	"strings"

	"golang.org/x/text/cases"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// One ordered snapshot with one lookahead row. Scope precedes the limit.
const recordsSQL = `
SELECT t.reference,t.status,t.tin,coalesce(p.display_name,''),
 coalesce(v.profile #>> '{identity,document_number}',''),
 coalesce(v.profile #>> '{channels,email}',''),
 coalesce(v.profile #>> '{contact,email}',''),
 coalesce(v.profile #>> '{channels,phone}',''),
 coalesce(v.profile #>> '{contact,phone}',''),
 coalesce(v.profile->>'company_number',''),
 EXISTS (SELECT FROM jsonb_array_elements(CASE WHEN jsonb_typeof(v.profile->'addresses')='array'
 THEN v.profile->'addresses' ELSE '[]'::jsonb END) a WHERE a->>'first_line' ~ '[^[:space:]]')
FROM taxpayer t
LEFT JOIN party p ON p.reference=t.party
LEFT JOIN party_profile_version v ON v.party=p.reference AND v.revision=p.revision
WHERE t.status IN ('active','dormant','suspended') AND ($1::text='' OR p.office=$1)
ORDER BY t.reference LIMIT $2`

func scan(ctx context.Context, db store.DBTX, pack *countrypack.Pack, office string) (Report, error) {
	rows, err := db.Query(ctx, recordsSQL, office, pack.QualityRecordCap+1)
	if err != nil {
		return Report{}, err
	}
	defer rows.Close()
	p := newProfile(office != "")
	key := store.ProfileKey(db)
	fold := cases.Fold()
	for rows.Next() {
		if p.Examined == pack.QualityRecordCap {
			p.Truncated = true
			break
		}
		var r record
		var email, phoneIndex, phone string
		if err := rows.Scan(&r.reference, &r.status, &r.tin, &r.name, &r.identity, &r.email, &email, &phoneIndex, &phone, &r.company, &r.address); err != nil {
			return Report{}, err
		}
		// Map legacy plaintext channels to the same domain as protected snapshots.
		if r.email == "" && strings.TrimSpace(email) != "" {
			r.email = key.BlindIndex("email", fold.String(strings.TrimSpace(email)))
		}
		if r.email == key.BlindIndex("email", "") {
			r.email = ""
		}
		r.phone = (phoneIndex != "" && phoneIndex != key.BlindIndex("phone", "")) || strings.TrimSpace(phone) != ""
		p.examine(r, pack.TINRule())
	}
	if err := rows.Err(); err != nil {
		return Report{}, err
	}
	return p.finish(), nil
}
