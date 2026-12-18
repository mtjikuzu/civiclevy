package audit

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func TestWriteHistoryPersistsMetadata(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
	writer := NewWriter(clock.NewFixedClock(fixedTime()))
	rec := historyRecord()
	rec.Metadata = map[string]any{
		"effective_date":  "2026-06-18",
		"retention_years": 10,
		"retention_until": "2036-06-18",
		"read_only":       true,
	}
	if err := writer.WriteHistory(t.Context(), st, rec); err != nil {
		t.Fatalf("write history with metadata: %v", err)
	}
	entries, err := ReadHistory(t.Context(), st, rec.Target)
	if err != nil {
		t.Fatalf("read history with metadata: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("history entries = %d, want 1", len(entries))
	}
	metadata := entries[0].Metadata
	if metadata["effective_date"] != "2026-06-18" || metadata["retention_until"] != "2036-06-18" ||
		metadata["read_only"] != true {
		t.Fatalf("history metadata = %+v", metadata)
	}
	var got string
	if err := st.QueryRow(t.Context(),
		`SELECT metadata->>'effective_date' || ':' || (metadata->>'retention_years')
		 FROM history_record WHERE target = $1`, rec.Target).Scan(&got); err != nil {
		t.Fatalf("read persisted metadata: %v", err)
	}
	if got != "2026-06-18:10" {
		t.Fatalf("persisted history metadata = %q", got)
	}
}
