package wiring

import (
	"context"
	"errors"

	"github.com/mtjikuzu/civiclevy/internal/filing"
)

type knownTINsQuery interface {
	KnownTINs(ctx context.Context, tins []string) (map[string]bool, error)
}

type filingKnownTINs struct {
	query knownTINsQuery
}

// newFilingKnownTINs adapts the registry's bulk known-TIN query to Filing's
// port. The adapter exposes only the known-or-not answer.
func newFilingKnownTINs(query knownTINsQuery) filing.KnownTINsPort {
	if query == nil {
		return nil
	}
	return filingKnownTINs{query: query}
}

func (a filingKnownTINs) KnownTINs(ctx context.Context,
	tins []string,
) (map[string]bool, error) {
	if a.query == nil {
		return nil, errors.New("known TINs query unavailable")
	}
	return a.query.KnownTINs(ctx, tins)
}
