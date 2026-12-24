package store_test

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

// Given the migrations, when searched, then no simulated Filing table has a
// foreign key to a registry table, and the event id stays a plain unique key.
func TestF0mSimulatedFilingTablesHaveNoRegistryForeignKey(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
	var foreignKeys int
	if err := st.QueryRow(t.Context(),
		`SELECT count(*)
		 FROM pg_constraint c
		 JOIN pg_class t ON t.oid = c.conrelid
		 JOIN pg_namespace n ON n.oid = t.relnamespace
		 WHERE c.contype = 'f'
		   AND n.nspname = 'registry'
		   AND t.relname IN (
		     'year_end_filing_instruction',
		     'filing_registration_start',
		     'filing_back_period',
		     'filing_schedule_projection'
		   )`,
	).Scan(&foreignKeys); err != nil {
		t.Fatalf("count simulated Filing foreign keys: %v", err)
	}
	if foreignKeys != 0 {
		t.Fatalf("simulated Filing foreign keys = %d, want 0", foreignKeys)
	}
	var uniqueEvents int
	if err := st.QueryRow(t.Context(),
		`SELECT count(*)
		 FROM pg_constraint c
		 JOIN pg_class t ON t.oid = c.conrelid
		 JOIN pg_namespace n ON n.oid = t.relnamespace
		 WHERE c.contype = 'u'
		   AND n.nspname = 'registry'
		   AND t.relname IN ('year_end_filing_instruction', 'filing_registration_start')
		   AND array_length(c.conkey, 1) = 1
		   AND (SELECT attname FROM pg_attribute
		        WHERE attrelid = t.oid AND attnum = c.conkey[1]) = 'event_id'`,
	).Scan(&uniqueEvents); err != nil {
		t.Fatalf("count simulated Filing event id unique keys: %v", err)
	}
	if uniqueEvents != 2 {
		t.Fatalf("event id unique keys = %d, want 2", uniqueEvents)
	}
}
