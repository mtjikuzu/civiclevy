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

func filingAssessmentNoticeEvent(t *testing.T, taxpayer string, mutate func(map[string]any)) delivery.Event {
	t.Helper()
	payload := map[string]any{
		"schema_id":              "FilingAssessmentNotice",
		"schema_version":         1,
		"notice_number":          "notice-000002",
		"taxpayer_reference":     taxpayer,
		"registration_reference": "typereg-notice",
		"obligation":             "obligation-000001",
		"return_type":            "vat_monthly",
		"period_start":           "2026-12-01",
		"period_end":             "2027-01-01",
		"return":                 "return-000001",
		"version":                1,
		"declared_tax_due":       "42500.00",
		"assessed_tax_due":       "42500.00",
		"currency":               "example",
		"due_date":               "2027-02-20",
	}
	if mutate != nil {
		mutate(payload)
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal assessment notice payload: %v", err)
	}
	return delivery.Event{
		SpecVersion: "1.0",
		ID:          "filing-assessment-notice:return-000001:v1",
		Source:      filingNoticeSource,
		Type:        filingNoticeTypePrefix + "filing_assessment_notice",
		Subject:     "typereg-notice",
		Time:        time.Date(2027, 1, 5, 9, 0, 5, 0, time.UTC),
		Action:      "filing_assessment_notice",
		Data:        raw,
	}
}

func TestNoticeReceiverRendersAssessmentNoticeOnceWithMaskedContact(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveIndividual(t, s)
	event := filingAssessmentNoticeEvent(t, app.TaxpayerRef, func(payload map[string]any) {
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
		event.ID, "filing_assessment_notice").Scan(&count); err != nil {
		t.Fatalf("count assessment notices: %v", err)
	}
	if count != 1 {
		t.Fatalf("assessment notices = %d, want 1 after redelivery", count)
	}
	var channel, recipient, body, state, noticeNumber string
	var version int
	if err := s.store.QueryRow(t.Context(),
		`SELECT COALESCE(channel,''), COALESCE(recipient,''), COALESCE(body,''), state,
		        COALESCE(notice_number,''), COALESCE(template_version, 0)
		 FROM owner_notice WHERE event_id = $1 AND family = $2`,
		event.ID, "filing_assessment_notice").
		Scan(&channel, &recipient, &body, &state, &noticeNumber, &version); err != nil {
		t.Fatalf("read assessment notice: %v", err)
	}
	if channel != "email" || recipient != "ada@example.test" || state != "pending" ||
		noticeNumber != "notice-000002" || version != 1 {
		t.Fatalf("assessment notice = %s/%s state=%s number=%s version=%d",
			channel, recipient, state, noticeNumber, version)
	}
	for _, want := range []string{
		"notice-000002", "2026-12-01", "2027-01-01", "version 1",
		"42500.00", "2027-02-20", "****st", "****78",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("assessment notice body %q does not contain %q", body, want)
		}
	}
	for _, forbidden := range []string{"ada@example.test", "+12345678", "attacker@example.test"} {
		if strings.Contains(body, forbidden) {
			t.Errorf("assessment notice body %q exposes contact detail %q", body, forbidden)
		}
	}
}

func TestNoticeReceiverRefusesMalformedAssessmentNoticeAndChangesNothing(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveIndividual(t, s)
	receiver := NewNoticeReceiver(s.store, s.clock, s.pack)
	valid := filingAssessmentNoticeEvent(t, app.TaxpayerRef, nil)
	before := scalarInt(t, s.store, `SELECT count(*) FROM owner_notice`)
	cases := []struct {
		name   string
		event  delivery.Event
		target error
	}{
		{"unknown version", filingAssessmentNoticeEvent(t, app.TaxpayerRef, func(p map[string]any) {
			p["schema_version"] = 2
		}), domain.ErrUnknownVersion},
		{"missing declared tax due", filingAssessmentNoticeEvent(t, app.TaxpayerRef, func(p map[string]any) {
			delete(p, "declared_tax_due")
		}), domain.ErrMalformedPayload},
		{"missing assessed tax due", filingAssessmentNoticeEvent(t, app.TaxpayerRef, func(p map[string]any) {
			delete(p, "assessed_tax_due")
		}), domain.ErrMalformedPayload},
		{"missing due date", filingAssessmentNoticeEvent(t, app.TaxpayerRef, func(p map[string]any) {
			delete(p, "due_date")
		}), domain.ErrMalformedPayload},
		{"missing version", filingAssessmentNoticeEvent(t, app.TaxpayerRef, func(p map[string]any) {
			delete(p, "version")
		}), domain.ErrMalformedPayload},
		{"missing notice number", filingAssessmentNoticeEvent(t, app.TaxpayerRef, func(p map[string]any) {
			delete(p, "notice_number")
		}), domain.ErrMalformedPayload},
		{"missing taxpayer reference", filingAssessmentNoticeEvent(t, app.TaxpayerRef, func(p map[string]any) {
			delete(p, "taxpayer_reference")
		}), domain.ErrMalformedPayload},
		{"unknown family", func() delivery.Event {
			event := valid
			event.Action = "filing_unknown_notice"
			event.Type = filingNoticeTypePrefix + event.Action
			return event
		}(), nil},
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

func filingCorrectionAppendixEvent(t *testing.T, taxpayer string,
	mutate func(map[string]any),
) delivery.Event {
	t.Helper()
	payload := map[string]any{
		"schema_id":                "FilingCorrectionAppendix",
		"schema_version":           1,
		"notice_number":            "notice-000003",
		"assessment_notice_number": "notice-000002",
		"taxpayer_reference":       taxpayer,
		"registration_reference":   "typereg-notice",
		"obligation":               "obligation-000001",
		"return_type":              "vat_monthly",
		"period_start":             "2026-12-01",
		"period_end":               "2027-01-01",
		"return":                   "return-000001",
		"version":                  2,
		"corrections":              "/fields/box_05_net_tax_due: original 5000.00, corrected 6000.00, difference -1000.00",
	}
	if mutate != nil {
		mutate(payload)
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal correction appendix payload: %v", err)
	}
	return delivery.Event{
		SpecVersion: "1.0",
		ID:          "filing-correction-appendix:return-000001:v2",
		Source:      filingNoticeSource,
		Type:        filingNoticeTypePrefix + "filing_correction_appendix",
		Subject:     "typereg-notice",
		Time:        time.Date(2027, 1, 5, 9, 0, 5, 0, time.UTC),
		Action:      "filing_correction_appendix",
		Data:        raw,
	}
}

func TestNoticeReceiverRendersFilingCorrectionAppendixAndRefusesMissingFields(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveIndividual(t, s)
	receiver := NewNoticeReceiver(s.store, s.clock, s.pack)
	assertFilingCorrectionAppendixRejectsMissingFields(t, s, receiver, app.TaxpayerRef)
	assertFilingCorrectionAppendixRenderedOnce(t, s, receiver, app.TaxpayerRef)
}

func assertFilingCorrectionAppendixRejectsMissingFields(t *testing.T, s *testServer,
	receiver *NoticeReceiver, taxpayer string,
) {
	t.Helper()
	before := scalarInt(t, s.store, `SELECT count(*) FROM owner_notice`)
	for _, field := range []string{"assessment_notice_number", "corrections", "version"} {
		event := filingCorrectionAppendixEvent(t, taxpayer, func(p map[string]any) {
			delete(p, field)
		})
		err := receiver.SendEvent(t.Context(), NoticeDestination, event)
		if !errors.Is(err, domain.ErrMalformedPayload) {
			t.Errorf("missing %s: err = %v, want malformed payload", field, err)
		}
		if got := scalarInt(t, s.store, `SELECT count(*) FROM owner_notice`); got != before {
			t.Errorf("missing %s changed owner_notice rows: before=%d after=%d", field, before, got)
		}
	}
}

func assertFilingCorrectionAppendixRenderedOnce(t *testing.T, s *testServer,
	receiver *NoticeReceiver, taxpayer string,
) {
	t.Helper()
	event := filingCorrectionAppendixEvent(t, taxpayer, nil)
	for range 2 {
		if err := receiver.SendEvent(t.Context(), NoticeDestination, event); err != nil {
			t.Fatalf("SendEvent: %v", err)
		}
	}
	var count int
	if err := s.store.QueryRow(t.Context(),
		`SELECT count(*) FROM owner_notice WHERE event_id = $1 AND family = $2`,
		event.ID, "filing_correction_appendix").Scan(&count); err != nil {
		t.Fatalf("count correction appendix notices: %v", err)
	}
	if count != 1 {
		t.Fatalf("correction appendix notices = %d, want 1 after redelivery", count)
	}
	var channel, recipient, body, noticeNumber string
	if err := s.store.QueryRow(t.Context(),
		`SELECT channel, recipient, body, notice_number FROM owner_notice
		 WHERE event_id = $1 AND family = 'filing_correction_appendix'`, event.ID).
		Scan(&channel, &recipient, &body, &noticeNumber); err != nil {
		t.Fatalf("read correction appendix notice: %v", err)
	}
	if channel != "email" || recipient != "ada@example.test" || noticeNumber != "notice-000003" {
		t.Fatalf("correction appendix notice = %s/%s number=%s",
			channel, recipient, noticeNumber)
	}
	assertFilingCorrectionAppendixBody(t, body)
}

func assertFilingCorrectionAppendixBody(t *testing.T, body string) {
	t.Helper()
	for _, want := range []string{
		"notice-000002", "notice-000003", "/fields/box_05_net_tax_due",
		"original 5000.00", "corrected 6000.00", "difference -1000.00", "****st", "****78",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("correction appendix body %q does not contain %q", body, want)
		}
	}
	for _, forbidden := range []string{"ada@example.test", "+12345678"} {
		if strings.Contains(body, forbidden) {
			t.Errorf("correction appendix body %q exposes contact detail %q", body, forbidden)
		}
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

func filingReminderNoticeEvent(t *testing.T, taxpayer string, mutate func(map[string]any)) delivery.Event {
	t.Helper()
	payload := map[string]any{
		"schema_id":              "FilingReminder",
		"schema_version":         1,
		"notice_number":          "notice-000002",
		"taxpayer_reference":     taxpayer,
		"registration_reference": "typereg-notice",
		"obligation":             "obligation-000001",
		"return_type":            "vat_monthly",
		"period_start":           "2026-12-01",
		"period_end":             "2027-01-01",
		"due_date":               "2027-01-20",
		"offset_days":            -7,
		"step":                   "before_7",
	}
	if mutate != nil {
		mutate(payload)
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal reminder payload: %v", err)
	}
	return delivery.Event{
		SpecVersion: "1.0",
		ID:          "filing-reminder:obligation-000001:before_7",
		Source:      filingNoticeSource,
		Type:        filingNoticeTypePrefix + "filing_reminder",
		Subject:     "typereg-notice",
		Time:        time.Date(2027, 1, 13, 2, 0, 0, 0, time.UTC),
		Action:      "filing_reminder",
		Data:        raw,
	}
}

func TestNoticeReceiverRendersFilingReminderAndRefusesMissingFields(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveIndividual(t, s)
	receiver := NewNoticeReceiver(s.store, s.clock, s.pack)
	assertFilingReminderRejectsMissingFields(t, s, receiver, app.TaxpayerRef)
	assertFilingReminderRenderedOnce(t, s, receiver, app.TaxpayerRef)
}

func assertFilingReminderRejectsMissingFields(t *testing.T, s *testServer,
	receiver *NoticeReceiver, taxpayer string,
) {
	t.Helper()
	before := scalarInt(t, s.store, `SELECT count(*) FROM owner_notice`)
	for _, field := range []string{"due_date", "offset_days", "step"} {
		event := filingReminderNoticeEvent(t, taxpayer, func(p map[string]any) {
			delete(p, field)
		})
		err := receiver.SendEvent(t.Context(), NoticeDestination, event)
		if !errors.Is(err, domain.ErrMalformedPayload) {
			t.Errorf("missing %s: err = %v, want malformed payload", field, err)
		}
		if got := scalarInt(t, s.store, `SELECT count(*) FROM owner_notice`); got != before {
			t.Errorf("missing %s changed owner_notice rows: before=%d after=%d", field, before, got)
		}
	}
}

func assertFilingReminderRenderedOnce(t *testing.T, s *testServer,
	receiver *NoticeReceiver, taxpayer string,
) {
	t.Helper()
	event := filingReminderNoticeEvent(t, taxpayer, nil)
	for range 2 {
		if err := receiver.SendEvent(t.Context(), NoticeDestination, event); err != nil {
			t.Fatalf("SendEvent: %v", err)
		}
	}
	var count int
	if err := s.store.QueryRow(t.Context(),
		`SELECT count(*) FROM owner_notice WHERE event_id = $1 AND family = $2`,
		event.ID, "filing_reminder").Scan(&count); err != nil {
		t.Fatalf("count reminder notices: %v", err)
	}
	if count != 1 {
		t.Fatalf("filing reminder notices = %d, want 1 after redelivery", count)
	}
	var channel, recipient, body, noticeNumber string
	if err := s.store.QueryRow(t.Context(),
		`SELECT channel, recipient, body, notice_number FROM owner_notice
		 WHERE event_id = $1 AND family = 'filing_reminder'`, event.ID).
		Scan(&channel, &recipient, &body, &noticeNumber); err != nil {
		t.Fatalf("read reminder notice: %v", err)
	}
	if channel != "email" || recipient != "ada@example.test" || noticeNumber != "notice-000002" {
		t.Fatalf("reminder notice = %s/%s number=%s", channel, recipient, noticeNumber)
	}
	assertReminderNoticeBody(t, body)
}

func assertReminderNoticeBody(t *testing.T, body string) {
	t.Helper()
	for _, want := range []string{"vat_monthly", "obligation-000001", "2026-12-01", "2027-01-01", "notice-000002"} {
		if !strings.Contains(body, want) {
			t.Errorf("reminder notice body %q does not contain %q", body, want)
		}
	}
	if strings.Contains(body, "ada@example.test") || strings.Contains(body, "+12345678") {
		t.Errorf("reminder notice body %q exposes contact detail", body)
	}
}

func filingRejectionNoticeEvent(t *testing.T, taxpayer string,
	mutate func(map[string]any),
) delivery.Event {
	t.Helper()
	payload := map[string]any{
		"schema_id":              "FilingRejectionNotice",
		"schema_version":         1,
		"notice_number":          "notice-000004",
		"taxpayer_reference":     taxpayer,
		"registration_reference": "typereg-notice",
		"obligation":             "obligation-000001",
		"return_type":            "vat_monthly",
		"period_start":           "2026-12-01",
		"period_end":             "2027-01-01",
		"return":                 "return-000001",
		"version":                2,
		"reason":                 "Input VAT unsupported",
	}
	if mutate != nil {
		mutate(payload)
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal rejection notice payload: %v", err)
	}
	return delivery.Event{
		SpecVersion: "1.0",
		ID:          "filing-rejection-notice:return-000001:v2",
		Source:      filingNoticeSource,
		Type:        filingNoticeTypePrefix + "filing_rejection_notice",
		Subject:     "typereg-notice",
		Time:        time.Date(2027, 1, 5, 9, 0, 5, 0, time.UTC),
		Action:      "filing_rejection_notice",
		Data:        raw,
	}
}

func TestNoticeReceiverRendersFilingRejectionNoticeOnceWithMaskedContact(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveIndividual(t, s)
	receiver := NewNoticeReceiver(s.store, s.clock, s.pack)
	assertRejectionNoticeRejectsMissingFields(t, s, receiver, app.TaxpayerRef)
	assertRejectionNoticeRenderedOnce(t, s, receiver, app.TaxpayerRef)
}

func assertRejectionNoticeRejectsMissingFields(t *testing.T, s *testServer,
	receiver *NoticeReceiver, taxpayer string,
) {
	t.Helper()
	before := scalarInt(t, s.store, `SELECT count(*) FROM owner_notice`)
	for _, field := range []string{"version", "reason"} {
		event := filingRejectionNoticeEvent(t, taxpayer, func(payload map[string]any) {
			delete(payload, field)
		})
		if err := receiver.SendEvent(t.Context(), NoticeDestination, event); err == nil {
			t.Errorf("missing %s rejection notice was accepted", field)
		}
		if got := scalarInt(t, s.store, `SELECT count(*) FROM owner_notice`); got != before {
			t.Errorf("missing %s changed owner_notice rows: before=%d after=%d",
				field, before, got)
		}
	}
}

func assertRejectionNoticeRenderedOnce(t *testing.T, s *testServer,
	receiver *NoticeReceiver, taxpayer string,
) {
	t.Helper()
	event := filingRejectionNoticeEvent(t, taxpayer, func(payload map[string]any) {
		payload["email"] = "attacker@example.test"
		payload["phone"] = "+99999999"
	})
	for range 2 {
		if err := receiver.SendEvent(t.Context(), NoticeDestination, event); err != nil {
			t.Fatalf("SendEvent: %v", err)
		}
	}
	var count int
	if err := s.store.QueryRow(t.Context(),
		`SELECT count(*) FROM owner_notice WHERE event_id = $1 AND family = $2`,
		event.ID, "filing_rejection_notice").Scan(&count); err != nil {
		t.Fatalf("count rejection notices: %v", err)
	}
	if count != 1 {
		t.Fatalf("rejection notices = %d, want 1 after redelivery", count)
	}
	var recipient, body string
	if err := s.store.QueryRow(t.Context(),
		`SELECT recipient, body FROM owner_notice
		 WHERE event_id = $1 AND family = 'filing_rejection_notice'`, event.ID).
		Scan(&recipient, &body); err != nil {
		t.Fatalf("read rejection notice: %v", err)
	}
	if recipient != "ada@example.test" {
		t.Fatalf("rejection notice recipient = %q", recipient)
	}
	for _, want := range []string{
		"notice-000004", "2026-12-01", "2027-01-01", "version 2",
		"Input VAT unsupported",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("rejection notice body %q does not contain %q", body, want)
		}
	}
	for _, forbidden := range []string{"ada@example.test", "+12345678", "attacker@example.test"} {
		if strings.Contains(body, forbidden) {
			t.Errorf("rejection notice body %q exposes contact detail %q", body, forbidden)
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
