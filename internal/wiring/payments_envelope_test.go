package wiring

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
	"github.com/mtjikuzu/civiclevy/internal/payments"
)

func TestPaymentsOutboxDecodesPublishedEvents(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	messages := paymentNotifications(now)
	for action := range paymentcontract.Schemas() {
		raw, err := os.ReadFile(filepath.Join("..", "paymentcontract", "testdata", "builders", action+".json"))
		if err != nil {
			t.Fatal(err)
		}
		msg, issues, err := payments.BuildMessage(raw, 2)
		if err != nil || len(issues) != 0 {
			t.Fatalf("build %s: %v, %v", action, issues, err)
		}
		messages = append(messages, msg)
	}
	tested := map[string]bool{}
	for i, msg := range messages {
		action := strings.TrimPrefix(msg.EventType, paymentcontract.TypePrefix)
		tested[action] = true
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			event := payments.Event{
				SpecVersion: "1.0", ID: action + ":" + msg.Subject, Source: payments.Source,
				Type: msg.EventType, Subject: msg.Subject, Time: now, Sequence: i + 1, Data: paymentJSON(t, msg.Payload),
			}
			assertPaymentEnvelope(t, action, event)
		})
	}
	for action := range paymentsOutboxActions {
		if !tested[action] {
			t.Errorf("no published event tested for %s", action)
		}
	}
}

func assertPaymentEnvelope(t *testing.T, action string, event payments.Event) {
	t.Helper()
	var marker domain.PayloadSchema
	if err := json.Unmarshal(event.Data, &marker); err != nil || marker.SchemaID != paymentsOutboxActions[action] || marker.SchemaVersion < 1 {
		t.Errorf("payload schema = %+v, want %q: %v", marker, paymentsOutboxActions[action], err)
	}
	got, err := paymentsOutboxSource(nil).Decode(paymentJSON(t, event))
	if err != nil || got.PayloadError != nil {
		t.Fatalf("decode: %v, payload: %v", err, got.PayloadError)
	}
	if got.Action != action || got.Type != event.Type || got.Source != event.Source ||
		got.ID != event.ID || got.Subject != event.Subject || got.Sequence != event.Sequence ||
		!got.Time.Equal(event.Time) || got.SpecVersion != event.SpecVersion || !bytes.Equal(got.Data, event.Data) {
		t.Errorf("decoded event differs from published event: %+v", got)
	}
}

func paymentJSON(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestPaymentsOutboxRejectsInvalidEnvelopes(t *testing.T) {
	t.Parallel()
	event := payments.Event{
		SpecVersion: "1.0", ID: "rejection", Source: payments.Source, Type: payments.PlanRejectedType,
		Subject: "PLAN-1", Time: time.Unix(1, 0).UTC(), Sequence: 1,
		Data: paymentJSON(t, payments.PlanRejected{PayloadSchema: domain.VersionOne(payments.SchemaPlanRejected),
			Reference: "PLAN-1", AccountReference: "A", TaxpayerReference: "T", Reason: "ineligible"}),
	}
	for _, tc := range []struct {
		name   string
		change func(*payments.Event)
		want   error
	}{
		{"source", func(e *payments.Event) { e.Source = "urn:civiclevy:filing" }, accounting.ErrSourceNotAuthorised},
		{"version", func(e *payments.Event) { e.SpecVersion = "0.3" }, domain.ErrMalformedPayload},
		{"unknown", func(e *payments.Event) { e.Type = paymentcontract.TypePrefix + "unknown" }, domain.ErrMalformedPayload},
	} {
		bad := event
		tc.change(&bad)
		got, err := decodePaymentEnvelope(paymentJSON(t, bad))
		if err != nil || !errors.Is(got.PayloadError, tc.want) {
			t.Errorf("%s: decode = %v, payload = %v, want %v", tc.name, err, got.PayloadError, tc.want)
		}
	}
}

func paymentNotifications(now time.Time) []payments.Outgoing {
	const owner, account, registration, claim, plan = "T", "A", "REG", "CLM", "PLAN-1"
	const due, grace, amount, currency = "2027-02-01", "2027-02-07", "25.00", "example"
	schedule := []payments.PlanInstalment{{Number: 1, DueDate: due, Capital: amount, Interest: "0.00"}}
	open := map[string]string{"TAXLB": amount}
	return []payments.Outgoing{
		{EventType: payments.TouristClaimIssuedType, Subject: claim, Payload: payments.TouristClaimIssued{
			SchemaID: payments.SchemaTouristClaimIssued, SchemaVersion: 1, ClaimReference: claim, PlannedDeparture: due, PayoutMode: "cash_desk", InvoiceCount: 1}},
		{EventType: payments.TouristClaimPaidType, Subject: claim, Payload: payments.TouristClaimPaid{
			SchemaID: payments.SchemaTouristClaimPaid, SchemaVersion: 1, ClaimReference: claim, Amount: amount, PayoutMode: "cash_desk", PayingAccount: "refunds"}},
		{EventType: payments.PayoutAccountChangedType, Subject: account, Payload: payments.PayoutAccountChanged{
			SchemaID: payments.SchemaPayoutAccountChanged, SchemaVersion: 1, AccountReference: account, TaxpayerReference: owner, RegisteredAt: now}},
		{EventType: payments.PayoutAccountRequiredType, Subject: account, Payload: payments.PayoutAccountRequired{
			SchemaID: payments.SchemaPayoutAccountRequired, SchemaVersion: 1, AccountReference: account, TaxpayerReference: owner}},
		{EventType: payments.PaymentReceiptedType, Subject: "REC", Payload: payments.PaymentReceipted{
			SchemaID: payments.SchemaPaymentReceipted, SchemaVersion: 1, ReceiptReference: "REC", TaxpayerReference: owner}},
		{EventType: payments.PaymentReturnNotifiedType, Subject: "PAY", Payload: payments.PaymentReturnNotified{
			SchemaID: payments.SchemaPaymentReturnNotified, SchemaVersion: 1, PaymentReference: "PAY", Class: "dishonoured", SourceParty: "taxpayer"}},
		{EventType: payments.ChequeDishonouredType, Subject: "CHQ", Payload: payments.ChequeDishonoured{
			SchemaID: payments.SchemaChequeDishonoured, SchemaVersion: 1, ChequeReference: "CHQ", PaymentReference: "PAY", Reason: "unpaid"}},
		{EventType: payments.PaymentOrderIssuedType, Subject: "ORD", Payload: payments.PaymentOrderIssued{
			PayloadSchema: domain.VersionOne(payments.SchemaPaymentOrderIssued), Reference: "ORD", LiabilityReference: "LIA", AccountReference: account,
			RegistrationReference: registration, TaxType: "vat", Kind: "standing", Currency: currency, Amount: amount, OpenByComponent: open, DueDate: due}},
		{EventType: payments.RefundAuditReferredType, Subject: claim, Payload: payments.RefundAuditReferred{
			SchemaID: payments.SchemaRefundAuditReferred, SchemaVersion: 1, RefundReference: claim, Score: 95, Lane: "red", PackVersion: "EXAMPLE-1"}},
		{EventType: payments.RefundAuditSampledType, Subject: claim, Payload: payments.RefundAuditSampled{
			SchemaID: payments.SchemaRefundAuditSampled, SchemaVersion: 1, RefundReference: claim, Score: 10, Lane: "green", PackVersion: "EXAMPLE-1"}},
		{EventType: payments.RefundClaimDecidedType, Subject: claim, Payload: payments.RefundClaimDecided{
			PayloadSchema: domain.VersionOne(payments.SchemaRefundClaimDecided), ClaimReference: claim, TaxpayerReference: owner, State: "approved"}},
		{EventType: payments.RefundSetOffNotifiedType, Subject: claim, Payload: payments.RefundSetOffNotified{
			PayloadSchema: domain.VersionOne(payments.SchemaRefundSetOffNotified), ClaimReference: claim, TaxpayerReference: owner, RefundReference: "REF",
			SetOffs: []paymentcontract.LiabilityAmount{}, NetResidual: amount, Interest: "0.00", VoucherNumber: "26RP000001"}},
		{EventType: payments.RefundSettledNotifiedType, Subject: claim, Payload: payments.RefundSettledNotified{
			PayloadSchema: domain.VersionOne(payments.SchemaRefundSettledNotified), ClaimReference: claim, TaxpayerReference: owner, RefundReference: "REF",
			ApprovedAmount: amount, SetOffs: []paymentcontract.LiabilityAmount{}, Interest: "0.00", AmountPaid: amount}},
		{EventType: payments.RefundReturnedNotifiedType, Subject: claim, Payload: payments.RefundReturnedNotified{
			PayloadSchema: domain.VersionOne(payments.SchemaRefundReturnedNotified), ClaimReference: claim, TaxpayerReference: owner, RefundReference: "REF",
			PayoutAccountReference: account, Amount: amount, Reason: "unclaimed"}},
		{EventType: payments.PlanApprovedType, Subject: plan, Payload: payments.PlanApproved{
			PayloadSchema: domain.VersionOne(payments.SchemaPlanApproved), Reference: plan, AccountReference: account, TaxpayerReference: owner,
			RegistrationReference: registration, TaxType: "vat", Currency: currency, Track: "standard", Instalments: 1, Method: "equal_principal",
			Arrears: amount, DownPayment: "0.00", TermsSHA256: strings.Repeat("a", 64), Schedule: schedule,
			CoveredLiabilities: []payments.PlanCover{{LiabilityReference: "LIA", DueDate: "2026-12-01", Amount: amount, DownPayment: "0.00", OpenByComponent: open}}}},
		{EventType: payments.PlanRejectedType, Subject: plan, Payload: payments.PlanRejected{
			PayloadSchema: domain.VersionOne(payments.SchemaPlanRejected), Reference: plan, AccountReference: account, TaxpayerReference: owner, Reason: "ineligible"}},
		{EventType: payments.PlanCompletedType, Subject: plan, Payload: payments.PlanCompleted{
			PayloadSchema: domain.VersionOne(payments.SchemaPlanCompleted), Reference: plan, AccountReference: account, TaxpayerReference: owner,
			RegistrationReference: registration, TaxType: "vat", Currency: currency}},
		{EventType: payments.PlanInstalmentReminderType, Subject: plan, Payload: payments.PlanInstalmentReminder{
			PayloadSchema: domain.VersionOne(payments.SchemaPlanInstalmentReminder), Reference: plan, AccountReference: account, TaxpayerReference: owner,
			Currency: currency, InstalmentNumber: 1, DueDate: due, Amount: amount}},
		{EventType: payments.PlanInGraceType, Subject: plan, Payload: payments.PlanInGrace{
			PayloadSchema: domain.VersionOne(payments.SchemaPlanInGrace), Reference: plan, AccountReference: account, TaxpayerReference: owner,
			Currency: currency, InstalmentNumber: 1, DueDate: due, Amount: amount, GraceUntil: grace}},
		{EventType: payments.PlanReducedType, Subject: plan, Payload: payments.PlanReduced{
			PayloadSchema: domain.VersionOne(payments.SchemaPlanReduced), Reference: plan, AccountReference: account, TaxpayerReference: owner,
			Currency: currency, LastDueDay: due, SettledInstalments: []int{2}, Instalments: schedule}},
		{EventType: payments.PlanDefaultedType, Subject: plan, Payload: payments.PlanDefaulted{
			PayloadSchema: domain.VersionOne(payments.SchemaPlanDefaulted), Reference: plan, AccountReference: account, TaxpayerReference: owner,
			RegistrationReference: registration, TaxType: "vat", Currency: currency, InstalmentNumber: 1, DueDate: due, Amount: amount, GraceUntil: grace, DefaultedOn: "2027-02-08"}},
	}
}
