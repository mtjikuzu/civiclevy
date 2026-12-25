package registration

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func filingReceiptNoticeEvent(t *testing.T, taxpayer string, mutate func(map[string]any)) delivery.Event {
	t.Helper()
	payload := map[string]any{
		"schema_id":              "FilingReceipt",
		"schema_version":         1,
		"notice_number":          "notice-000001",
		"taxpayer_reference":     taxpayer,
		"registration_reference": "typereg-notice",
		"obligation":             "obligation-000001",
		"return_type":            "vat_monthly",
		"period_start":           "2026-12-01",
		"period_end":             "2027-01-01",
		"receipt_reference":      "receipt-000001",
		"return":                 "return-000001",
		"version":                1,
		"kind":                   "electronic",
		"digest":                 strings.Repeat("a", 64),
		"filed_at":               "2027-01-05T09:00:00Z",
		"filed_on":               "2027-01-05",
	}
	if mutate != nil {
		mutate(payload)
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal notice payload: %v", err)
	}
	return delivery.Event{
		SpecVersion: "1.0",
		ID:          "filing-receipt:return-000001:v1",
		Source:      filingNoticeSource,
		Type:        filingNoticeTypePrefix + "filing_receipt",
		Subject:     "typereg-notice",
		Time:        time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC),
		Action:      "filing_receipt",
		Data:        raw,
	}
}

func TestNoticeReceiverRendersFilingReceiptOnceWithMaskedContact(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveIndividual(t, s)
	event := filingReceiptNoticeEvent(t, app.TaxpayerRef, func(payload map[string]any) {
		// A Filing event never carries contact details; even spoofed fields
		// must not override the registry profile.
		payload["email"] = "attacker@example.test"
		payload["phone"] = "+99999999"
	})
	receiver := NewNoticeReceiver(s.store, s.clock, s.pack)
	for range 2 {
		if err := receiver.SendEvent(t.Context(), NoticeDestination, event); err != nil {
			t.Fatalf("SendEvent: %v", err)
		}
	}
	var count int
	if err := s.store.QueryRow(t.Context(),
		`SELECT count(*) FROM owner_notice WHERE event_id = $1 AND family = $2`,
		event.ID, "filing_receipt").Scan(&count); err != nil {
		t.Fatalf("count filing notices: %v", err)
	}
	if count != 1 {
		t.Fatalf("filing receipt notices = %d, want 1 after redelivery", count)
	}
	var channel, recipient, body, state, noticeNumber string
	var version int
	if err := s.store.QueryRow(t.Context(),
		`SELECT COALESCE(channel,''), COALESCE(recipient,''), COALESCE(body,''), state,
		        COALESCE(notice_number,''), COALESCE(template_version, 0)
		 FROM owner_notice WHERE event_id = $1 AND family = $2`,
		event.ID, "filing_receipt").
		Scan(&channel, &recipient, &body, &state, &noticeNumber, &version); err != nil {
		t.Fatalf("read filing notice: %v", err)
	}
	if channel != "email" || recipient != "ada@example.test" || state != "pending" ||
		noticeNumber != "notice-000001" || version != 1 {
		t.Fatalf("filing notice = %s/%s state=%s number=%s version=%d",
			channel, recipient, state, noticeNumber, version)
	}
	for _, want := range []string{
		"receipt-000001", "2026-12-01", "2027-01-01", "notice-000001", "****st", "****78",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("notice body %q does not contain %q", body, want)
		}
	}
	for _, forbidden := range []string{"ada@example.test", "+12345678", "attacker@example.test"} {
		if strings.Contains(body, forbidden) {
			t.Errorf("notice body %q exposes contact detail %q", body, forbidden)
		}
	}
}

func TestNoticeReceiverRefusesMalformedFilingNoticeAndChangesNothing(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveIndividual(t, s)
	receiver := NewNoticeReceiver(s.store, s.clock, s.pack)
	valid := filingReceiptNoticeEvent(t, app.TaxpayerRef, nil)
	before := scalarInt(t, s.store, `SELECT count(*) FROM owner_notice`)
	cases := []struct {
		name   string
		event  delivery.Event
		target error
	}{
		{"unknown version", filingReceiptNoticeEvent(t, app.TaxpayerRef, func(p map[string]any) {
			p["schema_version"] = 2
		}), domain.ErrUnknownVersion},
		{"missing schema id", filingReceiptNoticeEvent(t, app.TaxpayerRef, func(p map[string]any) {
			delete(p, "schema_id")
		}), domain.ErrMalformedPayload},
		{"bad schema version type", filingReceiptNoticeEvent(t, app.TaxpayerRef, func(p map[string]any) {
			p["schema_version"] = "1"
		}), domain.ErrMalformedPayload},
		{"missing receipt", filingReceiptNoticeEvent(t, app.TaxpayerRef, func(p map[string]any) {
			delete(p, "receipt_reference")
		}), domain.ErrMalformedPayload},
		{"missing notice number", filingReceiptNoticeEvent(t, app.TaxpayerRef, func(p map[string]any) {
			delete(p, "notice_number")
		}), domain.ErrMalformedPayload},
		{"unknown taxpayer", filingReceiptNoticeEvent(t, "taxpayer-missing", nil), nil},
		{"null payload", func() delivery.Event {
			event := valid
			event.Data = []byte("null")
			return event
		}(), domain.ErrMalformedPayload},
		{"broken json", func() delivery.Event {
			event := valid
			event.Data = []byte("{")
			return event
		}(), domain.ErrMalformedPayload},
		{"wrong family", func() delivery.Event {
			event := valid
			event.Action = "unknown_family"
			event.Type = filingNoticeTypePrefix + event.Action
			return event
		}(), nil},
		{"wrong source", func() delivery.Event {
			event := valid
			event.Source = "urn:civiclevy:registry"
			return event
		}(), nil},
	}
	for _, tc := range cases {
		err := receiver.SendEvent(t.Context(), NoticeDestination, tc.event)
		if err == nil || (tc.target != nil && !errors.Is(err, tc.target)) {
			t.Errorf("%s: err = %v, want %v", tc.name, err, tc.target)
		}
		if got := scalarInt(t, s.store, `SELECT count(*) FROM owner_notice`); got != before {
			t.Errorf("%s changed owner_notice rows: before=%d after=%d", tc.name, before, got)
		}
	}
}
