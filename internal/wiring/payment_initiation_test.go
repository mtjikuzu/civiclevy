package wiring

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/server"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const initiationActor = "payments-maker"
const initiationPath = payments.PaymentOrdersPath + "/" + statementOrder + "/initiations"

func TestInitiateBankTransferFromOrder(t *testing.T) {
	t.Parallel()
	svc, registry, _, pack := paymentNoticeServices(t)
	handler := server.New(svc.Clock, registry, nil, auth.NewSyntheticResolver(DemoPrincipals()), Routes(pack, svc)...)
	st := svc.PaymentsStore
	seedStatementOrder(t, st, 120000)
	rec := serve(t, handler, http.MethodPost, initiationPath+"?amount=1&reference=other&bank_account=wrong", initiationActor, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("initiate = %d %s", rec.Code, rec.Body)
	}
	var got payments.PaymentInitiation
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got.EndToEndID == "" {
		t.Fatalf("initiation = %s, %v", rec.Body, err)
	}
	for _, payload := range []string{got.Link, got.QRPayload} {
		u, err := url.Parse(payload)
		if err != nil || u.Scheme == "" {
			t.Fatalf("invalid payment URI %q: %v", payload, err)
		}
		q := u.Query()
		if q.Get("amount") != "1200.00" || q.Get("currency") != pack.Currency ||
			q.Get("bank_account") != "collections" || q.Get("reference") != statementOrder ||
			q.Get("end_to_end_id") != got.EndToEndID {
			t.Fatalf("payment details = %v", q)
		}
	}
	if countRows(t, st, `SELECT count(*) FROM payments.payment_order
		WHERE reference=$1 AND end_to_end_id=$2 AND state='issued' AND revision=2`, statementOrder, got.EndToEndID) != 1 ||
		countRows(t, st, `SELECT count(*) FROM payments.payment`) != 0 {
		t.Fatal("expected the initiation on the order without a payment")
	}
}

func TestBankInitiationRefusals(t *testing.T) {
	t.Parallel()
	svc, registry, _, pack := paymentNoticeServices(t)
	handler := server.New(svc.Clock, registry, nil, auth.NewSyntheticResolver(DemoPrincipals()), Routes(pack, svc)...)
	st := svc.PaymentsStore
	seedStatementOrder(t, st, 120000)
	for _, tc := range []struct{ state, until, reason string }{
		{"issued", "2026-12-15", "payment_reference_expired"},
		{"expired", "2026-12-14", "payment_reference_expired"},
		{"paid", "2026-12-16", "order_closed"},
		{"issued", "2026-12-16", "channel_not_in_effect"},
	} {
		if _, err := st.Exec(t.Context(), `UPDATE payments.payment_order SET state=$1,valid_until=$2::date`, tc.state, tc.until); err != nil {
			t.Fatal(err)
		}
		if tc.reason == "channel_not_in_effect" {
			pack.Payments.Channels = nil
		}
		rec := serve(t, handler, http.MethodPost, initiationPath, initiationActor, "")
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), tc.reason) {
			t.Fatalf("want %s, got %d %s", tc.reason, rec.Code, rec.Body)
		}
	}
	if countRows(t, st, `SELECT count(*) FROM payments.payment_order WHERE end_to_end_id IS NOT NULL OR revision != 1`) != 0 {
		t.Fatal("refused initiation changed order")
	}
}

func TestBankInitiationSettlesOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		lineFirst, byID bool
	}{
		{"callback then end to end ID", false, true},
		{"end to end ID then callback", true, true},
		{"callback then entry", false, false},
		{"entry then callback", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkBankArrivalOrder(t, tc.lineFirst, tc.byID)
		})
	}
}

func checkBankArrivalOrder(t *testing.T, lineFirst, byID bool) {
	t.Helper()
	svc, registry, ledger, pack := paymentNoticeServices(t)
	h := server.New(svc.Clock, registry, nil, auth.NewSyntheticResolver(DemoPrincipals()), Routes(pack, svc)...)
	st := svc.PaymentsStore
	seedStatementOrder(t, st, 120000)
	rec := serve(t, h, http.MethodPost, initiationPath, initiationActor, "")
	var response payments.PaymentInitiation
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil || response.EndToEndID == "" {
		t.Fatalf("initiate = %d %s", rec.Code, rec.Body)
	}
	entry, ref := callbackEntry, statementOrder
	if byID {
		entry, ref = response.EndToEndID, ""
	}
	line := func() {
		const csv = "sequence_no,statement_on,opening_balance,closing_balance\n1,2026-12-15,0.00,1200.00\n" +
			"entry_reference,value_on,amount,reference_text,reference\n"
		uploadBankCSV(t, accounting.NewBankStatementHandler(ledger, pack, svc.Clock), "collections",
			csv+entry+",2026-12-14,1200.00,Transfer,"+ref+"\n", http.StatusOK)
		if err := svc.PaymentsJobs.BankLines.RunDaily(t.Context(), "daily"); err != nil {
			t.Fatal(err)
		}
	}
	if lineFirst {
		line()
	}
	body := fmt.Sprintf(`{"provider_reference":%q,"amount":"1200.00","end_to_end_id":%q}`, callbackEntry, response.EndToEndID)
	postSignedCallback(t, h, svc, "example_open_banking", body)
	if !lineFirst {
		line()
	}
	assertBankInitiationSettled(t, st)
}

func assertBankInitiationSettled(t *testing.T, st *store.Store) {
	t.Helper()
	var paid, linked, messages int
	err := st.QueryRow(t.Context(), `SELECT count(*),
		(SELECT count(*) FROM payments.bank_line b JOIN payments.payment p ON p.reference=b.payment_reference
		 WHERE b.outcome='matched' AND p.payment_reference=$1 AND p.state='cleared'),
		(SELECT count(*) FROM payments.outbox WHERE event_type=$2) FROM payments.payment`,
		statementOrder, payments.PaymentClearedType).Scan(&paid, &linked, &messages)
	if err != nil || paid != 1 || linked != 1 || messages != 1 {
		t.Fatalf("payments=%d matched=%d evidence=%d, %v", paid, linked, messages, err)
	}
}
