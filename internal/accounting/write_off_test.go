package accounting

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	writeOffRoute = "/api/v1/liabilities/LIAB-42/write-offs"
	writeOffW1    = "26W1000001"
	writeOffW4    = "26W4000001"
)

func writeOffSetup(t *testing.T, openMinor int64) (requestFixture, postingFixture) {
	t.Helper()
	p := newPostingFixture(t, "allocation", "set_off")
	if _, err := p.store.Exec(t.Context(), "INSERT INTO registration_view VALUES ('reg-1','vat','tp-1','A','active','active',1)"); err != nil {
		t.Fatal(err)
	}
	if openMinor > 0 {
		entry := p.entry("assess-write-off")
		entry.Parts[0].Amount = chargeMoney(t, p.pack, openMinor)
		if _, err := p.post(t.Context(), entry); err != nil {
			t.Fatal(err)
		}
	}
	s := NewRequests(p.store, p.pack, p.clock)
	h, err := s.OfficerHandler()
	if err != nil {
		t.Fatal(err)
	}
	return requestFixture{service: s, handler: h, maker: checker("maker", officer)}, p
}

func saveWriteOff(t *testing.T, f requestFixture, body string) Request {
	t.Helper()
	var draft Request
	raw := f.call(t, f.maker, writeOffRoute, body, 200, "")
	if err := json.Unmarshal([]byte(raw), &draft); err != nil || draft.State != draftState || draft.Kind != writeOffKind || draft.Taxpayer != "tp-1" {
		t.Fatal(raw)
	}
	return draft
}

func seedDisputeHold(t *testing.T, p postingFixture, state string) {
	t.Helper()
	p.balanceFixtureSQL(t, fmt.Sprintf(`INSERT INTO accounting.hold
		(source,hold_reference,kind,account_id,liability_id,amount_minor,
		 stops_interest,stops_penalty,stops_collection,effective_from,state)
		VALUES ('audit','H-1','dispute',%d,42,NULL,false,false,true,'2026-01-01T00:00:00Z','%s')`,
		p.account.ID, state))
}

func writeOffOwner() auth.Principal {
	return auth.Principal{ID: accountOwner, Roles: []auth.Role{auth.RoleApplicant}}
}

func writeOffStatements(t *testing.T, p postingFixture) (ConsolidatedBalance, AccountStatement, ConsolidatedStatement) {
	t.Helper()
	h := NewAccountHandler(p.store, p.pack, p.clock, statementLookup(), projectedOffice)
	owner := writeOffOwner()
	var balance ConsolidatedBalance
	getLedgerResource(t, h, owner, balanceURL, http.StatusOK, &balance)
	query := "?from=2026-01-01&to=2026-12-31"
	var interim AccountStatement
	getLedgerResource(t, h, owner, accountURL+p.account.Reference+"/statement"+query, http.StatusOK, &interim)
	var consolidated ConsolidatedStatement
	getLedgerResource(t, h, owner, consolidatedURL+query, http.StatusOK, &consolidated)
	return balance, interim, consolidated
}

func TestWriteOffW1LeavesArrearsAndKeepsWrittenOffOnStatement(t *testing.T) {
	t.Parallel()
	f, p := writeOffSetup(t, 30000)
	draft := saveWriteOff(t, f, `{"tier":"W1"}`)
	if draft.Amount != "300.00" {
		t.Fatalf("draft amount = %q", draft.Amount)
	}
	path := RequestsPath + draft.Reference
	f.submitVoucher(t, path, revOne, writeOffW1)
	f.assertCounts(t, 0, 1)
	f.call(t, checker(firstSigner, supervisorRole), path+decisionPath, approveTwo, 200, "")
	f.assertRequest(t, f.maker, path, completedState, 4, "300.00")
	f.assertCounts(t, 1, 2)

	ctx := t.Context()
	var stored bool
	err := p.store.QueryRow(ctx, `SELECT w.tier='W1' AND NOT w.extinguishes AND w.amount_minor=30000
		AND w.liability_id=42 AND w.reinstated_by_entry_id IS NULL
		AND e.kind='write_off' AND e.business_reference=$1
		AND (SELECT array_agg(ll.side || ':' || ll.ledger_account || ':' || ll.amount_minor ORDER BY ll.line_no)
			FROM ledger_line ll WHERE ll.entry_id=e.id)=ARRAY['debit:5110:30000','credit:1100:30000']
		AND (SELECT debit_minor-credit_minor FROM liability_balance WHERE liability_id=42 AND component='TAXLB')=0
		AND (SELECT settlement FROM liability WHERE id=42)='settled'
		FROM write_off w JOIN ledger_entry e ON e.id=w.entry_id WHERE e.business_reference=$1`, draft.Reference).Scan(&stored)
	if err != nil || !stored {
		t.Fatalf("write-off record and projection = %t, %v", stored, err)
	}

	balance, interim, consolidated := writeOffStatements(t, p)
	if balance.CollectableArrears != "0.00" || len(balance.Accounts) != 1 || balance.Accounts[0].Amount != "0.00" {
		t.Fatalf("balance = %+v", balance)
	}
	if len(interim.Lines) != 2 || interim.Lines[1].Kind != writeOffKind || interim.ClosingBalance != "0.00" ||
		len(interim.WrittenOff) != 1 {
		t.Fatalf("interim = %+v", interim)
	}
	written := interim.WrittenOff[0]
	if written.Tier != "W1" || written.Amount != "300.00" || written.Extinguishes ||
		written.LiabilityReference != "LIAB-42" || !strings.HasPrefix(written.WriteOffReference, "WO-") {
		t.Fatalf("written off heading = %+v", written)
	}
	if consolidated.CollectableArrears != "0.00" || len(consolidated.WrittenOff) != 1 ||
		consolidated.WrittenOff[0] != written {
		t.Fatalf("consolidated = %+v", consolidated)
	}
}

func TestWriteOffChiefTierStaysPendingAndExtinguishedDebtLeavesHeading(t *testing.T) {
	t.Parallel()
	f, p := writeOffSetup(t, 30000)
	draft := saveWriteOff(t, f, `{"tier":"W4"}`)
	path := RequestsPath + draft.Reference
	f.submitVoucher(t, path, revOne, writeOffW4)
	f.call(t, checker(firstSigner, supervisorRole), path+decisionPath, approveTwo, 200, "")
	f.assertRequest(t, f.maker, path, pendingReview, 3, "300.00")
	f.assertCounts(t, 1, 1)
	f.call(t, checker(lastSigner, chiefRole), path+decisionPath, approveThree, 200, "")
	f.assertRequest(t, f.maker, path, completedState, 5, "300.00")
	f.assertCounts(t, 2, 2)

	var extinguished bool
	if err := p.store.QueryRow(t.Context(), `SELECT extinguishes FROM write_off WHERE liability_id=42`).Scan(&extinguished); err != nil || !extinguished {
		t.Fatalf("W4 extinguishes = %t, %v", extinguished, err)
	}
	_, interim, _ := writeOffStatements(t, p)
	if len(interim.WrittenOff) != 0 {
		t.Fatalf("extinguished write-off listed = %+v", interim.WrittenOff)
	}
	journal, _ := entryJournal(t, p.store, writeOffKind, draft.Reference)
	reversalDraft := saveReversalDraft(t, f, journal, draft.Reference)
	f.call(t, f.maker, RequestsPath+reversalDraft.Reference+submitPath, revOne, 422, "kind_not_reversible")
	back := saveReinstatement(t, f, "{}")
	f.call(t, f.maker, RequestsPath+back.Reference+submitPath, revOne, 409, "write_off_extinguished")
	f.assertCounts(t, 2, 2)
}

func TestWriteOffRefusedWhileLiabilityUnderHold(t *testing.T) {
	t.Parallel()
	f, p := writeOffSetup(t, 30000)
	seedDisputeHold(t, p, "active")
	draft := saveWriteOff(t, f, `{"tier":"W1"}`)
	path := RequestsPath + draft.Reference
	f.call(t, f.maker, path+submitPath, revOne, 409, string(domain.ReasonLiabilityUnderHold))
	f.assertCounts(t, 0, 1)
	p.balanceFixtureSQL(t, `UPDATE accounting.hold SET state='lifted' WHERE hold_reference='H-1'`)
	f.submitVoucher(t, path, revOne, writeOffW1)
	f.assertRequest(t, f.maker, path, pendingReview, 2, "300.00")
}

func TestWriteOffFinalVoteRechecksHoldAndOpenAmount(t *testing.T) {
	t.Parallel()
	f, p := writeOffSetup(t, 30000)
	draft := saveWriteOff(t, f, `{"tier":"W1"}`)
	path := RequestsPath + draft.Reference
	f.submitVoucher(t, path, revOne, writeOffW1)
	seedDisputeHold(t, p, "active")
	signer := checker(firstSigner, supervisorRole)
	f.call(t, signer, path+decisionPath, approveTwo, 409, string(domain.ReasonLiabilityUnderHold))
	f.assertCounts(t, 0, 1)
	f.assertRequest(t, f.maker, path, pendingReview, 2, "300.00")
	p.balanceFixtureSQL(t, `UPDATE accounting.hold SET state='lifted' WHERE hold_reference='H-1'`)
	credit := p.entry("paid-off")
	credit.MovementInstruction = MovementInstruction{Kind: "set_off", Source: accountingSource}
	part := &credit.Parts[0]
	part.Amount = chargeMoney(t, p.pack, 30000)
	part.Debit = postingTarget{AccountID: p.account.ID}
	part.Credit = postingTarget{AccountID: p.account.ID, LiabilityID: 42}
	if _, err := p.post(t.Context(), credit); err != nil {
		t.Fatal(err)
	}
	f.call(t, signer, path+decisionPath, approveTwo, 422, "nothing_to_write_off")
	f.assertCounts(t, 0, 2)
	f.assertRequest(t, f.maker, path, pendingReview, 2, "300.00")
}

func TestWriteOffRequestKindHelpers(t *testing.T) {
	t.Parallel()
	p := acctest.New(t)
	s := NewRequests(nil, p.Pack, p.Clock)
	unknown := writeOff{writeOffForm: writeOffForm{Tier: "W9"}}
	if _, err := s.writeOffVoucherKey(unknown); err == nil || err.Error() != "tier_unknown" {
		t.Fatalf("unknown voucher key = %v", err)
	}
	if _, err := s.writeOffApproval(unknown); err == nil || err.Error() != "tier_unknown" {
		t.Fatalf("unknown approval = %v", err)
	}
	if _, err := s.writeOffPlan(t.Context(), nil, RequestAction{}, unknown, p.Clock.Now()); err == nil || err.Error() != "tier_unknown" {
		t.Fatalf("unknown plan = %v", err)
	}
	key, err := s.writeOffVoucherKey(writeOff{writeOffForm: writeOffForm{Tier: "W1"}})
	if err != nil || key != "write_off_w1" {
		t.Fatalf("W1 voucher key = %q, %v", key, err)
	}
	if review, err := s.writeOffApproval(writeOff{writeOffForm: writeOffForm{Tier: "W1"}}); err != nil || len(review.Schedule.Chain) != 1 {
		t.Fatalf("W1 approval = %+v, %v", review, err)
	}
	if err := s.applyWriteOff(t.Context(), MovementInstruction{Kind: writeOffKind, Source: accountingSource}); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("malformed write-off = %v", err)
	}
	if err := s.applyReinstatement(t.Context(), MovementInstruction{Kind: reinstatementMovement, Source: accountingSource}); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("malformed reinstatement = %v", err)
	}
}

func TestWriteOffSubmissionRefusalsAndDraftRules(t *testing.T) {
	t.Parallel()
	f, p := writeOffSetup(t, 30000)
	draft := saveWriteOff(t, f, `{"tier":"W9"}`)
	path := RequestsPath + draft.Reference
	got := f.call(t, f.maker, path+submitPath, revOne, 422, "tier_unknown")
	if !strings.Contains(got, `"pointer":"/tier"`) {
		t.Fatal(got)
	}
	f.call(t, f.maker, path+cancelPath, revOne, 200, "")

	g, _ := writeOffSetup(t, 0)
	empty := saveWriteOff(t, g, `{"tier":"W1"}`)
	if empty.Amount != "0.00" {
		t.Fatalf("empty liability amount = %q", empty.Amount)
	}
	got = g.call(t, g.maker, RequestsPath+empty.Reference+submitPath, revOne, 422, "nothing_to_write_off")
	if !strings.Contains(got, `"pointer":"/liability"`) {
		t.Fatal(got)
	}

	f.call(t, checker(firstSigner, supervisorRole), writeOffRoute, "{}", 403, "role_missing")
	f.call(t, f.maker, writeOffRoute, `{"open_amount":"10.00"}`, 400, "")
	f.call(t, f.maker, writeOffRoute, revOne, 422, string(domain.CodeInvalid))
	f.call(t, f.maker, "/api/v1/liabilities/LIAB-99/write-offs", `{"tier":"W1"}`, 404, "")
	f.key = "write-off-draft"
	first := saveWriteOff(t, f, `{"tier":"W1"}`)
	if replay := saveWriteOff(t, f, `{"tier":"W1"}`); replay.Reference != first.Reference {
		t.Fatal(replay)
	}
	f.key = ""
	edit := `{"request_reference":"` + first.Reference + `","revision":1,"tier":"W2"}`
	f.call(t, checker("another", officer), writeOffRoute, edit, 404, "")
	f.key = "write-off-edit"
	edited := saveWriteOff(t, f, edit)
	if edited.Revision != 2 || edited.Amount != "300.00" {
		t.Fatal(edited)
	}
	f.key = ""
	f.call(t, f.maker, writeOffRoute, edit, 409, "revision_conflict")
	if _, err := p.store.Exec(t.Context(), `UPDATE registration_view SET office='B'`); err != nil {
		t.Fatal(err)
	}
	f.call(t, f.maker, writeOffRoute, `{"tier":"W1"}`, 404, "")
}

func TestWriteOffClearsEveryOpenComponent(t *testing.T) {
	t.Parallel()
	f, p := writeOffSetup(t, 30000)
	interest := p.entry("interest-open")
	interest.Parts[0].Component = "INTRES"
	interest.Parts[0].Amount = chargeMoney(t, p.pack, 10000)
	if _, err := p.post(t.Context(), interest); err != nil {
		t.Fatal(err)
	}
	draft := saveWriteOff(t, f, `{"tier":"W1"}`)
	if draft.Amount != "400.00" {
		t.Fatalf("multi-component amount = %q", draft.Amount)
	}
	path := RequestsPath + draft.Reference
	f.submitVoucher(t, path, revOne, writeOffW1)
	f.call(t, checker(firstSigner, supervisorRole), path+decisionPath, approveTwo, 200, "")
	var ok bool
	err := p.store.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM ledger_line l JOIN ledger_entry e ON e.id=l.entry_id
		 WHERE e.kind='write_off' AND l.side='credit' AND l.component IN ('TAXLB','INTRES'))=2
		AND (SELECT sum(amount_minor) FROM ledger_line l JOIN ledger_entry e ON e.id=l.entry_id
		 WHERE e.kind='write_off' AND l.side='credit')=40000
		AND (SELECT count(*) FROM write_off WHERE amount_minor=40000 AND liability_id=42)=1
		AND (SELECT bool_and(debit_minor=credit_minor) FROM liability_balance WHERE liability_id=42)`).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("multi-component write-off = %t, %v", ok, err)
	}
	checkLiabilityProjection(t, p.store)

	back := saveReinstatement(t, f, "{}")
	path = RequestsPath + back.Reference
	f.submitVoucher(t, path, revOne, nextW1Voucher)
	f.call(t, checker(firstSigner, supervisorRole), path+decisionPath, approveTwo, 200, "")
	err = p.store.QueryRow(t.Context(), `SELECT
		(SELECT debit_minor-credit_minor FROM liability_balance WHERE liability_id=42 AND component='TAXLB')=30000
		AND (SELECT debit_minor-credit_minor FROM liability_balance WHERE liability_id=42 AND component='INTRES')=10000`).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("reinstated components = %t, %v", ok, err)
	}
	checkLiabilityProjection(t, p.store)
}
