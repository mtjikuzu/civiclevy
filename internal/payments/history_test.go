package payments

import (
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

const testJobTarget = "PAY-2"

var historyInstant = time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

func TestWriteHistoryPersistsPaymentsAttribution(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	writer := audit.NewWriter(clock.NewFixedClock(historyInstant))
	assertOfficerHistory(t, st, writer)
	assertJobHistory(t, st, writer)
}

func assertOfficerHistory(t *testing.T, st *store.Store, writer *audit.Writer) {
	t.Helper()
	ctx := officerContext(t)
	err := WriteHistory(ctx, st, writer, HistoryChange{
		Record: audit.HistoryRecord{
			Target: testTarget, TargetKind: "payment", TargetRevision: 1,
			Action: testAction, ChangedFields: []string{"state"},
		},
		Before: beforeRow,
		After:  afterRow,
	})
	if err != nil {
		t.Fatalf("write officer history: %v", err)
	}
	entry := readHistoryEntry(t, st, testTarget)
	if entry.Actor != testOfficerID || entry.Office != "A" ||
		entry.CorrelationReference != testRequestID || entry.Action != testAction {
		t.Fatalf("officer history entry = %+v", entry)
	}
	assertMetadata(t, entry.Metadata, map[string]any{
		MetadataRole:             RolePaymentsOfficer,
		MetadataSessionReference: testSession,
		MetadataClientAddress:    testClientAddress,
	})
	assertDigests(t, entry.Metadata, beforeRow, afterRow)
}

func assertJobHistory(t *testing.T, st *store.Store, writer *audit.Writer) {
	t.Helper()
	ctx := jobContext(t)
	err := WriteHistory(ctx, st, writer, HistoryChange{
		Record: audit.HistoryRecord{
			Target: testJobTarget, TargetKind: "payment", TargetRevision: 1,
			Action: testAction, ChangedFields: []string{"state"},
		},
		Before: beforeRow,
		After:  afterRow,
		JobRun: testJobRun,
	})
	if err != nil {
		t.Fatalf("write job history: %v", err)
	}
	entry := readHistoryEntry(t, st, testJobTarget)
	if entry.Actor != testServiceID {
		t.Fatalf("job actor = %q, want %q", entry.Actor, testServiceID)
	}
	assertMetadata(t, entry.Metadata, map[string]any{
		MetadataRole:          string(auth.RoleService),
		MetadataJobRun:        testJobRun,
		MetadataClientAddress: testClientAddress,
	})
	if _, exists := entry.Metadata[MetadataSessionReference]; exists {
		t.Fatalf("job history kept a session reference: %+v", entry.Metadata)
	}
	assertDigests(t, entry.Metadata, beforeRow, afterRow)
}

func openHistoryStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := OpenStore(t.Context(), storetest.MigratedURL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.ApplyRuntimeGrants(t.Context()); err != nil {
		t.Fatal(err)
	}
	return st
}

func readHistoryEntry(t *testing.T, st *store.Store, target string) audit.HistoryEntry {
	t.Helper()
	entries, err := audit.ReadHistory(t.Context(), st, target)
	if err != nil {
		t.Fatalf("read history for %s: %v", target, err)
	}
	if len(entries) != 1 {
		t.Fatalf("history for %s has %d entries, want 1", target, len(entries))
	}
	return entries[0]
}
