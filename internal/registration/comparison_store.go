package registration

import (
	"context"
	"fmt"

	"github.com/mtjikuzu/civiclevy/internal/duplicate"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

type comparisonRecord struct {
	duplicate.Subject
	taxpayer, status, office, segment string
}

// Fetch only the matched identities. A pending reservation may have no taxpayer yet.
func loadComparisonRecords(ctx context.Context, db store.DBTX, candidates []duplicate.Candidate) (map[string]comparisonRecord, error) {
	refs := make([]string, len(candidates))
	for i, c := range candidates {
		refs[i] = c.CandidateReference
	}
	rows, err := db.Query(ctx, `SELECT i.reference, i.official_name, i.alias,
        CASE WHEN v.party IS NULL THEN i.trading_names
             ELSE ARRAY(SELECT jsonb_array_elements_text(v.profile->'trading_names')) END,
        i.birth_date, i.gender, i.issuer, i.document_kind, i.number, i.trade_number,
        i.locality, coalesce(t.reference, ''), coalesce(t.status, ''),coalesce(p.office,i.office),`+store.AssignmentSegmentSQL+`
     FROM identity_record i
     LEFT JOIN taxpayer t ON t.party = i.party
     LEFT JOIN party p ON p.reference = i.party
     LEFT JOIN party_profile_version v ON i.state='active' AND v.party = p.reference AND v.revision = p.revision
     WHERE i.reference = ANY($1)`, refs)
	if err != nil {
		return nil, fmt.Errorf("load comparison identities: %w", err)
	}
	defer rows.Close()
	out := make(map[string]comparisonRecord, len(refs))
	for rows.Next() {
		var ref string
		var r comparisonRecord
		if err := rows.Scan(&ref, &r.OfficialName, &r.TradingName, &r.TradingNames, &r.BirthDate, &r.Gender,
			&r.Issuer, &r.DocumentKind, &r.Number, &r.TradeNumber, &r.Locality, &r.taxpayer, &r.status, &r.office, &r.segment); err != nil {
			return nil, err
		}
		out[ref] = r
	}
	return out, rows.Err()
}
