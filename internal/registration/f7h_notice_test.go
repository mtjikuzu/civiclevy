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

func filingMissingReturnNoticeEvent(t *testing.T, taxpayer string,
	mutate func(map[string]any),
) delivery.Event {
	t.Helper()
	payload := map[string]any{
		"schema_id":              "FilingMissingReturnNotice",
		"schema_version":         1,
		"notice_number":          "notice-000005",
		"taxpayer_reference":     taxpayer,
		"registration_reference": "typereg-notice",
		"obligation":             "obligation-000001",
		"return_type":            "vat_monthly",
		"period_start":           "2026-12-01",
		"period_end":             "2027-01-01",
		"document":               "paper-000001",
		"receipt_reference":      "receipt-000001",
		"stamp_date":             "2027-01-19",
		"office":                 "A",
	}
	if mutate != nil {
		mutate(payload)
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal missing return notice payload: %v", err)
	}
	return delivery.Event{
		SpecVersion: "1.0",
		ID:          "filing-missing-return-notice:paper-000001:r3",
		Source:      filingNoticeSource,
		Type:        filingNoticeTypePrefix + "filing_missing_return_notice",
		Subject:     "typereg-notice",
		Time:        time.Date(2027, 1, 20, 9, 0, 0, 0, time.UTC),
		Action:      "filing_missing_return_notice",
		Data:        raw,
	}
}

func TestNoticeReceiverRendersMissingReturnNoticeOnceWithMaskedContact(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveIndividual(t, s)
	event := filingMissingReturnNoticeEvent(t, app.TaxpayerRef, func(payload map[string]any) {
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
		event.ID, "filing_missing_return_notice").Scan(&count); err != nil {
		t.Fatalf("count missing return notices: %v", err)
	}
	if count != 1 {
		t.Fatalf("missing return notices = %d, want 1 after redelivery", count)
	}
	var channel, recipient, body, state, noticeNumber string
	var version int
	if err := s.store.QueryRow(t.Context(),
		`SELECT COALESCE(channel,''), COALESCE(recipient,''), COALESCE(body,''), state,
		        COALESCE(notice_number,''), COALESCE(template_version, 0)
		 FROM owner_notice WHERE event_id = $1 AND family = $2`,
		event.ID, "filing_missing_return_notice").
		Scan(&channel, &recipient, &body, &state, &noticeNumber, &version); err != nil {
		t.Fatalf("read missing return notice: %v", err)
	}
	if channel != "email" || recipient != "ada@example.test" || state != "pending" ||
		noticeNumber != "notice-000005" || version != 1 {
		t.Fatalf("missing return notice = %s/%s state=%s number=%s version=%d",
			channel, recipient, state, noticeNumber, version)
	}
	for _, want := range []string{
		"notice-000005", "vat_monthly", "2026-12-01", "2027-01-01",
		"receipt-000001", "Present the return again at the counter",
		"****st", "****78",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing return notice body %q does not contain %q", body, want)
		}
	}
	for _, forbidden := range []string{"ada@example.test", "+12345678", "attacker@example.test"} {
		if strings.Contains(body, forbidden) {
			t.Errorf("missing return notice body %q exposes contact detail %q", body, forbidden)
		}
	}
}

func TestNoticeReceiverRefusesMissingReturnNoticeWithoutReceiptReference(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveIndividual(t, s)
	receiver := NewNoticeReceiver(s.store, s.clock, s.pack)
	event := filingMissingReturnNoticeEvent(t, app.TaxpayerRef, func(payload map[string]any) {
		delete(payload, "receipt_reference")
	})
	before := scalarInt(t, s.store, `SELECT count(*) FROM owner_notice`)
	err := receiver.SendEvent(t.Context(), NoticeDestination, event)
	if !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("err = %v, want ErrMalformedPayload", err)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM owner_notice`); got != before {
		t.Fatalf("refusal changed owner_notice rows: before=%d after=%d", before, got)
	}
}
