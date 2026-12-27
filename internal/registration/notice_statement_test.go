package registration

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func statementNoticeEvent(t *testing.T, s *testServer, taxpayer, issue, channel string, document []byte) delivery.Event {
	t.Helper()
	digest := fmt.Sprintf("%x", sha256.Sum256(document))
	data, err := json.Marshal(statementIssuedPayload{
		PayloadSchema: domain.VersionOne("StatementIssued"), IssueReference: issue,
		TaxpayerReference: taxpayer, StatementType: "consolidated",
		From: "2026-01-01", To: "2026-12-31", Cutoff: s.clock.Now(),
		Channel: channel, DocumentSHA256: digest, Document: document,
	})
	if err != nil {
		t.Fatal(err)
	}
	return delivery.Event{
		Source: "urn:civiclevy:accounting", Type: statementIssuedType,
		ID: "statement-issued:" + issue, Subject: taxpayer, Time: s.clock.Now(), Data: data,
	}
}

func TestReceiveStatementNoticePostAttachesDocument(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	owner := approveIndividual(t, s)
	receiver := NewNoticeReceiver(s.store, s.clock, s.pack)
	document := []byte("%PDF-1.7 statement bytes")
	event := statementNoticeEvent(t, s, owner.TaxpayerRef, "SI-1", "post", document)
	for range 2 {
		if err := receiver.ReceiveStatementNotice(t.Context(), NoticeDestination, event); err != nil {
			t.Fatal(err)
		}
	}
	var id int64
	var channel, state, recipient, body string
	err := s.store.QueryRow(t.Context(), `SELECT id,channel,state,recipient,body FROM owner_notice
		WHERE event_id=$1 AND family=$2`, event.ID, StatementNoticeFamily).Scan(&id, &channel, &state, &recipient, &body)
	if err != nil || channel != letterChannel || state != noticePending || recipient == "" ||
		!bytes.Contains([]byte(body), []byte("SI-1")) || !bytes.Contains([]byte(body), []byte("digest")) {
		t.Fatalf("postal notice = %s/%s/%q %q err=%v", channel, state, recipient, body, err)
	}
	if count := scalarInt(t, s.store, `SELECT count(*) FROM owner_notice WHERE event_id=$1`, event.ID); count != 1 {
		t.Fatalf("notices after redelivery = %d, want 1", count)
	}
	var sealed []byte
	if err := s.store.QueryRow(t.Context(),
		`SELECT sealed_pdf FROM letter_print_queue WHERE notice_id=$1`, id).Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	opened, err := store.ProfileKey(s.store).Open(sealed)
	if err != nil || !bytes.Equal(opened, document) {
		t.Fatalf("queued document = %q, err=%v", opened, err)
	}
}

func TestForcedNoticeMissingTemplateOrRecipient(t *testing.T) {
	t.Parallel()
	family := countrypack.NoticeFamily{Templates: []countrypack.NoticeTemplate{
		{Channel: letterChannel, Language: "en", Version: 1, EffectiveFrom: "2026-01-01", Body: "Statement {reference}"},
	}}
	if got := forcedNotice(noticeInput{forcedChannel: channelEmail}, family,
		map[string]countrypack.NoticeTemplate{}, nil, nil); len(got) != 1 || got[0].reason != "no_template" {
		t.Fatalf("missing template = %+v", got)
	}
	templates := family.Active("en", "2026-01-02")
	if got := forcedNotice(noticeInput{forcedChannel: letterChannel}, family, templates,
		map[string]string{}, nil); len(got) != 1 || got[0].reason != "no_recipient" {
		t.Fatalf("missing recipient = %+v", got)
	}
}

func TestReceiveStatementNoticeChannelsAndValidation(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	owner := approveIndividual(t, s)
	receiver := NewNoticeReceiver(s.store, s.clock, s.pack)
	document := []byte("%PDF-1.7 statement bytes")
	for _, tc := range []struct {
		channel, noticeChannel, state string
	}{
		{"portal", "portal", noticeDelivered},
		{"email", channelEmail, noticePending},
		{"print", letterChannel, noticePending},
	} {
		event := statementNoticeEvent(t, s, owner.TaxpayerRef, "SI-"+tc.channel, tc.channel, document)
		if err := receiver.ReceiveStatementNotice(t.Context(), NoticeDestination, event); err != nil {
			t.Fatal(err)
		}
		var channel, state string
		err := s.store.QueryRow(t.Context(), `SELECT channel,state FROM owner_notice
			WHERE event_id=$1 AND family=$2`, event.ID, StatementNoticeFamily).Scan(&channel, &state)
		if err != nil || channel != tc.noticeChannel || state != tc.state {
			t.Fatalf("%s notice = %s/%s err=%v", tc.channel, channel, state, err)
		}
	}
	good := statementNoticeEvent(t, s, owner.TaxpayerRef, "SI-bad", "post", document)
	for _, mutate := range []func(*delivery.Event){
		func(e *delivery.Event) { e.Source = "elsewhere" },
		func(e *delivery.Event) { e.Type = "io.civiclevy.accounting.other" },
		func(e *delivery.Event) { e.ID = "" },
		func(e *delivery.Event) { e.Time = time.Time{} },
		func(e *delivery.Event) { e.Data = []byte("{") },
		func(e *delivery.Event) {
			var data map[string]any
			_ = json.Unmarshal(e.Data, &data)
			data["channel"] = "unknown"
			e.Data, _ = json.Marshal(data)
		},
		func(e *delivery.Event) {
			var data map[string]any
			_ = json.Unmarshal(e.Data, &data)
			data["document_sha256"] = fmt.Sprintf("%064x", 1)
			e.Data, _ = json.Marshal(data)
		},
		func(e *delivery.Event) {
			var data map[string]any
			_ = json.Unmarshal(e.Data, &data)
			data["schema_version"] = 2
			e.Data, _ = json.Marshal(data)
		},
		func(e *delivery.Event) {
			var data map[string]any
			_ = json.Unmarshal(e.Data, &data)
			data["issue_reference"] = ""
			e.Data, _ = json.Marshal(data)
		},
		func(e *delivery.Event) {
			var data map[string]any
			_ = json.Unmarshal(e.Data, &data)
			data["taxpayer_reference"] = ""
			e.Data, _ = json.Marshal(data)
		},
		func(e *delivery.Event) {
			var data map[string]any
			_ = json.Unmarshal(e.Data, &data)
			data["document"] = ""
			e.Data, _ = json.Marshal(data)
		},
	} {
		event := good
		mutate(&event)
		if err := receiver.ReceiveStatementNotice(t.Context(), NoticeDestination, event); !errors.Is(err, domain.ErrMalformedPayload) {
			t.Fatalf("accepted malformed statement notice %+v: %v", event, err)
		}
	}
}
