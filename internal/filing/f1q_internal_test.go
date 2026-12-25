package filing

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestF1qArchivedPackAndReplayVersionHelpersRefuseUnreadableRows(t *testing.T) {
	t.Parallel()
	if _, err := loadArchivedPack(t.Context(), nil, "checksum", "edition"); err == nil {
		t.Fatal("loadArchivedPack accepted a nil queryer")
	}
	readErr := errors.New("read failed")
	if _, err := loadArchivedPack(t.Context(), f1pFakeQueryer{row: f1pFakeRow{
		scan: func(...any) error { return readErr },
	}}, "checksum", "edition"); !errors.Is(err, readErr) {
		t.Fatalf("loadArchivedPack error = %v, want %v", err, readErr)
	}
	if _, err := loadArchivedPack(t.Context(), f1pFakeQueryer{row: f1pFakeRow{
		scan: func(...any) error { return pgx.ErrNoRows },
	}}, "checksum", "edition"); err == nil {
		t.Fatal("loadArchivedPack accepted a missing archive row")
	}

	if _, _, err := loadReplayVersionRecord(t.Context(), nil, "return-1", 1); err == nil {
		t.Fatal("loadReplayVersionRecord accepted a nil queryer")
	}
	if _, found, err := loadReplayVersionRecord(t.Context(), f1pFakeQueryer{row: f1pFakeRow{
		scan: func(...any) error { return pgx.ErrNoRows },
	}}, "return-1", 1); err != nil || found {
		t.Fatalf("loadReplayVersionRecord missing row = found %v, err %v", found, err)
	}
	if _, _, err := loadReplayVersionRecord(t.Context(), f1pFakeQueryer{row: f1pFakeRow{
		scan: func(...any) error { return readErr },
	}}, "return-1", 1); !errors.Is(err, readErr) {
		t.Fatalf("loadReplayVersionRecord error = %v, want %v", err, readErr)
	}
}
