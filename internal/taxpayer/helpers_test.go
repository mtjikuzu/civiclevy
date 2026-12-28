package taxpayer

import (
	"errors"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

var fixedInstant = time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

func newTestService(t *testing.T) (*Service, *store.Store, countrypack.TINRule) {
	t.Helper()
	c := clock.NewFixedClock(fixedInstant)
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	st := storetest.NewRegistryAdmin(t)
	svc := NewService(st, pack, audit.NewWriter(c), c)
	return svc, st, pack.TINRule()
}

func newLimitedService(t *testing.T, maxSerial int64) (*Service, *store.Store, countrypack.TINRule) {
	t.Helper()
	return newRangeService(t, 1, maxSerial)
}

func newRangeService(t *testing.T, minSerial, maxSerial int64) (*Service, *store.Store, countrypack.TINRule) {
	t.Helper()
	c := clock.NewFixedClock(fixedInstant)
	loaded, err := testpack.Default(c)
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	pack := *loaded
	pack.TIN.MinSerial = minSerial
	pack.TIN.MaxSerial = maxSerial
	st := storetest.NewRegistryAdmin(t)
	svc := NewService(st, &pack, audit.NewWriter(c), c)
	return svc, st, pack.TINRule()
}

func testCommand(party, requestID string) Command {
	return Command{
		Party:     party,
		Actor:     domain.PrincipalID("principal-service"),
		Office:    "A",
		RequestID: requestID,
	}
}

func scalarInt(t *testing.T, s *store.Store, query string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := s.QueryRow(t.Context(), query, args...).Scan(&n); err != nil {
		t.Fatalf("scalarInt %q: %v", query, err)
	}
	return n
}

func readFreshTaxpayer(t *testing.T, s *store.Store, party string) Record {
	t.Helper()
	var r Record
	var tin string
	err := s.QueryRow(t.Context(),
		`SELECT reference, party, tin, to_char(registered_on, 'YYYY-MM-DD'), status, created_at
		 FROM taxpayer WHERE party = $1`,
		party,
	).Scan(&r.Reference, &r.Party, &tin, &r.RegisteredOn, &r.Status, &r.CreatedAt)
	if err != nil {
		t.Fatalf("fresh read taxpayer %q: %v", party, err)
	}
	r.TIN = domain.TIN(tin)
	return r
}

func assertRecordMatches(t *testing.T, want, got Record) {
	t.Helper()
	if got.Reference != want.Reference || got.Party != want.Party || got.TIN != want.TIN {
		t.Fatalf("fresh record identity = %+v, want %+v", got, want)
	}
	if got.RegisteredOn != want.RegisteredOn || got.Status != want.Status {
		t.Fatalf("fresh record fields = %+v, want %+v", got, want)
	}
	if !got.CreatedAt.Equal(want.CreatedAt) {
		t.Fatalf("fresh created_at = %v, want %v", got.CreatedAt, want.CreatedAt)
	}
}

func assertSingleHistory(t *testing.T, s *store.Store, reference string, cmd Command) {
	t.Helper()
	entries, err := audit.ReadHistory(t.Context(), s, reference)
	if err != nil {
		t.Fatalf("ReadHistory(%q): %v", reference, err)
	}
	if len(entries) != 1 {
		t.Fatalf("history rows for %q = %d, want 1", reference, len(entries))
	}
	e := entries[0]
	if e.Action != HistoryActionTINAssigned || e.TargetRevision != 1 {
		t.Fatalf("history action/revision = %q/%d", e.Action, e.TargetRevision)
	}
	if e.Actor != string(cmd.Actor) || e.Office != cmd.Office || e.Channel != "service" {
		t.Fatalf("history context = %+v, want actor/office/service", e)
	}
	if e.Outcome != "success" || e.NextState != StatusActive || e.Purpose != "permanent_tin" {
		t.Fatalf("history outcome/state/purpose = %+v", e)
	}
	if e.CorrelationReference != cmd.RequestID {
		t.Fatalf("history correlation = %q, want %q", e.CorrelationReference, cmd.RequestID)
	}
	if !e.RecordedAt.Equal(fixedInstant) {
		t.Fatalf("history recorded_at = %v, want %v", e.RecordedAt, fixedInstant)
	}
	if len(e.ChangedFields) != 3 || e.ChangedFields[0] != "party" || e.ChangedFields[1] != "tin" || e.ChangedFields[2] != "status" {
		t.Fatalf("history changed fields = %v", e.ChangedFields)
	}
}

func assertFreshNoRows(t *testing.T, s *store.Store) {
	t.Helper()
	if got := scalarInt(t, s, `SELECT count(*) FROM taxpayer`); got != 0 {
		t.Fatalf("taxpayer rows = %d, want 0", got)
	}
	if got := scalarInt(t, s, `SELECT count(*) FROM history_record WHERE action = $1`, HistoryActionTINAssigned); got != 0 {
		t.Fatalf("history rows = %d, want 0", got)
	}
	if got := scalarInt(t, s, `SELECT next_serial FROM tin_sequence WHERE id = 1`); got != 1 {
		t.Fatalf("sequence next_serial = %d, want 1", got)
	}
}

func assertErrorIs(t *testing.T, err, target error) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Fatalf("error = %v, want %v", err, target)
	}
}
