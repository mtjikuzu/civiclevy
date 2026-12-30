package payments

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestPaymentReceiptPaymentPartsAnsweredRules(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		outcomes []storedPaymentPartOutcome
		want     bool
	}{
		{"none", nil, false},
		{"pending", []storedPaymentPartOutcome{{State: PaymentPartStatePending}}, false},
		{"allocated", []storedPaymentPartOutcome{{State: PaymentPartStateAllocated}}, true},
		{"held", []storedPaymentPartOutcome{{State: PaymentPartStateHeld}}, true},
		{"cleared", []storedPaymentPartOutcome{{State: PaymentPartStateCleared}}, true},
		{"refused", []storedPaymentPartOutcome{{State: PaymentPartStateRefused}}, true},
		{"one pending", []storedPaymentPartOutcome{
			{State: PaymentPartStateAllocated}, {State: PaymentPartStatePending},
		}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := paymentPartsAnswered(tc.outcomes); got != tc.want {
				t.Fatalf("paymentPartsAnswered(%s) = %v, want %v", tc.name, got, tc.want)
			}
		})
	}
}

func TestPaymentReceiptDocumentHelpersAndErrors(t *testing.T) {
	t.Parallel()
	for _, raw := range [][]byte{nil, []byte("[]"), []byte("null")} {
		allocations, err := decodeReceiptAllocations(raw)
		if err != nil || len(allocations) != 0 {
			t.Fatalf("decode %q = %v, %v", raw, allocations, err)
		}
	}
	if _, err := decodeReceiptAllocations([]byte("{")); err == nil {
		t.Fatal("invalid allocation JSON decoded")
	}
	good := storedPaymentReceipt{
		Number: "payment-receipt-000001", Payment: "payment-1",
		Currency: "example", FractionalDigits: 2, AmountMinor: 12525,
		AllocationsJSON: []byte(`[{"liability_reference":"LIAB-1","component":"TAXLB","amount":"125.25"}]`),
	}
	doc, err := good.document()
	if err != nil || doc.Amount != "125.25" || len(doc.Allocations) != 1 {
		t.Fatalf("document = %+v, %v", doc, err)
	}
	if _, err := (storedPaymentReceipt{Currency: ""}).document(); err == nil {
		t.Fatal("invalid currency rendered")
	}
	if _, err := (storedPaymentReceipt{
		Currency: "example", FractionalDigits: 2, AmountMinor: 1, AllocationsJSON: []byte("{"),
	}).document(); err == nil {
		t.Fatal("invalid allocations rendered")
	}
	digest := paymentReceiptDigest(doc)
	if len(digest) != 64 {
		t.Fatalf("digest = %q", digest)
	}
	withoutAllocations := doc
	withoutAllocations.Allocations = nil
	nilDigest := paymentReceiptDigest(withoutAllocations)
	withoutAllocations.Allocations = []PaymentReceiptAllocation{}
	emptyDigest := paymentReceiptDigest(withoutAllocations)
	if emptyDigest != nilDigest {
		t.Fatalf("nil and empty allocations digest = %q/%q", nilDigest, emptyDigest)
	}
}

func TestPaymentReceiptAllocationsAndOwners(t *testing.T) {
	t.Parallel()
	row := storedPayment{
		Currency: "example", FractionalDigits: 2,
		Outcomes: []storedPaymentPartOutcome{
			{State: PaymentPartStateAllocated, AccountReference: "ACC-1",
				Allocations: []storedPaymentPartAllocation{{
					LiabilityReference: "LIAB-1", Component: "TAXLB", AmountMinor: 40000,
				}}},
			{State: PaymentPartStateHeld},
		},
	}
	allocations, allocated, err := receiptAllocationsFor(row)
	if err != nil || !allocated || len(allocations) != 1 || allocations[0].Amount != "400.00" {
		t.Fatalf("allocations = %+v allocated=%v err=%v", allocations, allocated, err)
	}
	held := storedPayment{
		Currency: "example", FractionalDigits: 2,
		Outcomes: []storedPaymentPartOutcome{{State: PaymentPartStateHeld}},
	}
	allocations, allocated, err = receiptAllocationsFor(held)
	if err != nil || allocated || len(allocations) != 0 {
		t.Fatalf("held allocations = %+v allocated=%v err=%v", allocations, allocated, err)
	}
	invalid := storedPayment{
		Currency: "",
		Outcomes: []storedPaymentPartOutcome{{State: PaymentPartStateAllocated,
			Allocations: []storedPaymentPartAllocation{{AmountMinor: 1}}}},
	}
	if _, _, err := receiptAllocationsFor(invalid); err == nil {
		t.Fatal("invalid currency allocation accepted")
	}
	registration, account := receiptOwnerReferences(row, storedPaymentOrder{}, false)
	if registration != "" || account != "ACC-1" {
		t.Fatalf("owner references = %q/%q", registration, account)
	}
	order := storedPaymentOrder{RegistrationReference: "REG-1", AccountReference: "ACC-9"}
	registration, account = receiptOwnerReferences(held, order, true)
	if registration != "REG-1" || account != "ACC-9" {
		t.Fatalf("order owner references = %q/%q", registration, account)
	}
}

func TestSameReceiptDocumentDetectsEveryTamperedField(t *testing.T) {
	t.Parallel()
	base := PaymentReceiptDocument{
		Number: "payment-receipt-000001", PaymentReference: "payment-1",
		ReferenceNumber: "RF61EXV00018", Channel: "bank_transfer",
		ValueDate: "2026-12-15", Amount: "125.25", Currency: "example",
		Allocated: true, Allocations: []PaymentReceiptAllocation{{
			LiabilityReference: "LIAB-1", Component: "TAXLB", Amount: "125.25",
		}}, Digest: strings.Repeat("ab", 32),
	}
	if !sameReceiptDocument(base, base) {
		t.Fatal("identical receipt documents differ")
	}
	cases := []struct {
		name   string
		mutate func(*PaymentReceiptDocument)
	}{
		{"number", func(d *PaymentReceiptDocument) { d.Number = "other" }},
		{"payment reference", func(d *PaymentReceiptDocument) { d.PaymentReference = "other" }},
		{"reference number", func(d *PaymentReceiptDocument) { d.ReferenceNumber = "other" }},
		{"channel", func(d *PaymentReceiptDocument) { d.Channel = "other" }},
		{"value date", func(d *PaymentReceiptDocument) { d.ValueDate = "2026-12-16" }},
		{"amount", func(d *PaymentReceiptDocument) { d.Amount = "1.00" }},
		{"currency", func(d *PaymentReceiptDocument) { d.Currency = "other" }},
		{"allocated", func(d *PaymentReceiptDocument) { d.Allocated = false }},
		{"allocation count", func(d *PaymentReceiptDocument) { d.Allocations = nil }},
		{"allocation line", func(d *PaymentReceiptDocument) { d.Allocations[0].Amount = "1.00" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			doc := base
			doc.Allocations = append([]PaymentReceiptAllocation(nil), base.Allocations...)
			tc.mutate(&doc)
			if sameReceiptDocument(doc, base) {
				t.Fatalf("sameReceiptDocument accepted altered %s", tc.name)
			}
		})
	}
}

func TestPaymentReceiptIssueReportsSignerAndMissingPayment(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	svc, pack := paymentTestService(t, st)
	cleared := clearedOutcomePart(t, svc, "10.00", "")
	err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		row, found, err := lockPaymentByReference(ctx, tx, cleared.Reference)
		if err != nil || !found {
			return err
		}
		row.Outcomes = []storedPaymentPartOutcome{{
			State: PaymentPartStateAllocated, AccountReference: "ACC-1",
		}}
		issuer := paymentReceiptIssuer{
			pack: pack, signer: failingReceiptSigner{err: errors.New("sign failed")},
		}
		if _, _, err := issuer.issueForRowTx(ctx, tx, row, historyInstant); err == nil {
			t.Fatal("issuer accepted a signing failure")
		}
		if found, err := issuer.issueTx(ctx, tx, "payment-missing", historyInstant); found || err != nil {
			t.Fatalf("missing payment issuance found=%v err=%v", found, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestPaymentReceiptHandlerHelpers(t *testing.T) {
	t.Parallel()
	if got := paymentReceiptClientHost("192.0.2.1:1234"); got != "192.0.2.1" {
		t.Fatalf("client host = %q", got)
	}
	if got := paymentReceiptClientHost("client"); got != "client" {
		t.Fatalf("unparsed client host = %q", got)
	}
	if !acceptsPaymentReceiptPDF("application/pdf") || acceptsPaymentReceiptPDF("text/plain") {
		t.Fatal("accept header parsing disagreed")
	}
}

func TestPaymentReceiptTaxpayerResolution(t *testing.T) {
	t.Parallel()
	got, known := (paymentReceiptIssuer{}).receiptTaxpayer(t.Context(), "REG-1")
	if got != "" || !known {
		t.Fatalf("nil taxpayer source = %q/%v", got, known)
	}
	issuer := paymentReceiptIssuer{taxpayers: testReceiptTaxpayers(" TP-1 ")}
	got, known = issuer.receiptTaxpayer(t.Context(), "REG-1")
	if got != "TP-1" || !known {
		t.Fatalf("resolved taxpayer = %q/%v", got, known)
	}
	issuer.taxpayers = failingReceiptTaxpayers{err: domain.ErrNotFound}
	got, known = issuer.receiptTaxpayer(t.Context(), "REG-1")
	if got != "" || known {
		t.Fatalf("failed taxpayer lookup = %q/%v", got, known)
	}
}

func TestPaymentReceiptIssuerUnavailableAndNotReady(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	svc, _ := paymentTestService(t, st)
	created := recordPayment(t, svc, bankPaymentRequest())
	err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		row, found, err := lockPaymentByReference(ctx, tx, created.Reference)
		if err != nil || !found {
			return err
		}
		if _, ok, err := (paymentReceiptIssuer{}).issueForRowTx(ctx, tx, row, historyInstant); ok || err != nil {
			t.Fatalf("pending issuer result ok=%v err=%v", ok, err)
		}
		answered := row
		answered.Outcomes = []storedPaymentPartOutcome{{State: PaymentPartStateAllocated}}
		if _, _, err := (paymentReceiptIssuer{}).issueForRowTx(ctx, tx, answered,
			historyInstant); !errors.Is(err, domain.ErrUnavailable) {
			t.Fatalf("unavailable issuer error = %v, want unavailable", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestPaymentReversedDecodingRejectsMalformedPayloads(t *testing.T) {
	t.Parallel()
	part := "payment-1-1"
	cases := []struct {
		name  string
		event delivery.Event
	}{
		{"invalid json", delivery.Event{Subject: part, Data: []byte("{")}},
		{"wrong schema", delivery.Event{Subject: part, Data: []byte(`{"schema_id":"Other","schema_version":1}`)}},
		{"missing reference", delivery.Event{Subject: part, Data: []byte(
			`{"schema_id":"PaymentReversed","schema_version":1,"class":"dishonoured","journal_reference":"JRN-1"}`)}},
		{"reference mismatch", delivery.Event{Subject: part, Data: []byte(
			`{"schema_id":"PaymentReversed","schema_version":1,"payment_reference":"other","class":"dishonoured","journal_reference":"JRN-1"}`)}},
		{"missing class", delivery.Event{Subject: part, Data: []byte(
			`{"schema_id":"PaymentReversed","schema_version":1,"payment_reference":"payment-1-1","journal_reference":"JRN-1"}`)}},
		{"missing journal", delivery.Event{Subject: part, Data: []byte(
			`{"schema_id":"PaymentReversed","schema_version":1,"payment_reference":"payment-1-1","class":"dishonoured"}`)}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := decodePaymentReversed(tc.event); !errors.Is(err, domain.ErrMalformedPayload) {
				t.Fatalf("decode %s error = %v, want malformed payload", tc.name, err)
			}
		})
	}
}

func TestMarkPaymentReversedRevisionConflict(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	svc, _ := paymentTestService(t, st)
	created := recordPayment(t, svc, bankPaymentRequest())
	err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return markPaymentReversed(ctx, tx, storedPayment{
			Reference: created.Reference, Revision: created.Revision + 5,
		}, paymentTestDay, historyInstant)
	})
	if err == nil {
		t.Fatal("reversal with stale revision succeeded")
	}
}
