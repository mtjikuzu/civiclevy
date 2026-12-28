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

func sampleReinstatementNotice() ReinstatementNotice {
	return ReinstatementNotice{
		Registration:     "typereg-e3d-1",
		Taxpayer:         "taxpayer-e3d-1",
		TaxType:          "vat",
		RequestReference: "typeregstat-e3d-1",
		Owner:            "principal-owner",
		EffectiveDate:    "2026-07-01",
		Reason:           "verified",
		Actor:            "principal-checker-a",
		Office:           "A",
		RequestID:        "req-e3d-1",
		Revision:         2,
		Time:             outboxTime,
	}
}

func TestReinstatementEventIDIsStableAndScoped(t *testing.T) {
	t.Parallel()
	base := ReinstatementEventID("typereg-1", ActionFilingResumption, "2026-07-01")
	if !strings.HasPrefix(base, "reinst-") || len(base) != len("reinst-")+64 {
		t.Fatalf("reinstatement event id = %q", base)
	}
	if again := ReinstatementEventID("typereg-1", ActionFilingResumption, "2026-07-01"); again != base {
		t.Fatalf("same id = %q, want %q", again, base)
	}
	for _, other := range []string{
		ReinstatementEventID("typereg-2", ActionFilingResumption, "2026-07-01"),
		ReinstatementEventID("typereg-1", ActionCertificateReplacement, "2026-07-01"),
		ReinstatementEventID("typereg-1", ActionFilingResumption, "2026-07-02"),
	} {
		if other == base {
			t.Fatalf("changed notice reused id %q", other)
		}
	}
}

func TestAppendReinstatementEventsWritesBothAndConverges(t *testing.T) {
	t.Parallel()
	s := storetest.NewRegistry(t)
	notice := sampleReinstatementNotice()
	events, err := AppendReinstatementEvents(t.Context(), s, notice)
	if err != nil {
		t.Fatalf("AppendReinstatementEvents: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("events = %d, want 2", len(events))
	}
	if events[0].Type != EventType(ActionFilingResumption) ||
		events[1].Type != EventType(ActionCertificateReplacement) {
		t.Fatalf("event types = %q/%q", events[0].Type, events[1].Type)
	}
	for _, event := range events {
		if event.Data.EffectiveDate != notice.EffectiveDate ||
			event.Data.RegistrationReference != notice.Registration ||
			event.Data.TaxType != notice.TaxType ||
			event.Data.RequestReference != notice.RequestReference ||
			event.Data.Recipient != notice.Owner ||
			event.Data.PreviousState != "suspended" || event.Data.NextState != "active" ||
			event.Data.Revision != notice.Revision || event.Sequence != 1 {
			t.Fatalf("event data = %+v", event.Data)
		}
	}
	replayed, err := AppendReinstatementEvents(t.Context(), s, notice)
	if err != nil {
		t.Fatalf("replay AppendReinstatementEvents: %v", err)
	}
	if replayed[0].ID != events[0].ID || replayed[1].ID != events[1].ID {
		t.Fatalf("replay ids = %q/%q, want %q/%q",
			replayed[0].ID, replayed[1].ID, events[0].ID, events[1].ID)
	}
	for _, action := range []string{ActionFilingResumption, ActionCertificateReplacement} {
		rows := readStoredEvents(t, s, "type-reinstatement:"+notice.Registration+":"+action)
		if len(rows) != 1 {
			t.Fatalf("%s stored rows = %d, want 1", action, len(rows))
		}
		var envelope Event
		if err := json.Unmarshal(rows[0].envelope, &envelope); err != nil {
			t.Fatalf("decode envelope: %v", err)
		}
		if envelope.Data.EffectiveDate != notice.EffectiveDate {
			t.Fatalf("stored envelope effective date = %q, want %q",
				envelope.Data.EffectiveDate, notice.EffectiveDate)
		}
	}
}

func TestReadFilingResumptionDecodesValidEvent(t *testing.T) {
	t.Parallel()
	s := storetest.NewRegistry(t)
	notice := sampleReinstatementNotice()
	event, err := AppendFilingResumption(t.Context(), s, notice)
	if err != nil {
		t.Fatalf("AppendFilingResumption: %v", err)
	}
	got, err := ReadFilingResumption(event)
	if err != nil {
		t.Fatalf("ReadFilingResumption: %v", err)
	}
	if got.EventID != event.ID || got.Subject != event.Subject ||
		got.Registration != notice.Registration || got.TaxType != notice.TaxType ||
		got.EffectiveDate != notice.EffectiveDate ||
		got.RequestReference != notice.RequestReference ||
		!got.Time.Equal(notice.Time.UTC()) {
		t.Fatalf("parsed filing resumption = %+v", got)
	}
}

func TestReadFilingResumptionRejectsMalformedEvents(t *testing.T) {
	t.Parallel()
	valid := Event{
		ID:      "reinst-e3i",
		Type:    EventType(ActionFilingResumption),
		Subject: "type-reinstatement:reg-e3i:filing_resumption",
		Time:    outboxTime,
		Data: TransitionData{
			Action:                ActionFilingResumption,
			Revision:              1,
			RegistrationReference: "reg-e3i",
			TaxType:               "vat",
			EffectiveDate:         "2026-07-01",
		},
	}
	if _, err := ReadFilingResumption(valid); err != nil {
		t.Fatalf("valid event rejected: %v", err)
	}
	cases := []struct {
		name   string
		mutate func(*Event)
	}{
		{name: "missing event id", mutate: func(e *Event) { e.ID = "" }},
		{name: "wrong event type", mutate: func(e *Event) { e.Type = EventType(ActionYearEndChange) }},
		{name: "wrong action", mutate: func(e *Event) { e.Data.Action = ActionCertificateReplacement }},
		{name: "missing registration", mutate: func(e *Event) { e.Data.RegistrationReference = "" }},
		{name: "missing tax type", mutate: func(e *Event) { e.Data.TaxType = "" }},
		{name: "missing effective date", mutate: func(e *Event) { e.Data.EffectiveDate = "" }},
		{name: "invalid effective date", mutate: func(e *Event) { e.Data.EffectiveDate = "2026-7-1" }},
		{name: "missing revision", mutate: func(e *Event) { e.Data.Revision = 0 }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			event := valid
			tc.mutate(&event)
			if _, err := ReadFilingResumption(event); err == nil {
				t.Fatalf("%s = nil error, want error", tc.name)
			}
		})
	}
}

func TestAppendFilingResumptionAndCertificateReplacementDirectly(t *testing.T) {
	t.Parallel()
	s := storetest.NewRegistry(t)
	notice := sampleReinstatementNotice()
	notice.Revision = 0
	filing, err := AppendFilingResumption(t.Context(), s, notice)
	if err != nil {
		t.Fatalf("AppendFilingResumption: %v", err)
	}
	if filing.Type != EventType(ActionFilingResumption) || filing.Data.Revision != 1 {
		t.Fatalf("filing event = %+v", filing)
	}
	certificate, err := AppendCertificateReplacement(t.Context(), s, notice)
	if err != nil {
		t.Fatalf("AppendCertificateReplacement: %v", err)
	}
	if certificate.Type != EventType(ActionCertificateReplacement) || certificate.Data.Revision != 1 {
		t.Fatalf("certificate event = %+v", certificate)
	}
}

func TestReinstatementEventsValidateAndPropagateErrors(t *testing.T) {
	t.Parallel()
	s := storetest.NewRegistry(t)
	valid := sampleReinstatementNotice()
	invalid := []ReinstatementNotice{
		{EffectiveDate: "2026-07-01", Time: outboxTime},
		{Registration: "typereg-1", Time: outboxTime},
		{Registration: "typereg-1", EffectiveDate: "2026-07-01"},
	}
	for i, input := range invalid {
		if _, err := AppendReinstatementEvents(t.Context(), s, input); err == nil {
			t.Fatalf("invalid notice %d = nil, want error", i)
		}
		if _, err := AppendFilingResumption(t.Context(), s, input); err == nil {
			t.Fatalf("invalid filing notice %d = nil, want error", i)
		}
		if _, err := AppendCertificateReplacement(t.Context(), s, input); err == nil {
			t.Fatalf("invalid certificate notice %d = nil, want error", i)
		}
	}
	err := s.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := AppendReinstatementEvents(ctx, tx, valid); err != nil {
			return err
		}
		return errors.New("forced rollback")
	})
	if err == nil {
		t.Fatal("WithTx = nil, want forced rollback error")
	}
	for _, action := range []string{ActionFilingResumption, ActionCertificateReplacement} {
		rows := readStoredEvents(t, s, "type-reinstatement:"+valid.Registration+":"+action)
		if len(rows) != 0 {
			t.Fatalf("%s rows after rollback = %d, want 0", action, len(rows))
		}
	}
	s.Close()
	if _, err := AppendReinstatementEvents(t.Context(), s, valid); err == nil {
		t.Fatal("closed store AppendReinstatementEvents = nil, want error")
	}
}
