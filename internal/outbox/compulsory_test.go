package outbox

import (
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func sampleCompulsoryNotice(request string) CompulsoryRegistrationNotice {
	return CompulsoryRegistrationNotice{
		Request:           request,
		Registration:      "typereg-e6a-1",
		Taxpayer:          "taxpayer-e6a-1",
		Owner:             "principal-owner",
		Recipient:         "principal-owner",
		TaxType:           "vat",
		Outcome:           "active",
		EffectiveDate:     "2026-04-01",
		Source:            "evidenced_turnover",
		EvidenceReference: "TURNOVER6000",
		Actor:             "principal-supervisor-a",
		Office:            "A",
		RequestID:         "req-e6a-notice",
		Time:              outboxTime,
	}
}

func sampleFilingStart(registration, effective string) FilingRegistrationStartNotice {
	return FilingRegistrationStartNotice{
		Application:   "app-e6a-1",
		Registration:  registration,
		Taxpayer:      "taxpayer-e6a-1",
		TaxType:       "vat",
		EffectiveDate: effective,
		Source:        "evidenced_turnover",
		Actor:         "principal-supervisor-a",
		Office:        "A",
		RequestID:     "req-e6a-filing",
		Time:          outboxTime,
	}
}

func TestAppendCompulsoryRegistrationNoticeValidatesAndConverges(t *testing.T) {
	t.Parallel()
	s := storetest.NewRegistry(t)
	valid := sampleCompulsoryNotice("typereg-e6a-notice")
	for i, mutate := range []func(*CompulsoryRegistrationNotice){
		func(n *CompulsoryRegistrationNotice) { n.Request = "" },
		func(n *CompulsoryRegistrationNotice) { n.Recipient = "" },
		func(n *CompulsoryRegistrationNotice) { n.TaxType = "" },
		func(n *CompulsoryRegistrationNotice) { n.Outcome = "" },
		func(n *CompulsoryRegistrationNotice) { n.EffectiveDate = "2026-02-30" },
		func(n *CompulsoryRegistrationNotice) { n.Time = time.Time{} },
	} {
		invalid := valid
		mutate(&invalid)
		if _, err := AppendCompulsoryRegistrationNotice(t.Context(), s, invalid); err == nil {
			t.Fatalf("invalid compulsory notice %d = nil, want error", i)
		}
	}
	first, err := AppendCompulsoryRegistrationNotice(t.Context(), s, valid)
	requireNoError(t, "append first compulsory notice", err)
	if first.ID != CompulsoryRegistrationNoticeEventID(valid.Request) ||
		first.Subject != "compulsory-registration:"+valid.Request ||
		first.Type != EventType(ActionCompulsoryRegistrationNotice) ||
		first.Data.Recipient != valid.Recipient || first.Data.EffectiveDate != valid.EffectiveDate ||
		first.Data.RegistrationReference != valid.Registration || first.Data.TaxpayerReference != valid.Taxpayer ||
		first.Data.BasisReference != valid.EvidenceReference || first.Data.TaxType != valid.TaxType {
		t.Fatalf("compulsory notice event = %+v", first)
	}
	again, err := AppendCompulsoryRegistrationNotice(t.Context(), s, valid)
	requireNoError(t, "append repeat compulsory notice", err)
	if again.ID != first.ID || len(readStoredEvents(t, s, first.Subject)) != 1 {
		t.Fatal("repeated compulsory notice duplicated the stored event")
	}
	if CompulsoryRegistrationNoticeEventID("a") == CompulsoryRegistrationNoticeEventID("b") {
		t.Fatal("compulsory notice id ignored request reference")
	}
}

func TestAppendFilingRegistrationStartValidatesAndReads(t *testing.T) {
	t.Parallel()
	s := storetest.NewRegistry(t)
	valid := sampleFilingStart("typereg-e6a-filing", "2026-04-01")
	for i, mutate := range []func(*FilingRegistrationStartNotice){
		func(n *FilingRegistrationStartNotice) { n.Registration = "" },
		func(n *FilingRegistrationStartNotice) { n.Taxpayer = "" },
		func(n *FilingRegistrationStartNotice) { n.TaxType = "" },
		func(n *FilingRegistrationStartNotice) { n.EffectiveDate = "not-a-day" },
		func(n *FilingRegistrationStartNotice) { n.Time = time.Time{} },
	} {
		invalid := valid
		mutate(&invalid)
		if _, err := AppendFilingRegistrationStart(t.Context(), s, invalid); err == nil {
			t.Fatalf("invalid filing start %d = nil, want error", i)
		}
	}
	first, err := AppendFilingRegistrationStart(t.Context(), s, valid)
	requireNoError(t, "append first filing start", err)
	if first.ID != FilingRegistrationStartEventID(valid.Registration, valid.EffectiveDate) ||
		first.Subject != "filing-registration:"+valid.Registration ||
		first.Data.Destination != DestinationFiling || first.Data.Action != ActionFilingRegistrationStart {
		t.Fatalf("filing start event = %+v", first)
	}
	again, err := AppendFilingRegistrationStart(t.Context(), s, valid)
	requireNoError(t, "append repeat filing start", err)
	if again.ID != first.ID || len(readStoredEvents(t, s, first.Subject)) != 1 {
		t.Fatal("repeated filing start duplicated the stored event")
	}
	read, err := ReadFilingRegistrationStart(first)
	requireNoError(t, "read filing start", err)
	if read.EventID != first.ID || read.Application != valid.Application ||
		read.Registration != valid.Registration || read.Taxpayer != valid.Taxpayer ||
		read.TaxType != valid.TaxType || read.EffectiveDate != valid.EffectiveDate ||
		read.Subject != first.Subject || !read.Time.Equal(outboxTime) {
		t.Fatalf("read filing start = %+v", read)
	}
	if FilingRegistrationStartEventID("a", "2026-04-01") == FilingRegistrationStartEventID("b", "2026-04-01") ||
		FilingRegistrationStartEventID("a", "2026-04-01") == FilingRegistrationStartEventID("a", "2026-04-02") {
		t.Fatal("filing start id ignored registration or effective date")
	}
	for i, mutate := range []func(*Event){
		func(e *Event) { e.ID = "" },
		func(e *Event) { e.Type = "other" },
		func(e *Event) { e.Data.Action = "other" },
		func(e *Event) { e.Data.RegistrationReference = "" },
		func(e *Event) { e.Data.TaxpayerReference = "" },
		func(e *Event) { e.Data.TaxType = "" },
		func(e *Event) { e.Data.EffectiveDate = "" },
		func(e *Event) { e.Data.EffectiveDate = "bad" },
	} {
		broken := first
		mutate(&broken)
		if _, err := ReadFilingRegistrationStart(broken); err == nil {
			t.Fatalf("read invalid filing start %d = nil, want error", i)
		}
	}
}
