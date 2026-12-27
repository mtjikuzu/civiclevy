package registration

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	chargeNoticeSource = "urn:civiclevy:accounting"
	chargePostedType   = "io.civiclevy.accounting.charge_posted"
)

func TestChargeNoticeRequiresOwnerAndValidAmounts(t *testing.T) {
	t.Parallel()
	event := delivery.Event{Source: chargeNoticeSource, Type: chargePostedType, ID: "charge-1", Subject: "LIAB-1", Time: time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC)}
	receiver := &NoticeReceiver{pack: &countrypack.Pack{FractionalDigits: 2}}
	send := func(body string) error {
		event.Data = json.RawMessage(body)
		return receiver.ReceiveChargeNotice(t.Context(), NoticeDestination, event)
	}
	const start = `{"schema_id":"ChargePosted","schema_version":1,"liability_reference":"LIAB-1"`
	if err := send(start + `,"component":"INTRES"}`); err != nil {
		t.Fatal(err)
	}
	const owned = start + `,"taxpayer_reference":"TP-1","covers_from":"2026-01-01","covers_to":"2026-01-03"`
	for _, body := range []string{
		"{}", start + `,"penalty_kind":"underpayment"}`, `{"schema_id":"ChargePosted","schema_version":1,"taxpayer_reference":"TP-1"}`,
		owned + `,"component":"LFPEN","amount":"20.00"}`,
		owned + `,"component":"INTRES","amount":"1.00"}`,
		owned + `,"component":"INTRES","amount":"invalid","interest_due":"3.00"}`,
	} {
		if err := send(body); !errors.Is(err, domain.ErrMalformedPayload) {
			t.Errorf("accepted %s: %v", body, err)
		}
	}
}

func TestPenaltyNoticeRedeliveryPreservesOneOwnerNotice(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	owner := approveIndividual(t, s)
	receiver := NewNoticeReceiver(s.store, s.clock, s.pack)
	for _, tc := range []struct {
		kind, component, amount, family string
	}{
		{"late_registration", "LRPEN", "500.00", countrypack.NoticePenalty},
		{"late_filing", "LFPEN", "100.00", countrypack.NoticePenalty},
		{"late_filing", "LFPEN", "-100.00", countrypack.NoticePenaltyCorrection},
	} {
		data, err := json.Marshal(map[string]any{
			"schema_id": "ChargePosted", "schema_version": 1, "penalty_kind": tc.kind,
			"taxpayer_reference": owner.TaxpayerRef, "liability_reference": "LIAB-7", "component": tc.component,
			"amount": tc.amount, "covers_from": "2026-01-03", "covers_to": "2026-01-03", "capped": true,
		})
		if err != nil {
			t.Fatal(err)
		}
		event := delivery.Event{Source: chargeNoticeSource, Type: chargePostedType,
			ID: tc.family + "-" + tc.kind, Subject: "LIAB-7", Time: s.clock.Now(), Data: data}
		for range 2 {
			if err := receiver.ReceiveChargeNotice(t.Context(), NoticeDestination, event); err != nil {
				t.Fatal(err)
			}
		}
		var count int
		err = s.store.QueryRow(t.Context(), `SELECT count(*) FROM owner_notice WHERE event_id=$1 AND family=$2`, event.ID, tc.family).Scan(&count)
		if err != nil || count != 1 {
			t.Fatalf("%s notices = %d, %v", event.ID, count, err)
		}
	}
}

func TestInterestNoticeUsesCoveredDaysAndPackCadence(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	owner := approveIndividual(t, s)
	s.pack.Accounting.Interest.Cadence = countrypack.FrequencyMonthly
	receiver := NewNoticeReceiver(s.store, s.clock, s.pack)
	const liability = "LIAB-9"
	data := chargeNotice{
		PayloadSchema: domain.VersionOne("ChargePosted"), Taxpayer: owner.TaxpayerRef,
		Liability: liability, Component: "INTRES", Amount: "0.50", InterestDue: "5.00",
		From: "2026-01-01", To: "2026-01-30",
	}
	send := func() {
		t.Helper()
		raw, err := json.Marshal(data)
		if err != nil {
			t.Fatal(err)
		}
		event := delivery.Event{Source: chargeNoticeSource, Type: chargePostedType,
			ID: "interest-" + data.To, Subject: liability, Time: s.clock.Now(), Data: raw}
		if err := receiver.ReceiveChargeNotice(t.Context(), NoticeDestination, event); err != nil {
			t.Fatal(err)
		}
	}
	send()
	data.To, data.InterestDue = "2026-01-31", "5.50"
	send()
	send()
	var count int
	var body string
	err := s.store.QueryRow(t.Context(), `SELECT count(*), coalesce(min(body),'')
		FROM owner_notice WHERE family=$1`, countrypack.NoticeInterest).Scan(&count, &body)
	if err != nil || count != 1 || !strings.Contains(body, "5.50") || !strings.Contains(body, data.To) {
		t.Fatalf("month-end notices = %d, body %q, %v", count, body, err)
	}
}
