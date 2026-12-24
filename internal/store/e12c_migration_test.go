package store_test

import (
	"io/fs"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/store"
)

func TestNameMatchScoresMigrationUpAndDown(t *testing.T) {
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
		`SELECT EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_name = 'review_candidate' AND column_name = 'score'
		) AND EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_name = 'review_candidate' AND column_name = 'match_band'
		) AND EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_name = 'review_candidate' AND column_name = 'field_scores'
		)`,
	).Scan(&exists); err != nil {
		t.Fatalf("check migration 51 schema after up: %v", err)
	}
	if !exists {
		t.Fatal("name match score columns missing after migration 51 up")
	}
	data, err := fs.ReadFile(defaultMigrations, "00051_name_match_scores.sql")
	if err != nil {
		t.Fatalf("read migration 51: %v", err)
	}
	parts := strings.SplitN(string(data), "-- +goose Down", 2)
	if len(parts) != 2 {
		t.Fatal("migration 51 has no down section")
	}
	if _, err := st.Exec(t.Context(), parts[1]); err != nil {
		t.Fatalf("execute down migration 51: %v", err)
	}
	if err := st.QueryRow(t.Context(),
		`SELECT NOT EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_name = 'review_candidate' AND column_name IN ('score', 'match_band', 'field_scores')
		)`,
	).Scan(&exists); err != nil {
		t.Fatalf("check migration 51 schema after down: %v", err)
	}
	if !exists {
		t.Fatal("name match score columns still present after migration 51 down")
	}
}
