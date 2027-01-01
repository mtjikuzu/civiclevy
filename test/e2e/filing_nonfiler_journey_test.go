package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/filing"
)

type filingJ34Event struct {
	Subject string
	Payload filing.ChronicNilDetectedPayload
}

func filingJ34Day(index int) string {
	return time.Date(2027, 1, 5, 0, 0, 0, 0, time.UTC).
		AddDate(0, index, 0).Format(time.DateOnly)
}

func filingJ34Period(index int) filing.ChronicNilDetectedPeriod {
	if index == 0 {
		return filing.ChronicNilDetectedPeriod{
			PeriodStart: "2026-12-15", PeriodEnd: "2027-01-01",
		}
	}
	start := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC).AddDate(0, index-1, 0)
	return filing.ChronicNilDetectedPeriod{
		PeriodStart: start.Format(time.DateOnly),
		PeriodEnd:   start.AddDate(0, 1, 0).Format(time.DateOnly),
	}
}

func filingJ34Events(t *testing.T, a *app) []filingJ34Event {
	t.Helper()
	rows, err := a.filingStore.Query(t.Context(),
		`SELECT subject, data FROM filing.outbox
		 WHERE event_type = $1 ORDER BY id`,
		filing.EventType(filing.ActionChronicNilDetected))
	if err != nil {
		t.Fatalf("query chronic_nil_detected events: %v", err)
	}
	defer rows.Close()
	events := make([]filingJ34Event, 0)
	for rows.Next() {
		var event filingJ34Event
		var raw []byte
		if err := rows.Scan(&event.Subject, &raw); err != nil {
			t.Fatalf("scan chronic_nil_detected event: %v", err)
		}
		if err := json.Unmarshal(raw, &event.Payload); err != nil {
			t.Fatalf("decode chronic_nil_detected payload: %v", err)
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate chronic_nil_detected events: %v", err)
	}
	return events
}

func filingJ34AssertEvent(t *testing.T, event filingJ34Event, registration string,
	periods []filing.ChronicNilDetectedPeriod,
) {
	t.Helper()
	if event.Subject != registration ||
		event.Payload.RegistrationReference != registration ||
		event.Payload.Count != len(periods) ||
		!reflect.DeepEqual(event.Payload.Periods, periods) {
		t.Fatalf("chronic_nil_detected event = %+v, want registration %s and periods %+v",
			event, registration, periods)
	}
}

func filingJ34Dispatch(t *testing.T, a *app) {
	t.Helper()
	a.dispatchPass(t)
	a.dispatchPass(t)
}

func filingJ34OpenAtPeriod(t *testing.T, a *app, clk *filingClock, registration string,
	index int,
) filing.ObligationView {
	t.Helper()
	clk.toDay(filingJ34Day(index))
	obligation := filingOpenObligation(t, a, testTokenApplicant1, registration)
	want := filingJ34Period(index)
	if obligation.State != "open" ||
		obligation.PeriodStart != want.PeriodStart || obligation.PeriodEnd != want.PeriodEnd {
		t.Fatalf("period %d obligation = %+v, want open %+v", index, obligation, want)
	}
	return obligation
}

func filingJ34FileNil(t *testing.T, a *app, clk *filingClock, registration string,
	index int,
) (filing.ReturnVersionView, filing.ChronicNilDetectedPeriod) {
	t.Helper()
	obligation := filingJ34OpenAtPeriod(t, a, clk, registration, index)
	path := "/api/v1/obligations/" + obligation.Reference + "/nil-return"
	resp := a.filingSubmitCall(t, fmt.Sprintf("nil return for period %d", index),
		http.MethodPost, path, testTokenApplicant1, "",
		fmt.Sprintf("filing-j34-nil-%02d", index))
	version := journeyDecodeResponse[filing.ReturnVersionView](t,
		fmt.Sprintf("nil return for period %d", index), resp, http.StatusCreated)
	if !version.Nil || version.Receipt == nil {
		t.Fatalf("nil return for period %d = %+v, want nil version with receipt", index, version)
	}
	return version, filing.ChronicNilDetectedPeriod{
		PeriodStart: obligation.PeriodStart, PeriodEnd: obligation.PeriodEnd,
	}
}

func filingJ34FileNonNil(t *testing.T, a *app, clk *filingClock, registration string,
	index int,
) {
	t.Helper()
	obligation := filingJ34OpenAtPeriod(t, a, clk, registration, index)
	opened := filingSaveCleanDraft(t, a, testTokenApplicant1, obligation.Reference)
	resp := a.filingSubmitCall(t, "non-nil return", http.MethodPost,
		"/api/v1/returns/"+opened.Reference+"/submission", testTokenApplicant1,
		`{"acknowledged_warnings":[]}`, "filing-j34-nonnil")
	version := journeyDecodeResponse[filing.ReturnVersionView](t,
		"non-nil return", resp, http.StatusCreated)
	if version.Nil || version.Receipt == nil {
		t.Fatalf("non-nil return = %+v, want non-nil version with receipt", version)
	}
}

func filingJ34AssertReceiptValid(t *testing.T, a *app, version filing.ReturnVersionView) {
	t.Helper()
	posted := journeyDecodeResponse[filing.ReturnVersionView](t,
		"read sixth posted nil version", a.filingSubmitCall(t,
			"read sixth posted nil version", http.MethodGet,
			"/api/v1/returns/"+version.Return+"/versions/1", testTokenApplicant1, "", ""),
		http.StatusOK)
	if posted.State != filing.ReturnStatePosted || !posted.Nil || posted.Digest != version.Digest ||
		version.Receipt == nil || version.Receipt.Digest != posted.Digest ||
		version.Receipt.FiledOn != posted.FiledOn {
		t.Fatalf("sixth nil version after posting = %+v, submission = %+v, want posted with matching receipt",
			posted, version)
	}
	public := journeyDecodeResponse[filing.ReceiptVerificationView](t,
		"publicly verify sixth nil receipt", journeyCall(t, a,
			"publicly verify sixth nil receipt", http.MethodGet,
			"/api/v1/filing-receipts/"+version.Receipt.Reference+"/verification",
			"", ""), http.StatusOK)
	if public.Status != filing.ReceiptStatusValid || public.Reference != version.Receipt.Reference ||
		public.Digest != posted.Digest || public.FiledOn != posted.FiledOn {
		t.Fatalf("sixth nil receipt verification = %+v, want valid for %+v", public, posted)
	}
}

func filingJ34AssertEventCount(t *testing.T, a *app, want int, step string) []filingJ34Event {
	t.Helper()
	events := filingJ34Events(t, a)
	if len(events) != want {
		t.Fatalf("chronic_nil_detected events %s = %d, want %d", step, len(events), want)
	}
	return events
}

func filingJ34FirstRun(t *testing.T, a *app, clk *filingClock, registration string,
) []filing.ChronicNilDetectedPeriod {
	t.Helper()
	run := make([]filing.ChronicNilDetectedPeriod, 0, 6)
	for index := 0; index < 5; index++ {
		_, period := filingJ34FileNil(t, a, clk, registration, index)
		run = append(run, period)
		filingJ34AssertEventCount(t, a, 0, "after period "+filingJ34Day(index))
	}
	version, period := filingJ34FileNil(t, a, clk, registration, 5)
	run = append(run, period)
	events := filingJ34AssertEventCount(t, a, 1, "after sixth nil")
	filingJ34Dispatch(t, a)
	filingJ34AssertEvent(t, events[0], registration, run)
	filingJ34AssertReceiptValid(t, a, version)
	return run
}

func filingJ34SecondRun(t *testing.T, a *app, clk *filingClock, registration string,
	firstRun []filing.ChronicNilDetectedPeriod,
) {
	t.Helper()
	run := make([]filing.ChronicNilDetectedPeriod, 0, 6)
	for index := 8; index < 13; index++ {
		_, period := filingJ34FileNil(t, a, clk, registration, index)
		run = append(run, period)
		filingJ34AssertEventCount(t, a, 1, "during second-run nil returns")
	}
	_, period := filingJ34FileNil(t, a, clk, registration, 13)
	run = append(run, period)
	events := filingJ34AssertEventCount(t, a, 2, "after second run")
	filingJ34AssertEvent(t, events[0], registration, firstRun)
	filingJ34AssertEvent(t, events[1], registration, run)
}

// TestFilingJ34ChronicNilSignalThroughHTTP proves F4o on the production build:
// six consecutive monthly nil returns publish one chronic_nil_detected fact
// naming the registration and six periods while the sixth return keeps a valid
// receipt, a seventh nil return publishes nothing for the same run, and a
// non-nil return resets the count so six further nil returns publish a new
// event for the new run.
func TestFilingJ34ChronicNilSignalThroughHTTP(t *testing.T) {
	t.Parallel()
	a := startAppWithSteppedDelivery(t, newTestDatabase(t, "filingj34").url)
	fx := registerAndApproveTaxpayer(t, a, registrationSetup{})
	vat := activateVAT(t, a, fx, "", "")
	a.dispatchPass(t)
	clk := newFilingClock(t, a)

	firstRun := filingJ34FirstRun(t, a, clk, vat.Reference)
	filingJ34FileNil(t, a, clk, vat.Reference, 6)
	filingJ34AssertEventCount(t, a, 1, "after seventh nil")

	filingJ34FileNonNil(t, a, clk, vat.Reference, 7)
	filingJ34AssertEventCount(t, a, 1, "after non-nil reset")
	filingJ34SecondRun(t, a, clk, vat.Reference, firstRun)
	a.finishDelivery(t)
}
