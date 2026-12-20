package registration

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/store"
)

func insertRepresentativeAgent(ctx context.Context, db store.DBTX, agent RepresentativeAgent) error {
	_, err := db.Exec(ctx,
		`INSERT INTO representative_agent
		 (reference, taxpayer, kind, practice_number, state, pack_version, revision, created_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		agent.Reference, agent.Taxpayer, agent.Kind, agent.PracticeNumber,
		agent.State, agent.PackVersion, agent.Revision, agent.CreatedAt,
	)
	if err != nil {
		return fmt.Errorf("insert representative agent: %w", err)
	}
	return nil
}

// representativeAgentExists reports whether a verified role is already stored
// for the taxpayer and kind. The check runs inside the write transaction.
func representativeAgentExists(ctx context.Context, db store.DBTX, taxpayer, kind string) (bool, error) {
	var found string
	err := db.QueryRow(ctx,
		`SELECT reference FROM representative_agent WHERE taxpayer = $1 AND kind = $2`,
		taxpayer, kind,
	).Scan(&found)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("check representative agent: %w", err)
	}
	return true, nil
}

// loadFullTaxpayer returns whether the application that created the party is a
// full registration (including a converted pass).
func loadFullTaxpayer(ctx context.Context, db store.DBTX, application string) (bool, error) {
	var purpose string
	err := db.QueryRow(ctx,
		`SELECT purpose FROM party_application WHERE reference = $1`, application,
	).Scan(&purpose)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("load taxpayer purpose: %w", err)
	}
	return purpose == purposeFull || purpose == "conversion", nil
}
