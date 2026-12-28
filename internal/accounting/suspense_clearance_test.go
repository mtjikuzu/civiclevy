package accounting

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

const (
	clearanceValueDate = "2026-03-10"
	clearanceClearedOn = "2026-04-02"
	clearanceVoucher   = "27SC000001"
)

type suspenseClearanceFixture struct {
	requestFixture
	fx       acctest.Fixtures
	store    *Store
	service  *Service
	chart    http.Handler
	item     string
	account  string
	approver auth.Principal
}

func newSuspenseClearanceFixture(t *testing.T) suspenseClearanceFixture {
	t.Helper()
	ctx := t.Context()
	at := time.Date(2026, 4, 2, 12, 0, 0, 0, time.UTC)
	c := clock.NewFixedClock(at)
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	fx := acctest.New(t)
	fx.Pack, fx.Clock = pack, c
	st := accountStore(t)
	if err := st.ApplyRuntimeGrants(ctx); err != nil {
		t.Fatal(err)
	}
	if err := LoadChart(ctx, st, pack.Accounting.Chart); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Exec(ctx, `INSERT INTO registration_view
		(registration_reference,tax_type,taxpayer_reference,office,registration_status,tax_type_status,registry_revision)
		VALUES ($1,'vat',$2,'A','active','active',1)`, fx.Registration, fx.Taxpayer); err != nil {
		t.Fatal(err)
	}
	hasRule := func(kind string) bool {
		_, err := pack.ResolvePostingRule(countrypack.PostingKey{Kind: kind}, pack.ValidFrom)
		return err == nil
	}
	handlers := append(ReceiptHandlers(st, c, pack, nil), AllocationHandler())
	handlers = append(handlers, AssessmentHandlers(pack, c)...)
	handlers = append(handlers, ChargeHandlers(pack, c)...)
	svc, err := NewService(hasRule, handlers...)
	if err != nil {
		t.Fatal(err)
	}
	var account string
	err = st.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		opened, err := FindOrOpenAccount(ctx, tx, pack, AccountKey{Registration: fx.Registration, TaxType: "vat", Currency: pack.Currency}, fx.Taxpayer)
		account = opened.Reference
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	payment := fx.ClearedPayment("PAY-12", 12500)
	delete(payment, "target")
	payment["value_date"] = clearanceValueDate
	if err := svc.ReceivePayment(ctx, paymentcontract.Source, "evt-suspense", handoffJSON(t, payment)); err != nil {
		t.Fatal(err)
	}
	var item string
	if err := st.QueryRow(ctx, `SELECT suspense_reference FROM suspense_item`).Scan(&item); err != nil {
		t.Fatal(err)
	}
	requests := NewRequests(st, pack, c)
	handler, err := requests.OfficerHandler()
	if err != nil {
		t.Fatal(err)
	}
	return suspenseClearanceFixture{
		requestFixture: requestFixture{service: requests, handler: handler, maker: checker("maker", officer)},
		fx:             fx, store: st, service: svc, chart: NewChartHandler(st, pack, audit.NewWriter(c)),
		item: item, account: account, approver: checker("approver", supervisorRole),
	}
}

func (f suspenseClearanceFixture) clearancePath() string {
	return strings.Replace(SuspenseClearancesPath, "{item}", f.item, 1)
}

func (f suspenseClearanceFixture) saveClearance(t *testing.T, account string) Request {
	t.Helper()
	raw := f.call(t, f.maker, f.clearancePath(), fmt.Sprintf(`{"account_reference":%q}`, account), 200, "")
	var draft Request
	if err := json.Unmarshal([]byte(raw), &draft); err != nil || draft.Kind != suspenseClearanceKind ||
		draft.State != draftState || draft.Revision != 1 || draft.Amount != "125.00" {
		t.Fatalf("clearance draft = %s, %v", raw, err)
	}
	return draft
}

func (f suspenseClearanceFixture) submit(t *testing.T, path, body string) string {
	t.Helper()
	return f.call(t, f.maker, path+submitPath, body, 200, "")
}

func (f suspenseClearanceFixture) itemState(t *testing.T) (string, int) {
	t.Helper()
	var item suspenseItem
	suspenseRead(t, f.chart, "/"+f.item, http.StatusOK, &item)
	return item.State, item.Revision
}

func (f suspenseClearanceFixture) postDebtAndInterest(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	intake := HandoffIntake{Pack: f.fx.Pack, Clock: f.fx.Clock}
	raw := handoffJSON(t, f.fx.Handoff("DEBT", 10000))
	var result HandoffResult
	err := f.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		result, err = intake.Apply(ctx, tx, raw, f.service.PostAssessment)
		return err
	})
	if err != nil || result.Refusal != "" || result.JournalID == 0 {
		t.Fatalf("assessment = %+v, %v", result, err)
	}
	var liability string
	if err := f.store.QueryRow(ctx, `SELECT liability_reference FROM liability`).Scan(&liability); err != nil {
		t.Fatal(err)
	}
	err = f.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		id, err := f.service.PostCharge(ctx, tx, ChargeRequest{
			LiabilityReference: liability, Component: "INTRES",
			CoversFrom: "2026-02-01", CoversTo: clearanceClearedOn,
			Basis: chargeMoney(t, f.fx.Pack, 10000), Due: chargeMoney(t, f.fx.Pack, 250),
		})
		if err == nil && id == 0 {
			return fmt.Errorf("no interest charge posted")
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestJL7SuspenseClearanceUsesBankDayAndQueuesRecalculation(t *testing.T) {
	t.Parallel()
	f := newSuspenseClearanceFixture(t)
	f.postDebtAndInterest(t)
	ctx := t.Context()
	draft := f.saveClearance(t, f.account)
	if draft.Taxpayer != f.fx.Taxpayer {
		t.Fatalf("draft taxpayer = %q", draft.Taxpayer)
	}
	path := RequestsPath + draft.Reference
	raw := f.submit(t, path, revOne)
	var submitted Request
	if err := json.Unmarshal([]byte(raw), &submitted); err != nil || submitted.State != pendingState ||
		submitted.Revision != 2 || submitted.VoucherNumber != clearanceVoucher || submitted.Taxpayer != f.fx.Taxpayer {
		t.Fatalf("submitted = %s, %v", raw, err)
	}
	if state, revision := f.itemState(t); state != clearancePendingState || revision != 2 {
		t.Fatalf("submitted item = %s revision %d", state, revision)
	}
	raw = f.call(t, f.approver, path+decisionPath, approveTwo, 200, "")
	var completed Request
	if err := json.Unmarshal([]byte(raw), &completed); err != nil || completed.State != completedState ||
		completed.Revision != 4 || completed.VoucherNumber != clearanceVoucher {
		t.Fatalf("completed = %s, %v", raw, err)
	}
	if state, revision := f.itemState(t); state != suspenseClearedState || revision != 3 {
		t.Fatalf("cleared item = %s revision %d", state, revision)
	}
	var queue []suspenseItem
	suspenseRead(t, f.chart, "", http.StatusOK, &queue)
	if len(queue) != 0 {
		t.Fatalf("queue after clearance = %+v", queue)
	}

	var itemState, receiptState, receiptReference, creditOrigin, creditReference, effectiveOn, accountReference string
	var itemRevision, receiptRevision, creditID int64
	err := f.store.QueryRow(ctx, `SELECT i.state,i.revision,r.state,r.revision,r.receipt_reference,
		r.credit_id,c.origin,c.origin_reference,c.effective_on::text,a.account_reference
		FROM suspense_item i JOIN receipt r ON r.id=i.receipt_id
		JOIN credit c ON c.id=r.credit_id JOIN taxpayer_account a ON a.id=c.account_id
		WHERE i.suspense_reference=$1`, f.item).Scan(
		&itemState, &itemRevision, &receiptState, &receiptRevision, &receiptReference,
		&creditID, &creditOrigin, &creditReference, &effectiveOn, &accountReference)
	if err != nil || itemState != suspenseClearedState || itemRevision != 3 || receiptState != "applied" ||
		receiptRevision != 2 || receiptReference == "" || creditOrigin != suspenseClearanceKind ||
		creditReference != f.item || effectiveOn != clearanceValueDate || accountReference != f.account {
		t.Fatalf("cleared receipt/credit = %s/%d %s/%d %s credit %d %s %s %s %s, %v",
			itemState, itemRevision, receiptState, receiptRevision, receiptReference, creditID,
			creditOrigin, creditReference, effectiveOn, accountReference, err)
	}
	f.checkClearanceJournal(t, draft.Reference, creditID)
	f.checkRecalculation(t)
	f.checkClearedEvent(t, receiptReference)
}

func (f suspenseClearanceFixture) checkClearanceJournal(t *testing.T, requestReference string, creditID int64) {
	t.Helper()
	ctx := t.Context()
	var journal, recordedAt string
	var journalID int64
	var recorded time.Time
	err := f.store.QueryRow(ctx, `SELECT id,journal_reference,recorded_at
		FROM ledger_journal WHERE voucher_number=$1`, clearanceVoucher).Scan(&journalID, &journal, &recorded)
	recordedAt = recorded.UTC().Format(time.RFC3339Nano)
	if err != nil || journal == "" || recordedAt == "" {
		t.Fatalf("clearance journal = %s %s, %v", journal, recordedAt, err)
	}
	var ok bool
	err = f.store.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM ledger_entry WHERE journal_id=$1 AND kind='suspense_clearance'
			AND source=$2 AND business_reference=$3 AND effective_on=$4::text::date)=1
		AND (SELECT count(*) FROM ledger_line l JOIN ledger_entry e ON e.id=l.entry_id
			WHERE e.journal_id=$1 AND e.kind='suspense_clearance'
			  AND l.side='debit' AND l.ledger_account='2200' AND l.account_id IS NULL AND l.amount_minor=12500)=1
		AND (SELECT count(*) FROM ledger_line l JOIN ledger_entry e ON e.id=l.entry_id
			JOIN credit c ON c.id=l.credit_id
			WHERE e.journal_id=$1 AND e.kind='suspense_clearance' AND l.credit_id=c.id
			  AND l.side='credit' AND l.ledger_account='2100' AND l.account_id=c.account_id
			  AND l.amount_minor=12500 AND l.credit_id=$5)=1
		AND (SELECT count(*) FROM allocation a JOIN ledger_entry e ON e.id=a.entry_id
			WHERE e.journal_id=$1 AND a.credit_id=$5)=2
		AND (SELECT sum(a.amount_minor) FROM allocation a JOIN ledger_entry e ON e.id=a.entry_id
			WHERE e.journal_id=$1 AND a.credit_id=$5)=10250
		AND (SELECT bool_and(e.effective_on=$4::text::date) FROM allocation a JOIN ledger_entry e ON e.id=a.entry_id
			WHERE e.journal_id=$1 AND a.credit_id=$5)
		AND (SELECT l.settlement='settled' FROM liability l JOIN allocation a ON a.liability_id=l.id
			JOIN ledger_entry e ON e.id=a.entry_id WHERE e.journal_id=$1 LIMIT 1)
		AND (SELECT granted_minor=12500 AND spent_minor=10250 FROM credit_balance WHERE credit_id=$5)`,
		journalID, accountingSource, requestReference, clearanceValueDate, creditID).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("clearance journal lines and allocation = %v, %v", ok, err)
	}
	checkLiabilityProjection(t, f.store)
}

func (f suspenseClearanceFixture) checkRecalculation(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	var recorded time.Time
	if err := f.store.QueryRow(ctx, `SELECT recorded_at FROM ledger_journal WHERE voucher_number=$1`, clearanceVoucher).Scan(&recorded); err != nil {
		t.Fatal(err)
	}
	var count int
	var fromDay, cause string
	var queued time.Time
	var open bool
	err := f.store.QueryRow(ctx, `SELECT count(*), max(r.from_day::text), max(r.cause), max(r.queued_at),
		coalesce(bool_and(r.done_at IS NULL),false)
		FROM recalculation r JOIN liability l ON l.id=r.liability_id
		WHERE l.account_id=(SELECT id FROM taxpayer_account WHERE account_reference=$1)`, f.account).
		Scan(&count, &fromDay, &cause, &queued, &open)
	if err != nil || count != 1 || fromDay != clearanceValueDate || cause != suspenseClearanceKind ||
		!queued.Equal(recorded) || !open {
		t.Fatalf("recalculation = count %d %s %s %v open=%v, %v", count, fromDay, cause, queued, open, err)
	}
}

func (f suspenseClearanceFixture) checkClearedEvent(t *testing.T, receiptReference string) {
	t.Helper()
	ctx := t.Context()
	var envelope []byte
	var subject string
	var revision int
	err := f.store.QueryRow(ctx, `SELECT subject,revision,envelope FROM accounting.outbox WHERE event_type=$1`,
		"io.civiclevy.accounting.suspense_cleared").Scan(&subject, &revision, &envelope)
	if err != nil || subject != f.item || revision != 3 {
		t.Fatalf("suspense_cleared event = %s r%d, %v", subject, revision, err)
	}
	var event struct {
		SpecVersion string          `json:"specversion"`
		Type        string          `json:"type"`
		Source      string          `json:"source"`
		Subject     string          `json:"subject"`
		Data        json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(envelope, &event); err != nil || event.SpecVersion != "1.0" ||
		event.Type != "io.civiclevy.accounting.suspense_cleared" || event.Source != accountingSource ||
		event.Subject != f.item {
		t.Fatalf("event envelope = %s, %v", envelope, err)
	}
	var data SuspenseCleared
	if err := json.Unmarshal(event.Data, &data); err != nil ||
		data.SchemaID != "SuspenseCleared" || data.SchemaVersion != 1 ||
		data.SuspenseReference != f.item || data.AccountReference != f.account ||
		data.JournalReference == "" || receiptReference == "" {
		t.Fatalf("event data = %+v, %v", data, err)
	}
	var allocated accountingEvent[PaymentAllocated]
	err = f.store.QueryRow(ctx, `SELECT envelope FROM accounting.outbox WHERE event_type=$1`,
		paymentAllocatedEventType).Scan(&allocated)
	wantAllocations := []PaymentAllocation{
		{LiabilityReference: "LIAB-1", Component: "INTRES", Amount: "2.50"},
		{LiabilityReference: "LIAB-1", Component: "TAXLB", Amount: "100.00"},
	}
	if err != nil || allocated.Subject != "PAY-12" || allocated.Revision != 2 ||
		allocated.Data.PaymentReference != "PAY-12" || allocated.Data.AccountReference != f.account ||
		allocated.Data.UnspentCredit != "22.50" || !slices.Equal(allocated.Data.Allocations, wantAllocations) {
		t.Fatalf("payment_allocated event = %+v, %v", allocated, err)
	}
	var histories []string
	err = f.store.QueryRow(ctx, `SELECT array_agg(action ORDER BY id) FROM core.history_record
		WHERE target_kind='suspense_item' AND target=$1`, f.item).Scan(&histories)
	if err != nil || strings.Join(histories, ",") != "suspense_opened,suspense_clearance_requested,suspense_cleared" {
		t.Fatalf("suspense history = %v, %v", histories, err)
	}
}

func TestSuspenseClearanceRejectedAndCancelledReturnsUnallocated(t *testing.T) {
	t.Parallel()
	f := newSuspenseClearanceFixture(t)
	draft := f.saveClearance(t, f.account)
	path := RequestsPath + draft.Reference
	f.submit(t, path, revOne)
	if state, _ := f.itemState(t); state != clearancePendingState {
		t.Fatalf("submitted item = %s", state)
	}
	raw := f.call(t, f.approver, path+decisionPath, `{"revision":2,"decision":"reject","reason":"Wrong account"}`, 200, "")
	var rejected Request
	if err := json.Unmarshal([]byte(raw), &rejected); err != nil || rejected.State != rejectedState || rejected.Revision != 3 {
		t.Fatalf("rejected = %s, %v", raw, err)
	}
	if state, revision := f.itemState(t); state != suspenseUnallocated || revision != 3 {
		t.Fatalf("rejected item = %s revision %d", state, revision)
	}
	var queue []suspenseItem
	suspenseRead(t, f.chart, "", http.StatusOK, &queue)
	if len(queue) != 1 || queue[0].SuspenseReference != f.item || queue[0].State != suspenseUnallocated {
		t.Fatalf("queue after rejection = %+v", queue)
	}

	again := f.saveClearance(t, f.account)
	againPath := RequestsPath + again.Reference
	raw = f.submit(t, againPath, revOne)
	var resubmitted Request
	if err := json.Unmarshal([]byte(raw), &resubmitted); err != nil || resubmitted.VoucherNumber != "27SC000002" {
		t.Fatalf("second clearance = %s, %v", raw, err)
	}
	f.call(t, f.approver, againPath+decisionPath, `{"revision":2,"decision":"send_back","reason":"Check evidence"}`, 200, "")
	if state, revision := f.itemState(t); state != clearancePendingState || revision != 4 {
		t.Fatalf("returned item = %s revision %d", state, revision)
	}
	f.call(t, f.maker, againPath+cancelPath, `{"revision":3}`, 200, "")
	if state, revision := f.itemState(t); state != suspenseUnallocated || revision != 5 {
		t.Fatalf("cancelled item = %s revision %d", state, revision)
	}
}

func TestSuspenseClearanceRefusesPendingItemAndUnknownAccount(t *testing.T) {
	t.Parallel()
	f := newSuspenseClearanceFixture(t)
	for _, account := range []string{"ACC-999", ""} {
		draft := f.saveClearance(t, account)
		path := RequestsPath + draft.Reference
		rec := f.serve(t, f.maker, path+submitPath, revOne)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("unknown account %q = %d %s", account, rec.Code, rec.Body)
		}
		var problem api.Problem
		if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil || len(problem.Errors) != 1 ||
			problem.Errors[0].Pointer != "/account_reference" || problem.Errors[0].Reason != "account_unknown" {
			t.Fatalf("unknown account problem = %s, %v", rec.Body, err)
		}
		if state, revision := f.itemState(t); state != suspenseUnallocated || revision != 1 {
			t.Fatalf("failed submission moved item to %s revision %d", state, revision)
		}
		f.call(t, f.maker, path+cancelPath, revOne, 200, "")
	}
	first := f.saveClearance(t, f.account)
	firstPath := RequestsPath + first.Reference
	f.submit(t, firstPath, revOne)
	second := f.saveClearance(t, f.account)
	secondPath := RequestsPath + second.Reference
	got := f.call(t, f.maker, secondPath+submitPath, revOne, 409, string(domain.ReasonSuspenseNotUnallocated))
	if !strings.Contains(got, `"pointer":"/state"`) {
		t.Fatal(got)
	}
	if state, revision := f.itemState(t); state != clearancePendingState || revision != 2 {
		t.Fatalf("pending item = %s revision %d", state, revision)
	}
	var pending Request
	raw := f.call(t, f.maker, firstPath, "", 200, "")
	if err := json.Unmarshal([]byte(raw), &pending); err != nil || pending.State != pendingState || pending.Revision != 2 {
		t.Fatalf("first clearance = %s, %v", raw, err)
	}
}

func TestSuspenseClearanceCorrectionResubmitsAndCompletes(t *testing.T) {
	t.Parallel()
	f := newSuspenseClearanceFixture(t)
	draft := f.saveClearance(t, f.account)
	path := RequestsPath + draft.Reference
	f.submit(t, path, revOne)
	f.call(t, f.approver, path+decisionPath, `{"revision":2,"decision":"send_back","reason":"Confirm account"}`, 200, "")
	edit := fmt.Sprintf(`{"account_reference":%q,"request_reference":%q,"revision":3}`, f.account, draft.Reference)
	raw := f.call(t, f.maker, f.clearancePath(), edit, 200, "")
	var edited Request
	if err := json.Unmarshal([]byte(raw), &edited); err != nil || edited.State != sentBackState ||
		edited.Revision != 4 || edited.Amount != "125.00" {
		t.Fatalf("edited clearance = %s, %v", raw, err)
	}
	raw = f.submit(t, path, `{"revision":4}`)
	var resubmitted Request
	if err := json.Unmarshal([]byte(raw), &resubmitted); err != nil || resubmitted.State != pendingState ||
		resubmitted.Revision != 5 || resubmitted.VoucherNumber != clearanceVoucher {
		t.Fatalf("resubmitted clearance = %s, %v", raw, err)
	}
	raw = f.call(t, checker("second-approver", supervisorRole), path+decisionPath, `{"revision":5,"decision":"approve"}`, 200, "")
	var completed Request
	if err := json.Unmarshal([]byte(raw), &completed); err != nil || completed.State != completedState ||
		completed.Revision != 7 || completed.VoucherNumber != clearanceVoucher {
		t.Fatalf("completed corrected clearance = %s, %v", raw, err)
	}
	if state, revision := f.itemState(t); state != suspenseClearedState || revision != 3 {
		t.Fatalf("corrected item = %s revision %d", state, revision)
	}
	var credit int
	err := f.store.QueryRow(t.Context(), `SELECT count(*) FROM credit WHERE origin=$1 AND origin_reference=$2
		AND effective_on=$3::text::date`, suspenseClearanceKind, f.item, clearanceValueDate).Scan(&credit)
	if err != nil || credit != 1 {
		t.Fatalf("corrected credit = %d, %v", credit, err)
	}
}

func TestSuspenseClearanceDoesNotQueueUnchargedLiability(t *testing.T) {
	t.Parallel()
	f := newSuspenseClearanceFixture(t)
	var eligibility int64
	if err := f.store.QueryRow(t.Context(), `SELECT count(*) FROM charge`).Scan(&eligibility); err != nil || eligibility != 0 {
		t.Fatalf("expected no charges, got %d, %v", eligibility, err)
	}
	draft := f.saveClearance(t, f.account)
	path := RequestsPath + draft.Reference
	f.submit(t, path, revOne)
	f.call(t, f.approver, path+decisionPath, approveTwo, 200, "")
	var queued int64
	if err := f.store.QueryRow(t.Context(), `SELECT count(*) FROM recalculation`).Scan(&queued); err != nil || queued != 0 {
		t.Fatalf("recalculation without charges = %d, %v", queued, err)
	}
}

func TestSuspenseClearanceRouteValidationAndDraftGuards(t *testing.T) {
	t.Parallel()
	f := newSuspenseClearanceFixture(t)
	ctx := t.Context()
	path := f.clearancePath()
	f.call(t, f.maker, path, `{`, 400, "")
	f.call(t, f.maker, path, `{"revision":1}`, 422, "invalid")
	f.call(t, f.maker, path, `{"request_reference":"AR-1"}`, 422, "invalid")
	f.call(t, f.maker, path, `{"account_reference":"ACC-1","unknown":true}`, 400, "")
	f.call(t, f.maker, strings.Replace(SuspenseClearancesPath, "{item}", "SUS-404", 1),
		fmt.Sprintf(`{"account_reference":%q}`, f.account), 404, "")

	f.key = "clearance-draft"
	draft := f.saveClearance(t, f.account)
	if replay := f.saveClearance(t, f.account); replay.Reference != draft.Reference {
		t.Fatal("keyed draft replay created another request")
	}
	f.key = ""
	edit := fmt.Sprintf(`{"account_reference":%q,"request_reference":"AR-404","revision":1}`, f.account)
	f.call(t, f.maker, path, edit, 404, "")

	other := f.fx.ClearedPayment("PAY-13", 100)
	delete(other, "target")
	other["value_date"] = clearanceValueDate
	if err := f.service.ReceivePayment(ctx, paymentcontract.Source, "evt-other", handoffJSON(t, other)); err != nil {
		t.Fatal(err)
	}
	var second string
	if err := f.store.QueryRow(ctx, `SELECT suspense_reference FROM suspense_item WHERE suspense_reference<>$1`, f.item).Scan(&second); err != nil {
		t.Fatal(err)
	}
	edit = fmt.Sprintf(`{"account_reference":%q,"request_reference":%q,"revision":1}`, f.account, draft.Reference)
	f.call(t, f.maker, strings.Replace(SuspenseClearancesPath, "{item}", second, 1), edit, 404, "")
}

func TestSuspenseClearanceSubmissionRefusesInvalidSavedState(t *testing.T) {
	t.Parallel()
	f := newSuspenseClearanceFixture(t)
	draft := f.saveClearance(t, f.account)
	path := RequestsPath + draft.Reference
	if _, err := f.store.Exec(t.Context(), `UPDATE request
		SET payload = payload || '{"suspense_reference":"SUS-404"}' WHERE request_reference=$1`, draft.Reference); err != nil {
		t.Fatal(err)
	}
	f.call(t, f.maker, path+submitPath, revOne, 404, "")

	other := newSuspenseClearanceFixture(t)
	otherDraft := other.saveClearance(t, other.account)
	otherPath := RequestsPath + otherDraft.Reference
	if _, err := other.store.Exec(t.Context(), `UPDATE request SET amount_minor=1 WHERE request_reference=$1`, otherDraft.Reference); err != nil {
		t.Fatal(err)
	}
	got := other.call(t, other.maker, otherPath+submitPath, revOne, 422, "invalid")
	if !strings.Contains(got, `"pointer":"/amount"`) {
		t.Fatal(got)
	}
}

func TestSuspenseClearanceFinalVoteRechecksTarget(t *testing.T) {
	t.Parallel()
	f := newSuspenseClearanceFixture(t)
	ctx := t.Context()
	draft := f.saveClearance(t, f.account)
	path := RequestsPath + draft.Reference
	f.submit(t, path, revOne)
	if _, err := f.store.Exec(ctx, `UPDATE suspense_item SET state=$2 WHERE suspense_reference=$1`,
		f.item, suspenseUnallocated); err != nil {
		t.Fatal(err)
	}
	f.call(t, f.approver, path+decisionPath, approveTwo, 409, string(domain.ReasonSuspenseNotUnallocated))
	if _, err := f.store.Exec(ctx, `UPDATE suspense_item SET state=$2 WHERE suspense_reference=$1`,
		f.item, clearancePendingState); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Exec(ctx, `UPDATE request
		SET payload = payload || '{"suspense_reference":"SUS-404"}' WHERE request_reference=$1`, draft.Reference); err != nil {
		t.Fatal(err)
	}
	f.call(t, f.approver, path+decisionPath, approveTwo, 404, "")
}

func TestSuspenseClearanceRefusesMalformedInstructions(t *testing.T) {
	t.Parallel()
	f := newSuspenseClearanceFixture(t)
	ctx := t.Context()
	if err := f.requestFixture.service.applySuspenseClearance(ctx, MovementInstruction{}); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("missing posting payload = %v", err)
	}
	err := f.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		c := requestChange{actor: f.maker, correlation: "malformed", suspense: f.item, payload: json.RawMessage(`{`)}
		_, err := f.requestFixture.service.suspenseClearanceDraft(ctx, tx, &c)
		return err
	})
	if err == nil {
		t.Fatal("malformed saved payload accepted")
	}
	err = f.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return f.requestFixture.service.releaseSuspenseClearance(ctx, tx,
			RequestAction{Request: Request{Reference: "AR-0"}}, suspenseClearance{Suspense: "SUS-404"})
	})
	if err != nil {
		t.Fatalf("release missing item = %v", err)
	}
	err = f.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, _, err := loadSuspenseReceipt(ctx, tx, -1)
		return err
	})
	var conflict *domain.Error
	if !errors.As(err, &conflict) || conflict.Code() != domain.CodeConflict || conflict.Reason() != domain.ReasonInvalidState {
		t.Fatalf("missing receipt = %v", err)
	}
	if _, err := f.store.Exec(ctx, `UPDATE suspense_item SET state=$2 WHERE suspense_reference=$1`,
		f.item, clearancePendingState); err != nil {
		t.Fatal(err)
	}
	err = f.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		action := RequestAction{Request: Request{Taxpayer: "TP-OTHER", Amount: "125.00"}, Actor: f.approver, Correlation: "mismatch"}
		_, _, err := f.requestFixture.service.validateClearancePost(ctx, tx, action,
			suspenseClearance{Suspense: f.item, Account: f.account})
		return err
	})
	var issues requestIssues
	if !errors.As(err, &issues) || issues[0].Reason != "account_unknown" {
		t.Fatalf("mismatched taxpayer = %v", err)
	}
	issues = nil
	err = f.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		action := RequestAction{Request: Request{Taxpayer: f.fx.Taxpayer, Amount: "0.01"}, Actor: f.approver, Correlation: "amount"}
		_, _, err := f.requestFixture.service.validateClearancePost(ctx, tx, action,
			suspenseClearance{Suspense: f.item, Account: f.account})
		return err
	})
	if !errors.As(err, &issues) || issues[0].Reason != "invalid" || issues[0].Pointer != "/amount" {
		t.Fatalf("mismatched amount = %v", err)
	}
}
