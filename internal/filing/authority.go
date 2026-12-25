package filing

import (
	"context"
	"fmt"
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/store"
)

// RequireFactAuthority refuses startup while any instruction kind still takes
// its authority from the registry's instruction. A production configuration
// with real Filing selected calls this after migrations are ready.
func RequireFactAuthority(ctx context.Context, st *store.Store) error {
	if st == nil {
		return fmt.Errorf("filing derivation authority: store unavailable")
	}
	var kinds string
	err := st.QueryRow(ctx,
		`SELECT COALESCE(string_agg(instruction_kind, ',' ORDER BY instruction_kind), '')
		 FROM filing.derivation_authority
		 WHERE authority <> $1`, AuthorityFact).Scan(&kinds)
	if err != nil {
		return fmt.Errorf("read filing derivation authority: %w", err)
	}
	if kinds == "" {
		return nil
	}
	return fmt.Errorf("filing derivation authority: instruction kind(s) %q still use %q; real Filing requires %q authority for every kind",
		strings.Split(kinds, ","), AuthorityInstruction, AuthorityFact)
}
