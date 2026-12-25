package registration

import (
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/delivery"
)

func f6fDeemedNoticeEvent(t *testing.T, taxpayer string, mutate func(map[string]any)) delivery.Event {
	t.Helper()
	event := filingAssessmentNoticeEvent(t, taxpayer, func(payload map[string]any) {
		delete(payload, "declared_tax_due")
		payload["schema_id"] = "FilingDeemedAssessmentNotice"
		payload["notice_number"] = "notice-000003"
		payload["assessed_tax_due"] = "50000.00"
		payload["due_date"] = "2027-02-20"
		if mutate != nil {
			mutate(payload)
		}
	})
	event.ID = "filing-deemed-assessment-notice:return-000001:v1"
	event.Action = "filing_deemed_assessment_notice"
	event.Type = filingNoticeTypePrefix + event.Action
	event.Time = time.Date(2027, 1, 5, 9, 0, 10, 0, time.UTC)
	return event
}

func TestNoticeReceiverRendersDeemedAssessmentNoticeOnceWithMaskedContact(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveIndividual(t, s)
	event := f6fDeemedNoticeEvent(t, app.TaxpayerRef, func(payload map[string]any) {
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
		event.ID, "filing_deemed_assessment_notice").Scan(&count); err != nil {
		t.Fatalf("count deemed notices: %v", err)
	}
	if count != 1 {
		t.Fatalf("deemed assessment notices = %d, want 1 after redelivery", count)
	}
	var channel, recipient, body, state, noticeNumber string
	var version int
	if err := s.store.QueryRow(t.Context(),
		`SELECT COALESCE(channel,''), COALESCE(recipient,''), COALESCE(body,''), state,
		        COALESCE(notice_number,''), COALESCE(template_version, 0)
		 FROM owner_notice WHERE event_id = $1 AND family = $2`,
		event.ID, "filing_deemed_assessment_notice").
		Scan(&channel, &recipient, &body, &state, &noticeNumber, &version); err != nil {
		t.Fatalf("read deemed notice: %v", err)
	}
	if channel != "email" || recipient != "ada@example.test" || state != "pending" ||
		noticeNumber != "notice-000003" || version != 1 {
		t.Fatalf("deemed notice = %s/%s state=%s number=%s version=%d",
			channel, recipient, state, noticeNumber, version)
	}
	for _, want := range []string{
		"notice-000003", "2026-12-01", "2027-01-01", "version 1",
		"assessed tax due 50000.00 example", "due 2027-02-20",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("deemed notice body %q does not contain %q", body, want)
		}
	}
	if strings.Contains(body, "attacker@example.test") || strings.Contains(body, "+99999999") {
		t.Fatalf("deemed notice used payload contact details: %q", body)
	}
}

func TestNoticeReceiverRefusesMalformedDeemedAssessmentNotice(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveIndividual(t, s)
	receiver := NewNoticeReceiver(s.store, s.clock, s.pack)
	before := scalarInt(t, s.store, `SELECT count(*) FROM owner_notice`)
	event := f6fDeemedNoticeEvent(t, app.TaxpayerRef, func(payload map[string]any) {
		delete(payload, "assessed_tax_due")
	})
	if err := receiver.SendEvent(t.Context(), NoticeDestination, event); err == nil ||
		!strings.Contains(err.Error(), "assessed_tax_due") {
		t.Fatalf("malformed deemed notice error = %v, want missing assessed_tax_due", err)
	}
	if after := scalarInt(t, s.store, `SELECT count(*) FROM owner_notice`); after != before {
		t.Fatalf("malformed deemed notice changed owner_notice: before=%d after=%d", before, after)
	}
}
