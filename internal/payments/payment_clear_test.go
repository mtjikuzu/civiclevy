package payments

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const clearTestBank = "E-100"

type clearTestLineSpec struct {
	Liability, Account, Registration, TaxType string
	AmountMinor                               int64
}

type clearTestOrderSpec struct {
	Reference, Kind, Liability, Account, Registration, TaxType, Currency string
	AmountMinor                                                          int64
	DueDate, PlanReference, RevenueCode, PayerText                       string
	PeriodStart, PeriodEnd                                               string
	Lines                                                                []clearTestLineSpec
}

type clearEvidenceRow struct {
	Reference, Amount, ValueDate, Currency string
	Liability, Registration, TaxType       string
	Purpose, RevenueCode, BankEntry        string
	SchemaVersion                          int
	HasTarget                              bool
}

func insertClearTestOrder(t *testing.T, st *Store, spec clearTestOrderSpec) {
	t.Helper()
	if spec.DueDate == "" {
		spec.DueDate = paymentTestDay
	}
	_, err := st.Exec(t.Context(), `INSERT INTO payments.payment_order
		(reference, kind, state, liability_reference, account_reference, registration_reference,
		 tax_type, currency, amount_minor, open_by_component, due_date, plan_reference,
		 revenue_code, payer_text, period_start, period_end, account_revision, revision,
		 created_at, updated_at)
		VALUES ($1, $2, 'issued', NULLIF($3, ''), NULLIF($4, ''), NULLIF($5, ''),
		 NULLIF($6, ''), $7, $8, '{}'::jsonb, $9::date, NULLIF($10, ''),
		 NULLIF($11, ''), NULLIF($12, ''), NULLIF($13, '')::date, NULLIF($14, '')::date,
		 0, 1, $15, $15)`,
		spec.Reference, spec.Kind, spec.Liability, spec.Account, spec.Registration,
		spec.TaxType, spec.Currency, spec.AmountMinor, spec.DueDate, spec.PlanReference,
		spec.RevenueCode, spec.PayerText, spec.PeriodStart, spec.PeriodEnd,
		time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("insert order %s: %v", spec.Reference, err)
	}
	for i, line := range spec.Lines {
		_, err := st.Exec(t.Context(), `INSERT INTO payments.payment_order_line
			(order_reference, line_number, liability_reference, account_reference,
			 registration_reference, tax_type, currency, amount_minor, due_date)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9::date)`,
			spec.Reference, i+1, line.Liability, line.Account, line.Registration,
			line.TaxType, spec.Currency, line.AmountMinor, spec.DueDate)
		if err != nil {
			t.Fatalf("insert order line %d: %v", i+1, err)
		}
	}
}

func clearTestPayment(t *testing.T, svc *PaymentService, amount, paymentReference string) (Payment, Payment) {
	t.Helper()
	req := bankPaymentRequest()
	req.EntryReference = clearTestBank
	req.Amount = amount
	req.PaymentReference = paymentReference
	created := recordPayment(t, svc, req)
	cleared, err := svc.Clear(t.Context(), paymentTestReader(), paymentTestRequest, created.Reference)
	if err != nil {
		t.Fatalf("clear payment: %v", err)
	}
	return created, cleared
}

func clearTestEvidence(t *testing.T, st *Store) []clearEvidenceRow {
	t.Helper()
	rows, err := st.Query(t.Context(), `SELECT
		coalesce(data->>'payment_reference', ''), coalesce(data->>'amount', ''),
		coalesce(data->>'value_date', ''), coalesce(data->>'currency', ''),
		coalesce(data->'target'->>'liability_reference', ''),
		coalesce(data->'target'->>'registration_reference', ''),
		coalesce(data->'target'->>'tax_type', ''),
		coalesce(data->'target'->>'purpose', ''),
		coalesce(data->'target'->>'revenue_code', ''),
		coalesce(data->>'bank_entry_reference', ''),
		coalesce((data->>'schema_version')::int, 0),
		data ? 'target'
		FROM payments.outbox WHERE event_type = $1 ORDER BY sequence`, PaymentClearedType)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []clearEvidenceRow
	for rows.Next() {
		var row clearEvidenceRow
		if err := rows.Scan(&row.Reference, &row.Amount, &row.ValueDate, &row.Currency,
			&row.Liability, &row.Registration, &row.TaxType,
			&row.Purpose, &row.RevenueCode, &row.BankEntry, &row.SchemaVersion, &row.HasTarget); err != nil {
			t.Fatal(err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func clearTestInstructionRefs(t *testing.T, st *Store) []string {
	t.Helper()
	rows, err := st.Query(t.Context(), `SELECT reference FROM payments.instruction
		WHERE message = $1 ORDER BY id`, ActionPaymentCleared)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var ref string
		if err := rows.Scan(&ref); err != nil {
			t.Fatal(err)
		}
		out = append(out, ref)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func assertClearTestStored(t *testing.T, st *Store, reference string, revision int, payRef string) {
	t.Helper()
	var state, storedRef string
	var storedRevision int
	err := st.QueryRow(t.Context(), `SELECT state, revision, coalesce(payment_reference, '')
		FROM payments.payment WHERE reference = $1`, reference).Scan(&state, &storedRevision, &storedRef)
	if err != nil || state != PaymentStateCleared || storedRevision != revision || storedRef != payRef {
		t.Fatalf("stored payment = %s/%d/%s err=%v", state, storedRevision, storedRef, err)
	}
}

func assertClearTestHistory(t *testing.T, st *Store, reference, previous string) {
	t.Helper()
	var count int
	err := st.QueryRow(t.Context(), `SELECT count(*) FROM history_record
		WHERE target_kind = 'payment' AND target = $1 AND action = 'payment_cleared'
		AND coalesce(previous_state, '') = $2 AND next_state = 'cleared'`,
		reference, previous).Scan(&count)
	if err != nil || count != 1 {
		t.Fatalf("cleared history rows = %d, want 1, err = %v", count, err)
	}
}

func TestPaymentClearSplitsEvidenceByOrderLines(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	svc, pack := paymentTestService(t, st)
	insertClearTestOrder(t, st, clearTestOrderSpec{
		Reference: clearTestPayRef, Kind: PaymentOrderKindComposed, Account: clearTestAccount,
		Registration: clearTestRegistration, TaxType: clearTestTaxType,
		Currency: pack.Currency, AmountMinor: 100000,
		Lines: []clearTestLineSpec{
			{Liability: clearTestLiability, Account: clearTestAccount, Registration: clearTestRegistration,
				TaxType: clearTestTaxType, AmountMinor: 70000},
			{Liability: clearTestSecond, Account: "ACC-2", Registration: "REG-2",
				TaxType: "income_tax", AmountMinor: 30000},
		},
	})
	created, cleared := clearTestPayment(t, svc, "1000.00", clearTestPayRef)
	if created.State != PaymentStateReceived || created.PaymentReference != clearTestPayRef ||
		cleared.State != PaymentStateCleared || cleared.Revision != 2 ||
		cleared.Reference != created.Reference || cleared.PaymentReference != clearTestPayRef {
		t.Fatalf("created = %+v, cleared = %+v", created, cleared)
	}
	evidence := clearTestEvidence(t, st)
	assertLineEvidence(t, created, cleared, evidence)
	if got := clearTestInstructionRefs(t, st); !reflect.DeepEqual(got,
		[]string{created.Reference + "-1", created.Reference + "-2"}) {
		t.Fatalf("instruction refs = %v", got)
	}
	assertClearTestStored(t, st, created.Reference, 2, clearTestPayRef)
	assertClearTestHistory(t, st, created.Reference, PaymentStateReceived)
	again, err := svc.Clear(t.Context(), paymentTestReader(), paymentTestRequest, created.Reference)
	if err != nil || !reflect.DeepEqual(again, cleared) {
		t.Fatalf("repeat clear = %+v, %v; want %+v", again, err, cleared)
	}
	if len(clearTestEvidence(t, st)) != 2 || len(clearTestInstructionRefs(t, st)) != 2 {
		t.Fatal("repeat clearance sent another message")
	}
	assertClearTestHistory(t, st, created.Reference, PaymentStateReceived)
}

func assertLineEvidence(t *testing.T, created, cleared Payment, evidence []clearEvidenceRow) {
	t.Helper()
	if len(evidence) != 2 {
		t.Fatalf("evidence = %+v", evidence)
	}
	wantRefs := []string{created.Reference + "-1", created.Reference + "-2"}
	wantAmounts := []string{"700.00", "300.00"}
	wantLiabilities := []string{clearTestLiability, clearTestSecond}
	wantRegs := []string{clearTestRegistration, "REG-2"}
	total := int64(0)
	for i, row := range evidence {
		money, err := svcMoney(row.Amount)
		if err != nil {
			t.Fatal(err)
		}
		total += money
		if row.Reference != wantRefs[i] || row.Amount != wantAmounts[i] ||
			row.ValueDate != created.ValueOn || row.Currency != created.Currency ||
			row.Liability != wantLiabilities[i] || row.Registration != wantRegs[i] ||
			row.SchemaVersion != 2 || row.BankEntry != created.EntryReference ||
			!row.HasTarget || row.Purpose != "" || row.RevenueCode != "" {
			t.Fatalf("evidence %d = %+v", i, row)
		}
	}
	if total != 100000 || cleared.Amount != "1000.00" {
		t.Fatalf("evidence total = %d", total)
	}
}

func svcMoney(raw string) (int64, error) {
	_, minor, err := domain.ParseMoneyInput(raw, 2)
	return minor, err
}

func TestPaymentClearUnknownOrderIsUntargeted(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	svc, _ := paymentTestService(t, st)
	created, cleared := clearTestPayment(t, svc, paymentTestAmount, "PMT-404")
	if cleared.State != PaymentStateCleared || cleared.Revision != 2 {
		t.Fatalf("cleared = %+v", cleared)
	}
	evidence := clearTestEvidence(t, st)
	if len(evidence) != 1 || evidence[0].Reference != created.Reference+"-1" ||
		evidence[0].Amount != paymentTestAmount || evidence[0].ValueDate != created.ValueOn ||
		evidence[0].HasTarget || evidence[0].Liability != "" || evidence[0].Purpose != "" {
		t.Fatalf("evidence = %+v", evidence)
	}
	if refs := clearTestInstructionRefs(t, st); !reflect.DeepEqual(refs, []string{created.Reference + "-1"}) {
		t.Fatalf("instruction refs = %v", refs)
	}
	assertClearTestStored(t, st, created.Reference, 2, "PMT-404")
	assertClearTestHistory(t, st, created.Reference, PaymentStateReceived)
}

func TestPaymentClearWithoutPaymentReferenceIsUntargeted(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	svc, _ := paymentTestService(t, st)
	created, cleared := clearTestPayment(t, svc, paymentTestAmount, "")
	if cleared.State != PaymentStateCleared || len(clearTestEvidence(t, st)) != 1 {
		t.Fatalf("cleared = %+v evidence=%+v", cleared, clearTestEvidence(t, st))
	}
	assertClearTestStored(t, st, created.Reference, 2, "")
}

func TestPaymentClearOverpaymentNamesLiabilityAndAccount(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	svc, pack := paymentTestService(t, st)
	insertClearTestOrder(t, st, clearTestOrderSpec{
		Reference: clearTestPayRef, Kind: PaymentOrderKindLiability,
		Liability: clearTestLiability, Account: clearTestAccount,
		Registration: clearTestRegistration, TaxType: clearTestTaxType,
		Currency: pack.Currency, AmountMinor: 120000,
	})
	created, _ := clearTestPayment(t, svc, "1300.00", clearTestPayRef)
	evidence := clearTestEvidence(t, st)
	if len(evidence) != 2 {
		t.Fatalf("evidence = %+v", evidence)
	}
	liabilityPart, accountPart := evidence[0], evidence[1]
	if liabilityPart.Reference != created.Reference+"-1" || liabilityPart.Amount != "1200.00" ||
		liabilityPart.Liability != clearTestLiability ||
		liabilityPart.Registration != clearTestRegistration || liabilityPart.TaxType != clearTestTaxType {
		t.Fatalf("liability part = %+v", liabilityPart)
	}
	if accountPart.Reference != created.Reference+"-2" || accountPart.Amount != "100.00" ||
		accountPart.Liability != "" || accountPart.Registration != clearTestRegistration ||
		accountPart.TaxType != clearTestTaxType || !accountPart.HasTarget {
		t.Fatalf("account part = %+v", accountPart)
	}
	if refs := clearTestInstructionRefs(t, st); len(refs) != 2 {
		t.Fatalf("instruction refs = %v", refs)
	}
}

func TestPaymentRecordClearedInOneStep(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	svc, _ := paymentTestService(t, st)
	req := bankPaymentRequest()
	req.EntryReference = clearTestBank
	req.Amount = "1000.00"
	req.PaymentReference = clearTestPayRef
	req.Cleared = true
	created, err := svc.Record(t.Context(), paymentTestActor(), paymentTestRequest, req)
	if err != nil || created.State != PaymentStateCleared || created.Revision != 1 ||
		created.PaymentReference != clearTestPayRef {
		t.Fatalf("created = %+v, %v", created, err)
	}
	evidence := clearTestEvidence(t, st)
	if len(evidence) != 1 || evidence[0].Reference != created.Reference+"-1" ||
		evidence[0].Amount != "1000.00" || evidence[0].ValueDate != created.ValueOn ||
		evidence[0].HasTarget {
		t.Fatalf("evidence = %+v", evidence)
	}
	assertClearTestStored(t, st, created.Reference, 1, clearTestPayRef)
	assertClearTestHistory(t, st, created.Reference, "")
	if got := paymentCount(t, st, `SELECT count(*) FROM history_record
		WHERE target = $1 AND action = 'payment_received'`, created.Reference); got != 0 {
		t.Fatalf("received history rows = %d", got)
	}
	again, err := svc.Record(t.Context(), paymentTestActor(), paymentTestRequest, req)
	if err != nil || !reflect.DeepEqual(again, created) || len(clearTestEvidence(t, st)) != 1 {
		t.Fatalf("replayed record = %+v, %v", again, err)
	}
}

func TestPaymentRecordClearedClearsExistingReceived(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	svc, _ := paymentTestService(t, st)
	req := bankPaymentRequest()
	req.EntryReference = clearTestBank
	received := recordPayment(t, svc, req)
	req.Cleared = true
	cleared, err := svc.Record(t.Context(), paymentTestActor(), paymentTestRequest, req)
	if err != nil || cleared.State != PaymentStateCleared || cleared.Revision != 2 ||
		cleared.Reference != received.Reference || len(clearTestEvidence(t, st)) != 1 {
		t.Fatalf("cleared = %+v, %v", cleared, err)
	}
	assertClearTestHistory(t, st, received.Reference, PaymentStateReceived)
	again, err := svc.Record(t.Context(), paymentTestActor(), paymentTestRequest, req)
	if err != nil || !reflect.DeepEqual(again, cleared) || len(clearTestEvidence(t, st)) != 1 {
		t.Fatalf("replayed clear = %+v, %v", again, err)
	}
}

func TestPaymentClearRefusalsAndErrors(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	svc, _ := paymentTestService(t, st)
	if _, err := svc.Clear(t.Context(), paymentTestReader(), paymentTestRequest, "missing"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing clear = %v", err)
	}
	if _, err := svc.Clear(t.Context(), paymentTestReader(), paymentTestRequest, " "); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("blank clear = %v", err)
	}
	var unavailable *PaymentService
	if _, err := unavailable.Clear(t.Context(), paymentTestReader(), paymentTestRequest, "any"); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("unavailable clear = %v", err)
	}
}

func TestPaymentClearStoredEvidenceErrors(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	svc, _ := paymentTestService(t, st)
	err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		row := storedPayment{
			Reference: "payment-bad", Channel: "", BankAccount: paymentTestBank,
			ValueOn: paymentTestDay, AmountMinor: 100, Currency: testPackCurrency(), FractionalDigits: 2,
		}
		_, err := svc.sendClearedEvidence(ctx, tx, row, time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC), "")
		return err
	})
	if err == nil {
		t.Fatal("invalid evidence payload accepted")
	}
}

func testPackCurrency() string { return clearTestCurrency }

func TestPaymentClearConflictingInstructionRollsBack(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	svc, _ := paymentTestService(t, st)
	created := recordPayment(t, svc, bankPaymentRequest())
	ref := created.Reference + "-1"
	payload, issues := BuildPaymentCleared(Message{
		Message: ActionPaymentCleared,
		Evidence: Evidence{
			PaymentReference: ref, Amount: "1.00", Currency: created.Currency,
			ValueDate: created.ValueOn, Channel: created.Channel, BankAccount: created.BankAccount,
		},
	}, 2)
	if len(issues) != 0 {
		t.Fatalf("payload issues = %+v", issues)
	}
	err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := AppendInstruction(ctx, tx, time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC),
			InstructionRequest{Message: ActionPaymentCleared, Reference: ref, Payload: payload})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Clear(t.Context(), paymentTestReader(), paymentTestRequest, created.Reference); err == nil {
		t.Fatal("conflicting instruction reference accepted")
	}
	assertClearTestStoredUnchanged(t, st, created.Reference)
}

func assertClearTestStoredUnchanged(t *testing.T, st *Store, reference string) {
	t.Helper()
	var state string
	if err := st.QueryRow(t.Context(), `SELECT state FROM payments.payment WHERE reference = $1`,
		reference).Scan(&state); err != nil || state != PaymentStateReceived {
		t.Fatalf("state after rollback = %s, err=%v", state, err)
	}
}

func TestPaymentClearPaymentViewErrors(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	svc, _ := paymentTestService(t, st)
	for _, state := range []string{PaymentStateReceived, PaymentStateCleared} {
		err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
			_, err := svc.clearPaymentTx(ctx, tx, storedPayment{
				Reference: "payment-bad", State: state, Currency: "",
			}, clearCommand{now: time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)})
			return err
		})
		if err == nil {
			t.Fatalf("invalid %s payment rendered", state)
		}
	}
}

func TestPaymentClearStoredUpdateErrors(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return updatePaymentState(ctx, tx, storedPayment{
			Reference: "payment-missing", State: PaymentStateCleared,
			Revision: 2, UpdatedAt: time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC),
		})
	})
	if err == nil {
		t.Fatal("missing payment revision updated")
	}
}

func TestPaymentExistingUseErrors(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	svc, _ := paymentTestService(t, st)
	err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		cmd := paymentCommand{cleared: true, now: time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC),
			value: paymentValue{Channel: paymentTestChannel, BankAccount: paymentTestBank,
				ValueOn: paymentTestDay, PayerReference: paymentTestPayer,
				Currency: clearTestCurrency, AmountMinor: 100, FractionalDigits: 2,
				Identity: paymentIdentity{Kind: paymentIdentityBank, BankAccount: paymentTestBank,
					EntryReference: paymentTestBankRef}}}
		existing := storedPayment{
			Reference: "payment-missing", State: PaymentStateReceived, Channel: paymentTestChannel,
			BankAccount: paymentTestBank, ValueOn: paymentTestDay, AmountMinor: 100,
			Currency: clearTestCurrency, FractionalDigits: 2, PayerReference: paymentTestPayer,
			Part: storedPaymentPart{Kind: paymentIdentityBank, BankAccount: paymentTestBank,
				EntryReference: paymentTestBankRef},
		}
		var result Payment
		return svc.useExistingPayment(ctx, tx, cmd, existing, &result)
	})
	if !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing existing payment = %v", err)
	}
	cmd := paymentCommand{value: paymentValue{
		Channel: paymentTestChannel, BankAccount: paymentTestBank, ValueOn: paymentTestDay,
		PayerReference: paymentTestPayer, Currency: clearTestCurrency, AmountMinor: 100,
		FractionalDigits: 2, Identity: paymentIdentity{Kind: paymentIdentityBank,
			BankAccount: paymentTestBank, EntryReference: paymentTestBankRef},
	}}
	existing := storedPayment{
		Reference: "payment-bad", State: PaymentStateReceived, Channel: paymentTestChannel,
		BankAccount: paymentTestBank, ValueOn: paymentTestDay, AmountMinor: 100,
		Currency: "", FractionalDigits: 2, PayerReference: paymentTestPayer,
		Part: storedPaymentPart{Kind: paymentIdentityBank, BankAccount: paymentTestBank,
			EntryReference: paymentTestBankRef},
	}
	cmd.value.Currency = ""
	err = st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		var result Payment
		return svc.useExistingPayment(ctx, tx, cmd, existing, &result)
	})
	if err == nil || errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("invalid existing payment = %v", err)
	}
}
