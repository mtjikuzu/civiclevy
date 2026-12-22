package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// TINStatus returns only the lifecycle state, or an empty string for an
// unassigned TIN. Claim checks need no identifying data from the holder.
func TINStatus(ctx context.Context, db DBTX, tin string) (string, error) {
	var status string
	err := db.QueryRow(ctx, "SELECT status FROM taxpayer WHERE tin = $1", tin).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("check TIN reservation: %w", err)
	}
	return status, nil
}
