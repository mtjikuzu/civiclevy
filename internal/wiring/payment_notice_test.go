package wiring

import (
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/registration"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const paymentNoticeReceipt = "RCT-W1"

type paymentNoticeWireEvent struct {
	SpecVersion string          `json:"specversion"`
	ID          string          `json:"id"`
	Source      string          `json:"source"`
	Type        string          `json:"type"`
	Subject     string          `json:"subject"`
	Time        time.Time       `json:"time"`
	Sequence    int             `json:"sequence"`
	Revision    int             `json:"revision,omitempty"`
	Data        json.RawMessage `json:"data"`
}

func insertPaymentReceiptedEvent(t *testing.T, st *store.Store, at time.Time) string {
	t.Helper()
	payload := paymentsmodule.PaymentReceipted{
		SchemaID: paymentsmodule.SchemaPaymentReceipted, SchemaVersion: 1,
		ReceiptReference: paymentNoticeReceipt, PaymentReference: "PAY-W1",
		TaxpayerReference: wiringTaxpayer, Amount: "12.50", Currency: "example",
	}
	return insertPaymentNoticeOutbox(t, st, paymentNoticeReceipt, at, payload)
}

func insertPaymentNoticeOutbox(t *testing.T, st *store.Store, receipt string, at time.Time,
	payload paymentsmodule.PaymentReceipted,
) string {
	t.Helper()
	ctx := t.Context()
	var sequence int
	if err := st.QueryRow(ctx, `SELECT nextval('payments.outbox_sequence_seq')`).Scan(&sequence); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	event := paymentNoticeWireEvent{
		SpecVersion: "1.0", ID: "payment-receipted:" + receipt,
		Source: paymentsmodule.Source, Type: paymentsmodule.PaymentReceiptedType,
		Subject: receipt, Time: at, Sequence: sequence, Data: raw,
	}
	envelope, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.Exec(ctx, `INSERT INTO payments.outbox
		(event_id, specversion, event_type, source, subject, revision, sequence,
		 event_time, data, envelope)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
		event.ID, event.SpecVersion, event.Type, event.Source, event.Subject,
		event.Revision, event.Sequence, event.Time, string(raw), string(envelope))
	if err != nil {
		t.Fatal(err)
	}
	return event.ID
}

func paymentNoticeServices(t *testing.T, configure ...func(*countrypack.Pack)) (*Services, *store.Store, *store.Store, *countrypack.Pack) {
	t.Helper()
	ctx := t.Context()
	base, registry, filing, accounting := openAccountingModuleStores(t)
	paymentsStore, err := OpenPaymentsStore(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(paymentsStore.Close)
	if err := paymentsStore.ApplyRuntimeGrants(ctx); err != nil {
		t.Fatal(err)
	}
	c, pack := wiringPack(t)
	for _, apply := range configure {
		apply(pack)
	}
	seedAccountingOwner(t, registry, c.Now())
	env := fullEnvironment(t)
	services, err := BuildContext(ctx, registry, pack, c, func(key string) string { return env[key] },
		slog.New(slog.DiscardHandler), WithFilingStore(filing), WithAccountingStore(accounting),
		WithPaymentsStore(paymentsStore))
	if err != nil {
		t.Fatal(err)
	}
	return services, registry, accounting, pack
}

func TestPaymentReceiptedEventDeliversOneOwnerNotice(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	services, registry, _, _ := paymentNoticeServices(t)
	eventID := insertPaymentReceiptedEvent(t, services.PaymentsStore, services.Clock.Now())
	result, err := services.Dispatcher.DispatchDue(ctx)
	if err != nil || result.Acknowledged != 1 || result.Failed != 0 {
		t.Fatalf("DispatchDue = %+v, %v", result, err)
	}
	assertPaymentReceiptedNotice(t, registry, eventID)
	if _, err := services.Dispatcher.DispatchDue(ctx); err != nil {
		t.Fatal(err)
	}
	assertPaymentReceiptedNotice(t, registry, eventID)
}

func TestMobilePaymentReceiptedEventDeliversSMSToPayingNumber(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	services, registry, _, _ := paymentNoticeServices(t)
	const receipt, number = "RCT-MOBILE", "+254712345678"
	sealed, err := store.ProfileKey(registry).Seal([]byte(number))
	if err != nil {
		t.Fatal(err)
	}
	verificationURL := "https://registry.example/api/v1/payment-receipts/" + receipt + "/verification"
	payload := paymentsmodule.PaymentReceipted{
		SchemaID: paymentsmodule.SchemaPaymentReceipted, SchemaVersion: 1,
		ReceiptReference: receipt, PaymentReference: "PAY-MOBILE",
		TaxpayerReference: wiringTaxpayer, Amount: "12.50", Currency: "example",
		VerificationURL: verificationURL, RecipientCipher: base64.StdEncoding.EncodeToString(sealed),
	}
	eventID := insertPaymentNoticeOutbox(t, services.PaymentsStore, receipt, services.Clock.Now(), payload)
	result, err := services.Dispatcher.DispatchDue(ctx)
	if err != nil || result.Acknowledged != 1 || result.Failed != 0 {
		t.Fatalf("DispatchDue = %+v, %v", result, err)
	}
	assertMobileWiringSMS(t, registry, eventID, number, receipt, verificationURL, "pending")
	if err := services.Registration.DispatchNotices(ctx); err != nil {
		t.Fatal(err)
	}
	assertMobileWiringSMS(t, registry, eventID, number, receipt, verificationURL, "sent")
	assertWiringOutboxHidesNumber(t, services.PaymentsStore, number)
}

func assertMobileWiringSMS(t *testing.T, registry *store.Store, eventID, recipient, receipt,
	verificationURL, wantState string,
) {
	t.Helper()
	var channel, gotRecipient, body, state string
	err := registry.QueryRow(t.Context(), `SELECT coalesce(min(channel),''),
		coalesce(min(recipient),''), coalesce(min(body),''), coalesce(min(state),'')
		FROM owner_notice WHERE event_id = $1 AND family = $2 AND channel = 'sms'`,
		eventID, countrypack.NoticePaymentReceipted).Scan(&channel, &gotRecipient, &body, &state)
	if err != nil || channel != "sms" || gotRecipient != recipient || state != wantState ||
		!strings.Contains(body, receipt) || !strings.Contains(body, "12.50") ||
		!strings.Contains(body, "example") || !strings.Contains(body, "PAY-MOBILE") ||
		!strings.Contains(body, verificationURL) {
		t.Fatalf("mobile sms channel=%q recipient=%q state=%q body=%q err=%v",
			channel, gotRecipient, state, body, err)
	}
}

func assertWiringOutboxHidesNumber(t *testing.T, st *store.Store, number string) {
	t.Helper()
	var count int
	err := st.QueryRow(t.Context(), `SELECT count(*) FROM payments.outbox
		WHERE data::text LIKE '%' || $1 || '%' OR envelope::text LIKE '%' || $1 || '%'`,
		number).Scan(&count)
	if err != nil || count != 0 {
		t.Fatalf("outbox rows exposing paying number = %d, %v", count, err)
	}
}

func assertPaymentReceiptedNotice(t *testing.T, registry *store.Store, eventID string) {
	t.Helper()
	var count int
	var language, body, recipient string
	err := registry.QueryRow(t.Context(),
		`SELECT count(*), coalesce(min(language),''), coalesce(min(body),''), coalesce(min(recipient),'')
		 FROM owner_notice WHERE event_id=$1 AND family=$2`,
		eventID, countrypack.NoticePaymentReceipted).Scan(&count, &language, &body, &recipient)
	if err != nil || count != 1 || language != "en" || recipient == "" ||
		!strings.Contains(body, paymentNoticeReceipt) {
		t.Fatalf("notice count=%d language=%q recipient=%q body=%q err=%v",
			count, language, recipient, body, err)
	}
}

func TestPayoutChangeAlertsBothEarlierContactsOnce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	services, registry, _, pack := paymentNoticeServices(t)
	svc := noticePayoutService(services, pack)
	verifyNoticeAccount(t, svc, "PAYOUT000001")
	verifyNoticeAccount(t, svc, "PAYOUT000002")
	// Delivery lags a subsequent profile edit.
	if _, err := registry.Exec(ctx, `INSERT INTO party_profile_version (party, revision, profile, recorded_at)
		VALUES ('party-wiring-accounting', 2, '{"contact":{"email":"changed@example.test","phone":"+12345679"}}', $1)`,
		services.Clock.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Exec(ctx, `UPDATE party SET revision=2 WHERE reference='party-wiring-accounting'`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := services.Dispatcher.DispatchDue(ctx); err != nil {
			t.Fatal(err)
		}
		if err := services.Registration.DispatchNotices(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var count, email, sms int
	err := registry.QueryRow(ctx, `SELECT count(*),
		count(*) FILTER (WHERE channel='email' AND recipient='owner@example.test' AND state='sent'),
		count(*) FILTER (WHERE channel='sms' AND recipient='+12345678' AND state='sent')
		FROM owner_notice WHERE family='payout_account_changed'`).Scan(&count, &email, &sms)
	if err != nil || count != 2 || email != 1 || sms != 1 {
		t.Fatalf("change notices total=%d email=%d sms=%d err=%v", count, email, sms, err)
	}
}

func verifyNoticeAccount(t *testing.T, svc *paymentsmodule.PayoutAccountService, identifier string) {
	t.Helper()
	owner := auth.Principal{ID: "principal-owner", Roles: []auth.Role{auth.RoleApplicant}}
	account, err := svc.Create(t.Context(), owner, "create", paymentsmodule.CreatePayoutAccountRequest{
		TaxpayerReference: wiringTaxpayer, AccountIdentifier: identifier, HolderName: "Wiring Taxpayer",
		StepUpProof: registration.DefaultOneTimeCode,
	})
	if err != nil {
		t.Fatal(err)
	}
	letter := paymentsmodule.PayoutAccountVerificationRequest{Method: "bank_letter", EvidenceSHA256: strings.Repeat("a", 64)}
	officer := auth.Principal{ID: "maker", Roles: []auth.Role{paymentsmodule.RolePaymentsOfficer}}
	if _, err := svc.Verify(t.Context(), officer, "record", account.Reference, letter); err != nil {
		t.Fatal(err)
	}
	officer.ID = "checker"
	letter.Decision = paymentsmodule.PayoutAccountStateVerified
	if _, err := svc.Verify(t.Context(), officer, "confirm", account.Reference, letter); err != nil {
		t.Fatal(err)
	}
}

func noticePayoutService(services *Services, pack *countrypack.Pack) *paymentsmodule.PayoutAccountService {
	return paymentsmodule.NewPayoutAccountService(paymentsmodule.PayoutAccountDeps{
		Store: services.PaymentsStore, Pack: pack, Clock: services.Clock,
		Registry: NewRegistryFacts(services.Registration),
		StepUp:   registration.NewOneTimeStepUpVerifier(services.Registration),
	})
}
