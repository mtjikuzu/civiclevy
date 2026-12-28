package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func sampleYearEndNotice() YearEndChangeNotice {
	return YearEndChangeNotice{
		Amendment:             "app-e2j-1",
		Party:                 "party-e2j-1",
		Taxpayer:              "taxpayer-e2j-1",
		RegistrationReference: "typereg-e2j-1",
		PreviousYearEnd:       "02-28",
		NewYearEnd:            "12-31",
		EffectiveDate:         "2026-12-15",
		TaxpayerRevision:      2,
		Actor:                 "principal-checker-a",
		Office:                "A",
		RequestID:             "req-e2j-1",
		Time:                  outboxTime,
	}
}

func TestYearEndChangeEventIDStableAndScoped(t *testing.T) {
	t.Parallel()
	base := YearEndChangeEventID("app-1", "02-28", "12-31", 2)
	if !strings.HasPrefix(base, "fye-") || len(base) != len("fye-")+64 {
		t.Fatalf("year end event id = %q", base)
	}
	if again := YearEndChangeEventID("app-1", "02-28", "12-31", 2); again != base {
		t.Fatalf("same year end id = %q, want %q", again, base)
	}
	for _, other := range []string{
		YearEndChangeEventID("app-2", "02-28", "12-31", 2),
		YearEndChangeEventID("app-1", "02-27", "12-31", 2),
		YearEndChangeEventID("app-1", "02-28", "12-30", 2),
		YearEndChangeEventID("app-1", "02-28", "12-31", 3),
	} {
		if other == base {
			t.Fatalf("changed year end change reused id %q", other)
		}
	}
}

func TestAppendYearEndChangeCarriesDatesRevisionAndReplayConverges(t *testing.T) {
	t.Parallel()
	s := storetest.NewRegistry(t)
	notice := sampleYearEndNotice()
	event, err := AppendYearEndChange(t.Context(), s, notice)
	if err != nil {
		t.Fatalf("AppendYearEndChange: %v", err)
	}
	if event.ID != YearEndChangeEventID(notice.Amendment, notice.PreviousYearEnd, notice.NewYearEnd, notice.TaxpayerRevision) {
		t.Fatalf("event id = %q", event.ID)
	}
	if event.Type != EventType(ActionYearEndChange) || event.Subject != YearEndChangeSubject(notice.Taxpayer) {
		t.Fatalf("event type/subject = %q/%q", event.Type, event.Subject)
	}
	if event.Sequence != 1 || event.Data.Revision != notice.TaxpayerRevision ||
		event.Data.TaxpayerRevision != notice.TaxpayerRevision ||
		event.Data.PreviousYearEnd != notice.PreviousYearEnd ||
		event.Data.NewYearEnd != notice.NewYearEnd ||
		event.Data.RegistrationReference != notice.RegistrationReference ||
		event.Data.EffectiveDate != notice.EffectiveDate ||
		event.Data.TaxpayerReference != notice.Taxpayer ||
		event.Data.RequestReference != notice.Amendment ||
		event.Data.Destination != DestinationFiling {
		t.Fatalf("event data = %+v", event.Data)
	}
	replayed, err := AppendYearEndChange(t.Context(), s, notice)
	if err != nil {
		t.Fatalf("replay AppendYearEndChange: %v", err)
	}
	if replayed.ID != event.ID {
		t.Fatalf("replay id = %q, want %q", replayed.ID, event.ID)
	}
	rows := readStoredEvents(t, s, event.Subject)
	if len(rows) != 1 {
		t.Fatalf("stored year end events = %d, want 1", len(rows))
	}
	var envelope Event
	if err := json.Unmarshal(rows[0].envelope, &envelope); err != nil {
		t.Fatalf("decode envelope: %v", err)
	}
	parsed, err := ReadYearEndChange(envelope)
	if err != nil {
		t.Fatalf("ReadYearEndChange: %v", err)
	}
	if parsed.EventID != event.ID || parsed.Subject != event.Subject ||
		parsed.Amendment != notice.Amendment || parsed.Taxpayer != notice.Taxpayer ||
		parsed.RegistrationReference != notice.RegistrationReference ||
		parsed.PreviousYearEnd != notice.PreviousYearEnd || parsed.NewYearEnd != notice.NewYearEnd ||
		parsed.EffectiveDate != notice.EffectiveDate ||
		parsed.TaxpayerRevision != notice.TaxpayerRevision || !parsed.Time.Equal(notice.Time) {
		t.Fatalf("parsed year end change = %+v", parsed)
	}
}

func TestAppendYearEndChangeOrdersChangesPerTaxpayerRevision(t *testing.T) {
	t.Parallel()
	s := storetest.NewRegistry(t)
	first := sampleYearEndNotice()
	first.TaxpayerRevision = 2
	second := first
	second.Amendment = "app-e2j-2"
	second.PreviousYearEnd = "12-31"
	second.NewYearEnd = "06-30"
	second.TaxpayerRevision = 3
	firstEvent, err := AppendYearEndChange(t.Context(), s, first)
	if err != nil {
		t.Fatalf("first AppendYearEndChange: %v", err)
	}
	secondEvent, err := AppendYearEndChange(t.Context(), s, second)
	if err != nil {
		t.Fatalf("second AppendYearEndChange: %v", err)
	}
	rows := readStoredEvents(t, s, YearEndChangeSubject(first.Taxpayer))
	if len(rows) != 2 || rows[0].eventID != firstEvent.ID || rows[1].eventID != secondEvent.ID {
		t.Fatalf("ordered year end events = %+v", rows)
	}
	if rows[0].revision != 2 || rows[1].revision != 3 {
		t.Fatalf("ordered revisions = %d/%d, want 2/3", rows[0].revision, rows[1].revision)
	}
}

func TestAppendYearEndChangeRollsBackAndValidates(t *testing.T) {
	t.Parallel()
	s := storetest.NewRegistry(t)
	invalid := []YearEndChangeNotice{
		{},
		{Amendment: "a", Party: "p", Taxpayer: "t", PreviousYearEnd: "02-28", NewYearEnd: "12-31", TaxpayerRevision: 2},
		{Amendment: "a", Party: "p", Taxpayer: "t", PreviousYearEnd: "02-28", NewYearEnd: "12-31", TaxpayerRevision: 0, Time: outboxTime},
		{Amendment: "a", Party: "p", Taxpayer: "t", PreviousYearEnd: "2-28", NewYearEnd: "12-31", TaxpayerRevision: 2, Time: outboxTime},
		{Amendment: "a", Party: "p", Taxpayer: "t", PreviousYearEnd: "02-28", NewYearEnd: "13-31", TaxpayerRevision: 2, Time: outboxTime},
		{Amendment: "a", Party: "p", Taxpayer: "t", PreviousYearEnd: "02-28", NewYearEnd: "12-31", EffectiveDate: "2026-02-30", TaxpayerRevision: 2, Time: outboxTime},
	}
	for i, notice := range invalid {
		if _, err := AppendYearEndChange(t.Context(), s, notice); err == nil {
			t.Fatalf("invalid year end notice %d = nil, want error", i)
		}
	}
	valid := sampleYearEndNotice()
	err := s.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := AppendYearEndChange(ctx, tx, valid); err != nil {
			return err
		}
		return errors.New("forced rollback")
	})
	if err == nil {
		t.Fatal("WithTx = nil, want forced rollback error")
	}
	if rows := readStoredEvents(t, s, YearEndChangeSubject(valid.Taxpayer)); len(rows) != 0 {
		t.Fatalf("year end events after rollback = %d, want 0", len(rows))
	}
	s.Close()
	if _, err := AppendYearEndChange(t.Context(), s, valid); err == nil {
		t.Fatal("closed store AppendYearEndChange = nil, want error")
	}
}

func TestReadYearEndChangeRejectsInvalidEvents(t *testing.T) {
	t.Parallel()
	s := storetest.NewRegistry(t)
	validNotice := sampleYearEndNotice()
	validEvent, err := AppendYearEndChange(t.Context(), s, validNotice)
	if err != nil {
		t.Fatalf("AppendYearEndChange: %v", err)
	}
	mutations := []struct {
		name   string
		mutate func(*Event)
	}{
		{name: "missing id", mutate: func(e *Event) { e.ID = "" }},
		{name: "wrong type", mutate: func(e *Event) { e.Type = EventType("other") }},
		{name: "missing amendment", mutate: func(e *Event) { e.Data.RequestReference = "" }},
		{name: "missing taxpayer", mutate: func(e *Event) { e.Data.TaxpayerReference = "" }},
		{name: "missing previous", mutate: func(e *Event) { e.Data.PreviousYearEnd = "" }},
		{name: "missing new", mutate: func(e *Event) { e.Data.NewYearEnd = "" }},
		{name: "missing revision", mutate: func(e *Event) { e.Data.TaxpayerRevision = 0 }},
		{name: "revision mismatch", mutate: func(e *Event) { e.Data.Revision = 9 }},
		{name: "invalid previous", mutate: func(e *Event) { e.Data.PreviousYearEnd = "02-30" }},
		{name: "invalid new", mutate: func(e *Event) { e.Data.NewYearEnd = "99-99" }},
		{name: "invalid effective date", mutate: func(e *Event) { e.Data.EffectiveDate = "2026-02-30" }},
	}
	for _, tc := range mutations {
		event := validEvent
		tc.mutate(&event)
		if _, err := ReadYearEndChange(event); err == nil {
			t.Fatalf("ReadYearEndChange %s = nil, want error", tc.name)
		}
	}
}
