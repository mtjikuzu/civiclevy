package registration

import (
	"context"
	"fmt"

	"github.com/mtjikuzu/civiclevy/internal/store"
)

// KnownTINsQuery answers only whether each issued TIN is present in the
// registry. It never returns a name, party, status or other registry fact.
type KnownTINsQuery struct {
	store *store.Store
}

// NewKnownTINsQuery builds the bulk known-TIN query over the registry store.
func NewKnownTINsQuery(st *store.Store) *KnownTINsQuery {
	return &KnownTINsQuery{store: st}
}

// KnownTINs reports known or not for every requested TIN, preserving the
// request's TIN values as map keys.
func (q *KnownTINsQuery) KnownTINs(ctx context.Context, tins []string) (map[string]bool, error) {
	if q == nil || q.store == nil {
		return nil, fmt.Errorf("known TINs query: registry store unavailable")
	}
	known := make(map[string]bool, len(tins))
	if len(tins) == 0 {
		return known, nil
	}
	rows, err := q.store.Query(ctx,
		`SELECT tin FROM taxpayer WHERE tin = ANY($1)`, tins)
	if err != nil {
		return nil, fmt.Errorf("query known TINs: %w", err)
	}
	defer rows.Close()
	found := make(map[string]bool, len(tins))
	for rows.Next() {
		var tin string
		if err := rows.Scan(&tin); err != nil {
			return nil, fmt.Errorf("scan known TIN: %w", err)
		}
		found[tin] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate known TINs: %w", err)
	}
	for _, tin := range tins {
		known[tin] = found[tin]
	}
	return known, nil
}
