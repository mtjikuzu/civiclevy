package store_test

import (
	"io/fs"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/store"
)

func TestSuspensionExpiryReviewMigrationUpAndDown(t *testing.T) {
	t.Parallel()
	url := integrationURL(t)
	st, err := store.New(t.Context(), url, store.WithoutRuntimeRole())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(st.Close)
	if err := st.Init(t.Context()); err != nil {
		t.Fatalf("Init (up): %v", err)
	}
	var exists bool
	if err := st.QueryRow(t.Context(),
		`SELECT to_regclass('suspension_extension') IS NOT NULL AND to_regclass('suspension_referral') IS NOT NULL`,
	).Scan(&exists); err != nil {
		t.Fatalf("check review tables after up: %v", err)
	}
	if !exists {
		t.Fatal("suspension expiry review tables missing after up migration")
	}
	data, err := fs.ReadFile(defaultMigrations, "00047_suspension_expiry_review.sql")
	if err != nil {
		t.Fatalf("read migration 47: %v", err)
	}
	parts := strings.SplitN(string(data), "-- +goose Down", 2)
	if len(parts) != 2 {
		t.Fatal("migration 47 has no down section")
	}
	if _, err := st.Exec(t.Context(), parts[1]); err != nil {
		t.Fatalf("execute down migration: %v", err)
	}
	if err := st.QueryRow(t.Context(),
		`SELECT to_regclass('suspension_extension') IS NULL AND to_regclass('suspension_referral') IS NULL`,
	).Scan(&exists); err != nil {
		t.Fatalf("check review tables after down: %v", err)
	}
	if !exists {
		t.Fatal("suspension expiry review tables still exist after down migration")
	}
}
