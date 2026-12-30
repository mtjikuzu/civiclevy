package payments

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

type receiptTestFixture struct {
	st       *Store
	url      string
	pack     *countrypack.Pack
	clock    clock.Clock
	signer   *testPaymentReceiptSigner
	pay      *PaymentService
	consumer *PaymentOutcomeConsumer
	svc      *PaymentReceiptService
	handler  http.Handler
}

type allocatedReceipt struct {
	payment        Payment
	part           PaymentPart
	orderReference string
}

func newReceiptTestFixture(t *testing.T) receiptTestFixture {
	t.Helper()
	url := storetest.MigratedURL(t)
	st, err := OpenStore(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.ApplyRuntimeGrants(t.Context()); err != nil {
		t.Fatal(err)
	}
	pack, c := paymentTestPack(t)
	signer := receiptTestSigner(t, pack)
	f := receiptTestFixture{
		st: st, url: url, pack: pack, clock: c, signer: signer,
		pay: NewPaymentService(PaymentDeps{Store: st, Pack: pack, Clock: c}),
		consumer: NewPaymentOutcomeConsumer(st, pack, clock.NewFixedClock(historyInstant), signer,
			testReceiptTaxpayers("TP-RECEIPT")),
		svc: NewPaymentReceiptService(PaymentReceiptDeps{
			Store: st, Pack: pack, Clock: c, Signer: signer, Renderer: signer,
			Taxpayers: testReceiptTaxpayers("TP-RECEIPT"),
		}),
	}
	f.handler = NewPaymentReceiptHandler(f.svc)
	return f
}

func consumeReceiptOutcome(t *testing.T, f receiptTestFixture, event delivery.Event) {
	t.Helper()
	if err := f.consumer.Consume(t.Context(), event); err != nil {
		t.Fatalf("consume %s: %v", event.Action, err)
	}
}

func issueAllocatedReceipt(t *testing.T, f receiptTestFixture) allocatedReceipt {
	t.Helper()
	const amount = "400.00"
	receiver, _, _ := orderReceiver(t, f.st)
	orderSeedFact(t, receiver, orderSeedFactInput{
		Ref: liabilityTestRef, Account: liabilityTestAccount, Registration: liabilityTestReg,
		TaxType: orderTestVAT, Due: "2026-04-24", Settlement: "open", Amount: "1200.00",
	})
	order := orderByLiability(t, f.st, liabilityTestRef)
	cleared := clearedOutcomePart(t, f.pay, amount, order.Reference)
	part := cleared.Parts[0]
	consumeReceiptOutcome(t, f, outcomeEvent(PaymentAllocatedAction, part.Reference,
		outcomeAllocatedData(part.Reference, amount)))
	return allocatedReceipt{payment: cleared, part: part, orderReference: order.Reference}
}

func receiptHTTP(t *testing.T, h http.Handler, actor auth.Principal, method, path,
	accept string,
) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, path, nil)
	req = req.WithContext(auth.WithPrincipal(req.Context(), actor))
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func anonymousReceiptHTTP(t *testing.T, h http.Handler, method, path string,
) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, path, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func receiptReadPath(identifier string) string {
	return strings.Replace(PaymentReceiptPath, "{receipt}", identifier, 1)
}

func receiptVerifyPath(identifier string) string {
	return strings.Replace(PaymentReceiptVerificationPath, "{receipt}", identifier, 1)
}

func decodeReceiptView(t *testing.T, rec *httptest.ResponseRecorder) PaymentReceiptView {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("receipt read = %d %s", rec.Code, rec.Body)
	}
	var view PaymentReceiptView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode receipt view: %v", err)
	}
	return view
}

func decodeReceiptVerification(t *testing.T, rec *httptest.ResponseRecorder) PaymentReceiptVerification {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("receipt verification = %d %s", rec.Code, rec.Body)
	}
	var view PaymentReceiptVerification
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode receipt verification: %v", err)
	}
	return view
}

func readReceiptOK(t *testing.T, f receiptTestFixture, identifier string) PaymentReceiptView {
	t.Helper()
	return decodeReceiptView(t, receiptHTTP(t, f.handler, paymentTestReader(),
		http.MethodGet, receiptReadPath(identifier), ""))
}

func verifyReceiptOK(t *testing.T, f receiptTestFixture, identifier string) PaymentReceiptVerification {
	t.Helper()
	return decodeReceiptVerification(t, anonymousReceiptHTTP(t, f.handler,
		http.MethodGet, receiptVerifyPath(identifier)))
}

func TestPaymentReceiptReadWaitsForLedgerAnswerAndRendersDocument(t *testing.T) {
	t.Parallel()
	f := newReceiptTestFixture(t)
	created := recordPayment(t, f.pay, bankPaymentRequest())
	assertReceiptNotReady(t, f, created.Reference)
	cleared, err := f.pay.Clear(t.Context(), paymentTestReader(), paymentTestRequest, created.Reference)
	if err != nil {
		t.Fatalf("clear payment: %v", err)
	}
	assertReceiptNotReady(t, f, created.Reference)
	part := cleared.Parts[0]
	consumeReceiptOutcome(t, f, outcomeEvent(PaymentAllocatedAction, part.Reference,
		outcomeAllocatedData(part.Reference, paymentTestAmount)))
	view := readReceiptOK(t, f, created.Reference)
	assertReceiptView(t, view, cleared.Reference, paymentTestAmount)
	byNumber := readReceiptOK(t, f, view.Number)
	if byNumber.Number != view.Number || byNumber.DocumentSHA256 != view.DocumentSHA256 {
		t.Fatalf("read by number = %+v, want %+v", byNumber, view)
	}
	assertReceiptPDF(t, f, view)
}

func assertReceiptNotReady(t *testing.T, f receiptTestFixture, identifier string) {
	t.Helper()
	rec := receiptHTTP(t, f.handler, paymentTestReader(), http.MethodGet, receiptReadPath(identifier), "")
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "receipt_not_ready") {
		t.Fatalf("not ready receipt = %d %s", rec.Code, rec.Body)
	}
}

func assertReceiptView(t *testing.T, view PaymentReceiptView, paymentReference, amount string) {
	t.Helper()
	assertReceiptFacts(t, view, paymentReference, amount)
	assertReceiptAllocation(t, view, amount)
	if view.State != PaymentStateCleared || view.ReversedOn != "" || view.Serial == "" ||
		len(view.DocumentSHA256) != 64 || view.Credential == "" ||
		!view.IssuedAt.Equal(historyInstant) {
		t.Fatalf("receipt state fields = %+v", view)
	}
}

func assertReceiptFacts(t *testing.T, view PaymentReceiptView, paymentReference, amount string) {
	t.Helper()
	if !strings.HasPrefix(view.Number, paymentReceiptPrefix) ||
		view.PaymentReference != paymentReference || view.ReferenceNumber != "" ||
		view.Channel != paymentTestChannel || view.ValueDate != paymentTestDay ||
		view.Amount != amount || view.Currency != "example" {
		t.Fatalf("receipt facts = %+v", view)
	}
}

func assertReceiptAllocation(t *testing.T, view PaymentReceiptView, amount string) {
	t.Helper()
	want := PaymentReceiptAllocation{
		LiabilityReference: liabilityTestRef, Component: liabilityTestComponent, Amount: amount,
	}
	if !view.Allocated || len(view.Allocations) != 1 || view.Allocations[0] != want {
		t.Fatalf("receipt allocation = %+v", view)
	}
}

func assertReceiptPDF(t *testing.T, f receiptTestFixture, view PaymentReceiptView) {
	t.Helper()
	rec := receiptHTTP(t, f.handler, paymentTestReader(), http.MethodGet,
		receiptReadPath(view.Number), "application/pdf")
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/pdf" ||
		rec.Header().Get("Vary") != "Accept" || !strings.HasPrefix(rec.Body.String(), "%PDF-1.7") ||
		!strings.Contains(rec.Body.String(), view.Number) ||
		!strings.Contains(rec.Body.String(), "/api/v1/payment-receipts/"+view.Number+"/verification") {
		t.Fatalf("receipt PDF = %d %q %s", rec.Code, rec.Header().Get("Content-Type"), rec.Body)
	}
	ignored := receiptHTTP(t, f.handler, paymentTestReader(), http.MethodGet,
		receiptReadPath(view.Number), "application/pdf;q=0, application/json")
	decodeReceiptView(t, ignored)
}

func TestPaymentReceiptedEventPublishedOnceWhenLedgerAnswers(t *testing.T) {
	t.Parallel()
	f := newReceiptTestFixture(t)
	allocated := issueAllocatedReceipt(t, f)
	view := readReceiptOK(t, f, allocated.payment.Reference)
	if view.ReferenceNumber != allocated.orderReference {
		t.Fatalf("reference number = %q, want %q", view.ReferenceNumber, allocated.orderReference)
	}
	payload := readReceiptedEvent(t, f, view.Number)
	if payload.SchemaID != SchemaPaymentReceipted || payload.SchemaVersion != 1 ||
		payload.ReceiptReference != view.Number || payload.PaymentReference != allocated.orderReference ||
		payload.TaxpayerReference != "TP-RECEIPT" ||
		payload.RegistrationReference != liabilityTestReg || payload.AccountReference != liabilityTestAccount ||
		payload.Amount != "400.00" || payload.Currency != "example" || payload.ValueDate != paymentTestDay {
		t.Fatalf("payment_receipted = %+v", payload)
	}
	replay := outcomeEvent(PaymentAllocatedAction, allocated.part.Reference,
		outcomeAllocatedData(allocated.part.Reference, "400.00"))
	consumeReceiptOutcome(t, f, replay)
	if count := receiptedEventCount(t, f, view.Number); count != 1 {
		t.Fatalf("receipted events after replay = %d, want 1", count)
	}
	if again := readReceiptOK(t, f, view.Number); again.Serial != view.Serial ||
		again.DocumentSHA256 != view.DocumentSHA256 {
		t.Fatalf("replayed receipt changed: %+v", again)
	}
}

func readReceiptedEvent(t *testing.T, f receiptTestFixture, number string) PaymentReceipted {
	t.Helper()
	var raw []byte
	err := f.st.QueryRow(t.Context(), `SELECT data FROM payments.outbox
		WHERE event_type = $1 AND subject = $2`, PaymentReceiptedType, number).Scan(&raw)
	if err != nil {
		t.Fatalf("read receipted event: %v", err)
	}
	var payload PaymentReceipted
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("decode receipted event: %v", err)
	}
	return payload
}

func receiptedEventCount(t *testing.T, f receiptTestFixture, number string) int {
	t.Helper()
	var count int
	err := f.st.QueryRow(t.Context(), `SELECT count(*) FROM payments.outbox
		WHERE event_type = $1 AND subject = $2`, PaymentReceiptedType, number).Scan(&count)
	if err != nil {
		t.Fatal(err)
	}
	return count
}

func TestPaymentReceiptVerificationWithoutCredentials(t *testing.T) {
	t.Parallel()
	f := newReceiptTestFixture(t)
	allocated := issueAllocatedReceipt(t, f)
	view := readReceiptOK(t, f, allocated.payment.Reference)
	result := verifyReceiptOK(t, f, view.Number)
	assertReceiptVerified(t, result, view, allocated.orderReference)
	assertReceiptVerificationQueries(t, f, view, allocated.payment.Reference)
}

func assertReceiptVerified(t *testing.T, result PaymentReceiptVerification, view PaymentReceiptView,
	referenceNumber string,
) {
	t.Helper()
	if !result.Valid || !result.SignatureValid || result.Status != "valid" ||
		result.State != PaymentStateCleared || result.ReversedOn != "" {
		t.Fatalf("receipt verification status = %+v", result)
	}
	assertReceiptVerifiedFacts(t, result, view, referenceNumber)
	if result.Allocated == nil || !*result.Allocated ||
		len(result.Allocations) != len(view.Allocations) ||
		result.Allocations[0] != view.Allocations[0] ||
		result.DocumentSHA256 != view.DocumentSHA256 {
		t.Fatalf("receipt verification proof = %+v, view = %+v", result, view)
	}
}

func assertReceiptVerifiedFacts(t *testing.T, result PaymentReceiptVerification,
	view PaymentReceiptView, referenceNumber string,
) {
	t.Helper()
	if result.Number != view.Number || result.PaymentReference != view.PaymentReference ||
		result.ReferenceNumber != referenceNumber || result.Channel != view.Channel ||
		result.ValueDate != view.ValueDate || result.Amount != view.Amount ||
		result.Currency != view.Currency {
		t.Fatalf("receipt verification facts = %+v, view = %+v", result, view)
	}
}

func assertReceiptVerificationQueries(t *testing.T, f receiptTestFixture, view PaymentReceiptView,
	paymentReference string,
) {
	t.Helper()
	byPayment := verifyReceiptOK(t, f, paymentReference)
	if !byPayment.Valid || byPayment.Number != view.Number {
		t.Fatalf("verification by payment = %+v", byPayment)
	}
	matched := decodeReceiptVerification(t, anonymousReceiptHTTP(t, f.handler, http.MethodGet,
		receiptVerifyPath(view.Number)+"?document_sha256="+view.DocumentSHA256))
	if !matched.Valid || matched.DocumentSHA256 != view.DocumentSHA256 {
		t.Fatalf("matching digest verification = %+v", matched)
	}
	for _, query := range []string{
		"?document_sha256=" + strings.Repeat("0", 64),
		"?document_sha256=" + view.DocumentSHA256 + "&document_sha256=" + strings.Repeat("1", 64),
		"?document_sha256=%zz",
	} {
		invalid := decodeReceiptVerification(t, anonymousReceiptHTTP(t, f.handler, http.MethodGet,
			receiptVerifyPath(view.Number)+query))
		if invalid.Valid || invalid.SignatureValid || invalid.Number != "" {
			t.Fatalf("invalid digest query %q = %+v", query, invalid)
		}
	}
	assertReceiptVerificationErrors(t, f, view.Number)
}

func assertReceiptVerificationErrors(t *testing.T, f receiptTestFixture, number string) {
	t.Helper()
	missing := anonymousReceiptHTTP(t, f.handler, http.MethodGet,
		receiptVerifyPath("payment-receipt-missing"))
	if missing.Code != http.StatusNotFound {
		t.Fatalf("missing verification = %d %s", missing.Code, missing.Body)
	}
	post := anonymousReceiptHTTP(t, f.handler, http.MethodPost, receiptVerifyPath(number))
	if post.Code != http.StatusMethodNotAllowed || post.Header().Get("Allow") != http.MethodGet {
		t.Fatalf("post verification = %d %s", post.Code, post.Body)
	}
}

func TestPaymentReceiptVerificationFailsWhenStoredRowIsAltered(t *testing.T) {
	t.Parallel()
	f := newReceiptTestFixture(t)
	allocated := issueAllocatedReceipt(t, f)
	view := readReceiptOK(t, f, allocated.payment.Reference)
	if result := verifyReceiptOK(t, f, view.Number); !result.Valid {
		t.Fatalf("original verification failed: %+v", result)
	}
	admin := openPaymentReceiptAdmin(t, f.url)
	var originalMinor int64
	if err := admin.QueryRow(t.Context(),
		`SELECT amount_minor FROM payments.receipt WHERE number = $1`, view.Number).Scan(&originalMinor); err != nil {
		t.Fatalf("read receipt amount: %v", err)
	}
	if _, err := admin.Exec(t.Context(),
		`UPDATE payments.receipt SET amount_minor = amount_minor + 1 WHERE number = $1`, view.Number); err != nil {
		t.Fatalf("alter receipt: %v", err)
	}
	altered := verifyReceiptOK(t, f, view.Number)
	if altered.Valid || altered.SignatureValid || altered.Number != "" || altered.Amount != "" {
		t.Fatalf("altered receipt verified: %+v", altered)
	}
	if _, err := admin.Exec(t.Context(),
		`UPDATE payments.receipt SET amount_minor = $2, credential = 'tampered' WHERE number = $1`,
		view.Number, originalMinor); err != nil {
		t.Fatalf("restore and tamper receipt: %v", err)
	}
	altered = verifyReceiptOK(t, f, view.Number)
	if altered.Valid || altered.SignatureValid {
		t.Fatalf("tampered credential verified: %+v", altered)
	}
	assertAlteredDigestFails(t, f, admin, view)
}

func assertAlteredDigestFails(t *testing.T, f receiptTestFixture, admin *store.Store,
	view PaymentReceiptView,
) {
	t.Helper()
	if _, err := admin.Exec(t.Context(),
		`UPDATE payments.receipt SET credential = $2, digest = repeat('0', 64) WHERE number = $1`,
		view.Number, view.Credential); err != nil {
		t.Fatalf("alter receipt digest: %v", err)
	}
	if result := verifyReceiptOK(t, f, view.Number); result.Valid || result.SignatureValid {
		t.Fatalf("altered digest verified: %+v", result)
	}
	if _, err := admin.Exec(t.Context(),
		`UPDATE payments.receipt SET digest = $2,
		 allocations = '[{"liability_reference":1}]'::jsonb WHERE number = $1`,
		view.Number, view.DocumentSHA256); err != nil {
		t.Fatalf("alter receipt allocations: %v", err)
	}
	if result := verifyReceiptOK(t, f, view.Number); result.Valid || result.SignatureValid {
		t.Fatalf("altered allocations verified: %+v", result)
	}
}

func openPaymentReceiptAdmin(t *testing.T, url string) *store.Store {
	t.Helper()
	admin, err := store.New(t.Context(), url, store.WithSchema(Schema), store.WithoutRuntimeRole())
	if err != nil {
		t.Fatalf("open admin store: %v", err)
	}
	t.Cleanup(admin.Close)
	return admin
}

func TestPaymentReceiptVerificationReportsReversedPayment(t *testing.T) {
	t.Parallel()
	f := newReceiptTestFixture(t)
	allocated := issueAllocatedReceipt(t, f)
	before := readReceiptOK(t, f, allocated.payment.Reference)
	reversedAt := time.Date(2026, 12, 20, 10, 30, 0, 0, time.UTC)
	reverseEvent := outcomeEvent(PaymentReversedAction, allocated.part.Reference,
		fmt.Sprintf(`{"schema_id":"PaymentReversed","schema_version":1,
			"payment_reference":%q,"class":"dishonoured","penalty_amount":"0.00",
			"journal_reference":"JRN-2"}`, allocated.part.Reference))
	reverseEvent.Time = reversedAt
	consumeReceiptOutcome(t, f, reverseEvent)
	expectedDay := countrypack.StatutoryDay(f.pack, reversedAt)
	assertPaymentReversedForReceipt(t, f, allocated.payment.Reference, expectedDay)
	after := readReceiptOK(t, f, before.Number)
	if after.State != PaymentStateReversed || after.ReversedOn != expectedDay {
		t.Fatalf("reversed receipt view state = %+v", after)
	}
	after.State, after.ReversedOn = before.State, before.ReversedOn
	if !reflect.DeepEqual(after, before) {
		t.Fatalf("receipt row changed on reversal: before=%+v after=%+v", before, after)
	}
	result := verifyReceiptOK(t, f, before.Number)
	if !result.Valid || !result.SignatureValid || result.Status != PaymentStateReversed ||
		result.State != PaymentStateReversed || result.ReversedOn != expectedDay ||
		result.Number != before.Number || result.Amount != before.Amount ||
		result.DocumentSHA256 != before.DocumentSHA256 {
		t.Fatalf("reversed verification = %+v", result)
	}
	consumeReceiptOutcome(t, f, reverseEvent)
	assertSingleReversal(t, f, allocated.payment.Reference)
	missing := outcomeEvent(PaymentReversedAction, "payment-missing",
		`{"schema_id":"PaymentReversed","schema_version":1,"payment_reference":"payment-missing","class":"dishonoured","journal_reference":"JRN-3"}`)
	consumeReceiptOutcome(t, f, missing)
	received := recordPayment(t, f.pay, bankPaymentRequest())
	notCleared := outcomeEvent(PaymentReversedAction, received.Reference,
		fmt.Sprintf(`{"schema_id":"PaymentReversed","schema_version":1,
			"payment_reference":%q,"class":"dishonoured","journal_reference":"JRN-4"}`, received.Reference))
	if err := f.consumer.Consume(t.Context(), notCleared); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("reverse uncleared payment error = %v", err)
	}
}

func assertPaymentReversedForReceipt(t *testing.T, f receiptTestFixture, payment, day string) {
	t.Helper()
	state, reversedOn, err := loadPaymentReceiptState(t.Context(), f.st, payment)
	if err != nil || state != PaymentStateReversed || reversedOn != day {
		t.Fatalf("reversed payment = %q/%q/%v, want reversed/%q", state, reversedOn, err, day)
	}
}

func assertSingleReversal(t *testing.T, f receiptTestFixture, payment string) {
	t.Helper()
	var count int
	err := f.st.QueryRow(t.Context(), `SELECT count(*) FROM history_record
		WHERE target = $1 AND action = $2`, payment, paymentReceiptReversedAction).Scan(&count)
	if err != nil || count != 1 {
		t.Fatalf("reversal history rows = %d, %v", count, err)
	}
}

func TestPaymentReceiptInSuspenseSaysUnallocated(t *testing.T) {
	t.Parallel()
	f := newReceiptTestFixture(t)
	created := recordPayment(t, f.pay, bankPaymentRequest())
	cleared, err := f.pay.Clear(t.Context(), paymentTestReader(), paymentTestRequest, created.Reference)
	if err != nil {
		t.Fatalf("clear payment: %v", err)
	}
	part := cleared.Parts[0]
	consumeReceiptOutcome(t, f, outcomeEvent(PaymentHeldInSuspenseAction, part.Reference,
		outcomeHeldData(part.Reference, "SUS-1")))
	view := readReceiptOK(t, f, created.Reference)
	if view.Allocated || len(view.Allocations) != 0 || view.Amount != paymentTestAmount ||
		view.State != PaymentStateCleared {
		t.Fatalf("suspense receipt = %+v", view)
	}
	result := verifyReceiptOK(t, f, view.Number)
	if !result.Valid || result.Allocated == nil || *result.Allocated ||
		len(result.Allocations) != 0 {
		t.Fatalf("suspense verification = %+v", result)
	}
	pdf := receiptHTTP(t, f.handler, paymentTestReader(), http.MethodGet,
		receiptReadPath(view.Number), "application/pdf")
	if pdf.Code != http.StatusOK || !strings.Contains(pdf.Body.String(), "(Unallocated)") {
		t.Fatalf("suspense PDF = %d %s", pdf.Code, pdf.Body)
	}
	consumeReceiptOutcome(t, f, outcomeEvent(SuspenseClearedAction, "SUS-1",
		outcomeClearedData("SUS-1", liabilityTestAccount, "JRN-9")))
	if unchanged := readReceiptOK(t, f, view.Number); !reflect.DeepEqual(unchanged, view) {
		t.Fatalf("receipt changed after suspense clearance: %+v", unchanged)
	}
}

func TestPaymentReceiptVerificationRateLimitAndUnavailable(t *testing.T) {
	t.Parallel()
	f := newReceiptTestFixture(t)
	allocated := issueAllocatedReceipt(t, f)
	view := readReceiptOK(t, f, allocated.payment.Reference)
	f.pack.PublicLookup.PerClientPerMinute = 1
	f.pack.PublicLookup.OverallPerMinute = 10
	verifyReceiptOK(t, f, view.Number)
	limited := anonymousReceiptHTTP(t, f.handler, http.MethodGet, receiptVerifyPath(view.Number))
	if limited.Code != http.StatusTooManyRequests || limited.Header().Get("Retry-After") == "" ||
		!strings.Contains(limited.Body.String(), "too many requests") {
		t.Fatalf("limited verification = %d %s", limited.Code, limited.Body)
	}
	empty := NewPaymentReceiptHandler(NewPaymentReceiptService(PaymentReceiptDeps{}))
	unavailable := receiptHTTP(t, empty, paymentTestReader(), http.MethodGet, receiptReadPath("x"), "")
	if unavailable.Code != http.StatusServiceUnavailable {
		t.Fatalf("unavailable read = %d %s", unavailable.Code, unavailable.Body)
	}
	unavailable = anonymousReceiptHTTP(t, empty, http.MethodGet, receiptVerifyPath("x"))
	if unavailable.Code != http.StatusServiceUnavailable {
		t.Fatalf("unavailable verify = %d %s", unavailable.Code, unavailable.Body)
	}
}

func TestPaymentReceiptHandlerAccessAndErrors(t *testing.T) {
	t.Parallel()
	f := newReceiptTestFixture(t)
	created := recordPayment(t, f.pay, bankPaymentRequest())
	path := receiptReadPath(created.Reference)
	unauthorized := anonymousReceiptHTTP(t, f.handler, http.MethodGet, path)
	if unauthorized.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous read = %d %s", unauthorized.Code, unauthorized.Body)
	}
	applicant := auth.Principal{ID: "applicant-1", Roles: []auth.Role{auth.RoleApplicant}}
	forbidden := receiptHTTP(t, f.handler, applicant, http.MethodGet, path, "")
	if forbidden.Code != http.StatusForbidden || !strings.Contains(forbidden.Body.String(), "role_missing") {
		t.Fatalf("applicant read = %d %s", forbidden.Code, forbidden.Body)
	}
	badMethod := receiptHTTP(t, f.handler, paymentTestReader(), http.MethodPost, path, "")
	if badMethod.Code != http.StatusMethodNotAllowed {
		t.Fatalf("post read = %d %s", badMethod.Code, badMethod.Body)
	}
	unknown := receiptHTTP(t, f.handler, paymentTestReader(), http.MethodGet,
		receiptReadPath("payment-missing"), "")
	if unknown.Code != http.StatusNotFound {
		t.Fatalf("unknown read = %d %s", unknown.Code, unknown.Body)
	}
	unattended := anonymousReceiptHTTP(t, f.handler, http.MethodGet, "/unmatched")
	if unattended.Code != http.StatusNotFound {
		t.Fatalf("unattended = %d %s", unattended.Code, unattended.Body)
	}
	assertReceiptHandlerBadAccept(t, f, created.Reference)
	assertReceiptServiceBlankAndRenderErrors(t, f)
}

func assertReceiptServiceBlankAndRenderErrors(t *testing.T, f receiptTestFixture) {
	t.Helper()
	if _, err := f.svc.Read(t.Context(), paymentTestReader(), paymentTestRequest, " "); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("blank read error = %v, want not found", err)
	}
	if _, _, err := f.svc.Verify(t.Context(), "client", " ", nil); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("blank verify error = %v, want not found", err)
	}
	allocated := issueAllocatedReceipt(t, f)
	view := readReceiptOK(t, f, allocated.payment.Reference)
	f.svc.renderer = nil
	pdf := receiptHTTP(t, f.handler, paymentTestReader(), http.MethodGet,
		receiptReadPath(view.Number), "application/pdf")
	if pdf.Code != http.StatusInternalServerError {
		t.Fatalf("missing renderer PDF = %d %s", pdf.Code, pdf.Body)
	}
	f.svc.renderer = failingReceiptRenderer{}
	pdf = receiptHTTP(t, f.handler, paymentTestReader(), http.MethodGet,
		receiptReadPath(view.Number), "application/pdf")
	if pdf.Code != http.StatusInternalServerError {
		t.Fatalf("failing renderer PDF = %d %s", pdf.Code, pdf.Body)
	}
}

type failingReceiptRenderer struct{}

func (failingReceiptRenderer) PaymentReceiptPDF(PaymentReceiptDocumentInput) ([]byte, error) {
	return nil, errors.New("render failed")
}

func TestPaymentReceiptStoreErrorPaths(t *testing.T) {
	t.Parallel()
	f := newReceiptTestFixture(t)
	allocated := issueAllocatedReceipt(t, f)
	view := readReceiptOK(t, f, allocated.payment.Reference)
	other := recordPayment(t, f.pay, bankPaymentRequest())
	issuer := paymentReceiptIssuer{
		pack: f.pack, signer: f.signer, taxpayers: testReceiptTaxpayers("TP-1"),
	}
	assertReceiptInsertErrors(t, f, issuer, other.Reference, view.Number)
	assertReceiptPublishAndViewErrors(t, f, issuer, allocated.payment.Reference, view.Number)
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	assertReceiptLoadErrors(canceled, t, f, allocated.payment.Reference, view.Number)
}

func assertReceiptInsertErrors(t *testing.T, f receiptTestFixture, issuer paymentReceiptIssuer,
	payment, number string,
) {
	t.Helper()
	assertReceiptTxError(t, f, func(ctx context.Context, tx pgx.Tx) error {
		locked, found, err := lockPaymentByReference(ctx, tx, payment)
		if err != nil {
			return err
		}
		if !found {
			t.Fatalf("payment %s not found", payment)
		}
		locked.Outcomes = []storedPaymentPartOutcome{{
			State: PaymentPartStateAllocated, AccountReference: liabilityTestAccount,
		}}
		_, err = issuer.insertReceiptTx(ctx, tx, locked, number, historyInstant)
		if err == nil {
			t.Fatal("duplicate receipt number inserted")
		}
		return err
	})
	assertReceiptTxError(t, f, func(ctx context.Context, tx pgx.Tx) error {
		locked, _, err := lockPaymentByReference(ctx, tx, payment)
		if err != nil {
			return err
		}
		bad := locked
		bad.Currency = ""
		_, err = issuer.insertReceiptTx(ctx, tx, bad, "payment-receipt-000099", historyInstant)
		if err == nil {
			t.Fatal("receipt with invalid currency inserted")
		}
		return err
	})
}

func assertReceiptPublishAndViewErrors(t *testing.T, f receiptTestFixture,
	issuer paymentReceiptIssuer, payment, number string,
) {
	t.Helper()
	assertReceiptTxError(t, f, func(ctx context.Context, tx pgx.Tx) error {
		row, _, err := lockPaymentByReference(ctx, tx, payment)
		if err != nil {
			return err
		}
		return issuer.publishReceipted(ctx, tx, row, PaymentReceiptDocument{Number: number}, historyInstant)
	})
	assertReceiptTxError(t, f, func(ctx context.Context, tx pgx.Tx) error {
		_, err := f.svc.viewFor(ctx, tx, storedPaymentReceipt{
			Payment: payment, Currency: "",
		})
		return err
	})
}

func assertReceiptTxError(t *testing.T, f receiptTestFixture, run func(context.Context, pgx.Tx) error) {
	t.Helper()
	err := f.st.WithTx(t.Context(), run)
	if err == nil {
		t.Fatal("expected transaction error")
	}
}

func assertReceiptLoadErrors(ctx context.Context, t *testing.T, f receiptTestFixture,
	payment, number string,
) {
	t.Helper()
	if _, _, err := loadPaymentReceiptByNumber(ctx, f.st, number); err == nil {
		t.Fatal("load by number with canceled context succeeded")
	}
	if _, _, err := loadPaymentReceiptByPayment(ctx, f.st, payment); err == nil {
		t.Fatal("load by payment with canceled context succeeded")
	}
	if _, _, err := loadPaymentReceiptState(ctx, f.st, payment); err == nil {
		t.Fatal("load state with canceled context succeeded")
	}
	if _, _, err := f.svc.Verify(ctx, "client", number, nil); err == nil {
		t.Fatal("verify with canceled context succeeded")
	}
}

func assertReceiptHandlerBadAccept(t *testing.T, f receiptTestFixture, identifier string) {
	t.Helper()
	for _, accept := range []string{
		"application/pdf;q=abc", "application/pdf;q=0.0", "text/plain, application/pdf", "application/pdf;",
	} {
		rec := receiptHTTP(t, f.handler, paymentTestReader(), http.MethodGet,
			receiptReadPath(identifier), accept)
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "receipt_not_ready") {
			t.Fatalf("accept %q read = %d %s", accept, rec.Code, rec.Body)
		}
	}
}
