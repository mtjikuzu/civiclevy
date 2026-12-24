package store_test

import (
	"io/fs"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/store"
)

func TestTerminalGroundEvidenceMigrationUpAndDown(t *testing.T) {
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
		`SELECT to_regclass('terminal_ground_evidence') IS NOT NULL
		    AND to_regclass('case_linked_party') IS NOT NULL
		    AND EXISTS (
		        SELECT 1 FROM information_schema.columns
		        WHERE table_name = 'deregistration_ground_verification'
		          AND column_name = 'terminal_outcome'
		    )
		    AND EXISTS (
		        SELECT 1 FROM information_schema.columns
		        WHERE table_name = 'taxpayer_status_request'
		          AND column_name = 'terminal_outcome'
		    )`,
	).Scan(&exists); err != nil {
		t.Fatalf("check migration 49 schema after up: %v", err)
	}
	if !exists {
		t.Fatal("terminal ground evidence schema missing after migration 49 up")
	}
	data, err := fs.ReadFile(defaultMigrations, "00049_terminal_ground_evidence.sql")
	if err != nil {
		t.Fatalf("read migration 49: %v", err)
	}
	parts := strings.SplitN(string(data), "-- +goose Down", 2)
	if len(parts) != 2 {
		t.Fatal("migration 49 has no down section")
	}
	if _, err := st.Exec(t.Context(), parts[1]); err != nil {
		t.Fatalf("execute down migration 49: %v", err)
	}
	if err := st.QueryRow(t.Context(),
		`SELECT to_regclass('terminal_ground_evidence') IS NULL
		    AND to_regclass('case_linked_party') IS NULL
		    AND NOT EXISTS (
		        SELECT 1 FROM information_schema.columns
		        WHERE table_name = 'deregistration_ground_verification'
		          AND column_name = 'terminal_outcome'
		    )
		    AND NOT EXISTS (
		        SELECT 1 FROM information_schema.columns
		        WHERE table_name = 'taxpayer_status_request'
		          AND column_name = 'terminal_outcome'
		    )`,
	).Scan(&exists); err != nil {
		t.Fatalf("check migration 49 schema after down: %v", err)
	}
	if !exists {
		t.Fatal("terminal ground evidence schema still present after migration 49 down")
	}
}
