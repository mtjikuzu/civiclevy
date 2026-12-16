package auth

import (
	"context"
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// SyntheticPrincipalHeader carries an opaque synthetic token for journeys.
// The resolver honours only tokens present in its trusted principal table;
// callers never supply roles or offices directly.
const SyntheticPrincipalHeader = "X-Synthetic-Principal"

type syntheticResolver struct {
	principals map[string]Principal
}

// NewSyntheticResolver returns a resolver that maps a configured opaque token
// to a trusted synthetic principal. Unknown or missing tokens are rejected.
func NewSyntheticResolver(principals map[string]Principal) Resolver {
	copied := make(map[string]Principal, len(principals))
	for token, p := range principals {
		copied[token] = p
	}
	return syntheticResolver{principals: copied}
}

func (s syntheticResolver) Resolve(_ context.Context, r *http.Request) (Principal, error) {
	token := r.Header.Get(SyntheticPrincipalHeader)
	if token == "" {
		return Principal{}, domain.ErrUnauthorized
	}
	p, ok := s.principals[token]
	if !ok {
		return Principal{}, domain.ErrUnauthorized
	}
	return p, nil
}
