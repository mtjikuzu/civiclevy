package store_test

import (
	"io/fs"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/store"
)

func TestOutboundRequestMigrationDownDropsTable(t *testing.T) {
	t.Parallel()
	url := integrationURL(t)
	st, err := store.New(t.Context(), url, store.WithoutRuntimeRole())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(st.Close)
	if err := st.Init(t.Context()); err != nil {
		t.Fatalf("Init: %v", err)
	}
	data, err := fs.ReadFile(defaultMigrations, "00034_outbound_request.sql")
	if err != nil {
		t.Fatalf("read migration 34: %v", err)
	}
	parts := strings.SplitN(string(data), "-- +goose Down", 2)
	if len(parts) != 2 {
		t.Fatal("migration 34 has no down section")
	}
	if _, err := st.Exec(t.Context(), parts[1]); err != nil {
		t.Fatalf("execute down migration: %v", err)
	}
	var exists bool
	if err := st.QueryRow(t.Context(),
		`SELECT to_regclass('outbound_request') IS NOT NULL`).Scan(&exists); err != nil {
		t.Fatalf("check outbound_request after down: %v", err)
	}
	if exists {
		t.Fatal("outbound_request still exists after down migration")
	}
}
