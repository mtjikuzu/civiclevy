package wiring

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/disputecontract"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/server"
	simaudit "github.com/mtjikuzu/civiclevy/internal/simulated/audit"
)

func TestDisputeInstructionsFromAudit(t *testing.T) {
	t.Parallel()
	base, registry, filing, ledger := openAccountingModuleStores(t)
	st, err := simaudit.OpenStore(t.Context(), base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	instant := time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC)
	c := clock.NewFixedClock(instant)
	pack, err := countrypack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	env := fullEnvironment(t)
	env[AccountingModeEnv] = string(AccountingModeReal)
	env[simaudit.ModeEnv] = simaudit.ModeSimulated
	svc, err := BuildContext(t.Context(), registry, pack, c, func(key string) string { return env[key] }, slog.New(slog.DiscardHandler),
		WithFilingStore(filing), WithAccountingStore(ledger), WithAuditStore(st))
	if err != nil {
		t.Fatal(err)
	}
	h := server.New(c, registry, nil, auth.NewSyntheticResolver(DemoPrincipals()), Routes(pack, svc)...)
	const place = `{"message":"dispute_hold_placed","hold_reference":"D-14","liability_reference":"LIAB-1","amount":"35000","effective_at":"2027-01-05T09:00:00Z"}`
	sendAuditChange(t, h, svc.Dispatcher, place)
	if n := countRows(t, ledger, `SELECT count(*) FROM accounting.outbox o JOIN instruction_refusal r ON r.reference=o.subject
 WHERE event_type='io.civiclevy.accounting.instruction_refused' AND r.source='urn:civiclevy:audit'
 AND r.reason='liability_unknown' AND o.data->>'reason'=r.reason AND r.message='dispute_hold_placed' AND r.reference='D-14'`); n != 1 {
		t.Fatalf("unknown liability refusals = %d", n)
	}
	seedAccountingWiringHandoff(t, registry, filing, instant)
	appendAccountingHandoffEvent(t, filing, "assessment", 1, instant)
	assertAccountingDispatch(t, svc.Dispatcher, 1, 0)
	assertAccountingDispatch(t, svc.Dispatcher, 1, 0)
	sendAuditChange(t, h, svc.Dispatcher, place)
	sendAuditChange(t, h, svc.Dispatcher, place)
	if n := countRows(t, ledger, `SELECT count(*) FROM accounting.hold WHERE kind='dispute' AND amount_minor=3500000
 AND state='active' AND stops_interest AND stops_penalty AND stops_collection AND revision=1`); n != 1 {
		t.Fatalf("active dispute holds = %d", n)
	}
	lift := strings.Replace(strings.Replace(place, disputecontract.Placed, disputecontract.Lifted, 1), "09:00", "10:00", 1)
	sendAuditChange(t, h, svc.Dispatcher, strings.Replace(lift, "35000", "40000", 1))
	sendAuditChange(t, h, svc.Dispatcher, lift)
	sendAuditChange(t, h, svc.Dispatcher, lift)
	sendAuditChange(t, h, svc.Dispatcher, place)
	if n := countRows(t, ledger, `SELECT count(*) FROM accounting.hold WHERE state='lifted' AND revision=2
 AND effective_to='2027-01-05T10:00:00Z'`); n != 1 {
		t.Fatalf("lifted disputes = %d", n)
	}
	assertAccountingOutboxRows(t, ledger, "instruction_refused", 2)
}

func sendAuditChange(t *testing.T, h http.Handler, d *delivery.Dispatcher, body string) {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, simaudit.Path, strings.NewReader(body))
	req.Header.Set("X-Synthetic-Principal", "service")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var event struct {
		ID string `json:"event_id"`
	}
	if rec.Code != http.StatusCreated || json.Unmarshal(rec.Body.Bytes(), &event) != nil {
		t.Fatalf("Audit intake = %d %s", rec.Code, rec.Body)
	}
	if result, err := d.DispatchDue(t.Context()); err != nil || result.Failed != 0 || result.DeadLettered != 0 {
		t.Fatalf("dispatch = %+v, %v", result, err)
	}
	assertAccountingDelivery(t, d, event.ID, delivery.StateAcknowledged, 1, "")
}

func TestAuditRejectsInvalidEnvelopes(t *testing.T) {
	t.Parallel()
	decode := auditOutboxSource(nil).Decode
	if _, err := decode([]byte("{")); err == nil {
		t.Fatal("accepted malformed envelope")
	}
	for raw, want := range map[string]error{
		`{"source":"other"}`: accounting.ErrSourceNotAuthorised,
		`{"source":"urn:civiclevy:audit","type":"io.civiclevy.audit.unknown"}`: domain.ErrMalformedPayload,
	} {
		if e, err := decode([]byte(raw)); err != nil || !errors.Is(e.PayloadError, want) {
			t.Fatalf("%s: %v, %v", raw, e.PayloadError, err)
		}
	}
}
