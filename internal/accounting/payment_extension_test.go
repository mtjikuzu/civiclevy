package accounting

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	extensionURL    = "/api/v1/liabilities/LIAB-1/payment-extensions"
	firstExtension  = `{"sequence":1,"reason":"Awaiting a remittance"}`
	secondExtension = `{"sequence":2,"reason":"Remittance delayed"}`
)

func extensionSetup(t *testing.T, minor int64) requestFixture {
	t.Helper()
	f := newAssessmentFixture(t)
	payload := f.Handoff("MONTHLY", minor)
	payload["period_start"], payload["period_end"] = "2026-02-01", "2026-03-01"
	payload["due_date"], payload["statutory_due_date"] = "2026-03-25", "2026-03-20"
	f.post(t, payload)
	if _, err := f.store.Exec(t.Context(), "INSERT INTO registration_view VALUES ($1,'vat',$2,'A','active','active',1)", f.Registration, f.Taxpayer); err != nil {
		t.Fatal(err)
	}
	s := NewRequests(f.store, f.Pack, f.Clock)
	h, err := s.OfficerHandler()
	if err != nil {
		t.Fatal(err)
	}
	return requestFixture{service: s, handler: h, maker: checker("maker", officer), other: checker(firstSigner, supervisorRole)}
}

func (f requestFixture) extend(t *testing.T, body string) Request {
	t.Helper()
	raw := f.call(t, f.maker, extensionURL, body, 200, "")
	var r Request
	if err := json.Unmarshal([]byte(raw), &r); err != nil || r.Kind != "payment_extension" || r.State != pendingReview || r.Revision != 2 {
		t.Fatal(raw)
	}
	return r
}

func (f requestFixture) checkExtensions(t *testing.T, dates ...string) {
	t.Helper()
	var ok bool
	err := f.service.store.QueryRow(t.Context(), `SELECT
        (SELECT count(*) FROM liability_due_date)=1+cardinality($1::text[])
        AND (SELECT count(*) FROM payment_extension)=cardinality($1)
        AND ARRAY(SELECT e.due_on::text FROM payment_extension e
            JOIN request r ON r.id=e.request_id
            JOIN liability_due_date d USING (liability_id,due_on)
            WHERE r.state='completed' AND d.cause='payment_extension' AND d.statutory_due_on='2026-03-20'
            ORDER BY e.sequence)=$1`, append([]string{}, dates...)).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("expected completed extensions %v, err = %v", dates, err)
	}
}

func TestJL39MonthlyPaymentExtensionsAndLimit(t *testing.T) {
	t.Parallel()
	f := extensionSetup(t, 100)
	for i, body := range []string{firstExtension, secondExtension} {
		r := f.extend(t, body)
		f.call(t, f.other, RequestsPath+r.Reference+decisionPath, approveTwo, 200, "")
		f.checkExtensions(t, []string{"2026-04-25", "2026-05-10"}[:i+1]...)
	}
	f.call(t, f.maker, extensionURL, `{"sequence":3,"reason":"More time"}`, 409, "extension_limit_reached")
}

func TestJL39PendingPaymentExtensionExcludesAnother(t *testing.T) {
	t.Parallel()
	f := extensionSetup(t, 100)
	f.key = "first"
	first := f.extend(t, firstExtension)
	if f.extend(t, firstExtension).ID != first.ID {
		t.Fatal("keyed replay created another request")
	}
	f.key = ""
	f.call(t, f.maker, extensionURL, secondExtension, 409, string(domain.ReasonExtensionAlreadyOpen))
	f.checkExtensions(t)
	f.call(t, f.other, RequestsPath+first.Reference+decisionPath, `{"revision":2,"decision":"reject","reason":"Insufficient evidence"}`, 200, "")
	f.extend(t, firstExtension)
}

func TestVoidLiabilityCannotBeExtended(t *testing.T) {
	t.Parallel()
	f := extensionSetup(t, 0)
	f.call(t, f.maker, extensionURL, firstExtension, 409, string(domain.ReasonLiabilitySettled))
}

func TestPaymentExtensionCalendar(t *testing.T) {
	t.Parallel()
	day := func(raw string) time.Time {
		t.Helper()
		d, err := time.Parse(time.DateOnly, raw)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	for _, tc := range []struct {
		end, due, want string
		pct            int
	}{
		{"2026-02-01", "2028-01-31", "2028-02-29", 100},
		{"2026-02-01", "2026-03-25", "2026-04-10", 50},
		{"2027-01-01", "2026-08-31", "2027-02-28", 50},
		{"2026-01-10", "2026-02-13", "2026-02-16", 25},
	} {
		got := extensionDate(day("2026-01-01"), day(tc.end), day(tc.due), tc.pct)
		if !got.Equal(day(tc.want)) {
			t.Errorf("%+v: got %v", tc, got)
		}
	}
}

type extensionAccessStub struct{ denied error }

func (a *extensionAccessStub) AuthorizePaymentExtension(context.Context, domain.PrincipalID, string, string) error {
	return a.denied
}

func TestPaymentExtensionCorrectionAndAccess(t *testing.T) {
	t.Parallel()
	f := extensionSetup(t, 100)
	f.call(t, f.maker, "/api/v1/liabilities/unknown/payment-extensions", firstExtension, 404, "")
	wrongOffice := f.maker
	wrongOffice.Office, wrongOffice.Offices = "B", []auth.Office{"B"}
	f.call(t, wrongOffice, extensionURL, firstExtension, 404, "")
	f.call(t, f.other, extensionURL, firstExtension, 403, "role_missing")
	f.call(t, f.maker, extensionURL, `{"sequence":1,"reason":" "}`, 422, "reason_required")
	f.call(t, f.maker, extensionURL, secondExtension, 422, "invalid")
	f.call(t, f.maker, extensionURL, `{"revision":1}`, 422, "invalid")
	f.call(t, f.maker, extensionURL, `{"due_on":"2026-12-31"}`, 400, "")
	f.maker = auth.Principal{ID: "agent", Roles: []auth.Role{auth.RoleApplicant}}
	f.call(t, f.maker, extensionURL, firstExtension, 503, "")
	access := &extensionAccessStub{}
	f.service.SetExtensionAuthority(access)
	f.key = "agent-key"
	r := f.extend(t, firstExtension)
	access.denied = domain.ErrNotFound
	f.call(t, f.maker, extensionURL, firstExtension, 404, "")
	access.denied = nil
	f.key = ""
	correction := fmt.Sprintf(`{"request_reference":%q,"revision":3,"sequence":1,"reason":"Updated"}`, r.Reference)
	f.call(t, f.maker, extensionURL, strings.Replace(correction, r.Reference, "missing", 1), 404, "")
	f.call(t, f.maker, extensionURL, correction, 409, "invalid_state")
	f.call(t, f.other, RequestsPath+r.Reference+decisionPath, `{"revision":2,"decision":"send_back","reason":"Clarify"}`, 200, "")
	f.call(t, f.maker, extensionURL, firstExtension, 409, string(domain.ReasonExtensionAlreadyOpen))
	f.call(t, f.maker, extensionURL, strings.Replace(correction, "revision\":3", "revision\":2", 1), 409, "revision_conflict")
	result := f.call(t, f.maker, extensionURL, correction, 200, "")
	if r.VoucherNumber == "" || !strings.Contains(result, r.VoucherNumber) || !strings.Contains(result, "Updated") {
		t.Fatal(result)
	}
}

func TestCompetingPaymentExtensionsAndStaleApproval(t *testing.T) {
	t.Parallel()
	f := extensionSetup(t, 100)
	results := make(chan string, 2)
	for range 2 {
		go func() { results <- f.serve(t, f.maker, extensionURL, firstExtension).Body.String() }()
	}
	first, second := <-results, <-results
	if strings.Contains(first, string(domain.ReasonExtensionAlreadyOpen)) {
		first, second = second, first
	}
	var r Request
	if json.Unmarshal([]byte(first), &r) != nil || r.State != pendingReview || !strings.Contains(second, string(domain.ReasonExtensionAlreadyOpen)) {
		t.Fatalf("competing submissions: %s %s", first, second)
	}
	if _, err := f.service.store.Exec(t.Context(), `INSERT INTO liability_due_date(liability_id,due_on,statutory_due_on,cause,recorded_at)
        SELECT liability_id,due_on+1,statutory_due_on,'calendar',recorded_at FROM liability_due_date`); err != nil {
		t.Fatal(err)
	}
	path := RequestsPath + r.Reference
	f.call(t, f.other, path+decisionPath, approveTwo, 409, "revision_conflict")
	f.assertRequest(t, f.maker, path, pendingReview, 2, "0.00")
	f.assertCounts(t, 0, 1)

	// A posted credit may also settle the balance while the extension waits.
	payload := acctest.New(t).OfficerRequest("LIAB-1", 100)
	lines := payload["lines"].([]acctest.Payload)
	lines[0]["side"], lines[1]["side"] = creditSide, debitSide
	draft := f.call(t, f.maker, "/api/v1/taxpayer-accounts/ACC-1/adjustments", adjustmentJSON(t, payload), 200, "")
	var adjustment Request
	if err := json.Unmarshal([]byte(draft), &adjustment); err != nil {
		t.Fatal(err)
	}
	journalPath := RequestsPath + adjustment.Reference
	f.call(t, f.maker, journalPath+submitPath, revOne, 200, "")
	f.call(t, f.other, journalPath+decisionPath, approveTwo, 200, "")
	f.call(t, f.other, path+decisionPath, approveTwo, 409, string(domain.ReasonLiabilitySettled))
	f.call(t, f.maker, extensionURL, firstExtension, 409, string(domain.ReasonLiabilitySettled))
	f.assertCounts(t, 1, 2)
}
