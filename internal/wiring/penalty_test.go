package wiring

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/server"
)

func TestLateRegistrationPenaltyPostsAccountChargeAndOwnerNotice(t *testing.T) {
	t.Parallel()
	_, registry, filing, ledger := openAccountingModuleStores(t)
	c, pack := wiringPack(t)
	seedAccountingOwner(t, registry, c.Now())
	env := fullEnvironment(t)
	svc, err := Build(registry, pack, c, func(key string) string { return env[key] }, slog.New(slog.DiscardHandler), WithFilingStore(filing), WithAccountingStore(ledger))
	if err != nil {
		t.Fatal(err)
	}
	h := server.New(c, registry, nil, auth.NewSyntheticResolver(DemoPrincipals()), Routes(pack, svc)...)
	var account string
	err = ledger.QueryRow(t.Context(), `WITH v AS (
      INSERT INTO registration_view VALUES ($1,'vat',$2,'A','active','active',1)
      RETURNING registration_reference,tax_type,taxpayer_reference
    ) INSERT INTO taxpayer_account(registration_reference,tax_type,taxpayer_reference,currency)
      SELECT registration_reference,tax_type,taxpayer_reference,$3 FROM v RETURNING account_reference`,
		wiringRegistration, wiringTaxpayer, pack.Currency).Scan(&account)
	if err != nil {
		t.Fatal(err)
	}
	post := func(path, token, body string) accounting.Request {
		t.Helper()
		got := serve(t, h, http.MethodPost, path, token, body)
		var r accounting.Request
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &r) != nil {
			t.Fatalf("%s = %d %s", path, got.Code, got.Body)
		}
		return r
	}
	const maker = "accounting-a"
	d := post("/api/v1/liabilities/"+account+"/penalties", maker, `{"penalty_kind":"late_registration","basis":"0.00","amount":"500.00","evidence_sha256":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}`)
	path := accounting.RequestsPath + d.Reference
	submitted := post(path+"/submission", maker, `{"revision":1}`)
	if !strings.HasPrefix(submitted.VoucherNumber, "27P1") || submitted.Amount != "500.00" {
		t.Fatal(submitted)
	}
	if n := countRows(t, ledger, "SELECT count(*) FROM liability"); n != 0 {
		t.Fatal("draft created a liability")
	}
	completed := post(path+"/decision", "accounting-supervisor-a", `{"revision":2,"decision":"approve"}`)
	if completed.State != "completed" {
		t.Fatal(completed)
	}
	var ref string
	err = ledger.QueryRow(t.Context(), `SELECT l.liability_reference FROM liability l
        JOIN taxpayer_account a ON a.id=l.account_id JOIN liability_balance b ON b.liability_id=l.id
        JOIN charge c USING(liability_id,component) JOIN liability_due_date d USING(liability_id)
        WHERE l.origin='penalty' AND l.origin_reference=$1 AND a.account_reference=$2
        AND b.component='LRPEN' AND b.debit_minor-b.credit_minor=50000 AND c.capped
        AND c.posted_minor=50000 AND d.due_on=c.covers_from AND c.covers_from=c.covers_to`, d.Reference, account).Scan(&ref)
	if err != nil {
		t.Fatal(err)
	}
	assertAccountingDispatch(t, svc.Dispatcher, 1, 0)
	assertAccountingDispatch(t, svc.Dispatcher, 0, 0)
	var body string
	err = registry.QueryRow(t.Context(), `SELECT body FROM owner_notice WHERE family='penalty_notice' AND recipient='principal-owner' AND state='delivered'`).Scan(&body)
	if err != nil || !strings.Contains(body, ref) || !strings.Contains(body, "500.00") || !strings.Contains(body, "LRPEN") {
		t.Fatalf("owner notice = %q, %v", body, err)
	}
}
