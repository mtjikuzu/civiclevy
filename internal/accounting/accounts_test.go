package accounting

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

var (
	accountStoresMu sync.Mutex
	accountStores   = map[string]*Store{}
)

func accountStore(t *testing.T) *Store {
	t.Helper()
	url := storetest.AccountingURL(t)
	accountStoresMu.Lock()
	st := accountStores[url]
	accountStoresMu.Unlock()
	if st != nil {
		if _, err := st.Exec(t.Context(), "SELECT 1"); err != nil {
			st.Close()
			st = nil
		}
	}
	if st == nil {
		var err error
		st, err = OpenStore(t.Context(), url)
		if err != nil {
			t.Fatal(err)
		}
		accountStoresMu.Lock()
		accountStores[url] = st
		accountStoresMu.Unlock()
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		st.FlushTableStatistics(ctx)
	})
	return st
}

func TestConcurrentOpensCommitOneTaxpayerAccount(t *testing.T) {
	t.Parallel()
	st := accountStore(t)
	pack := &countrypack.Pack{Currency: "local"}
	key := AccountKey{Registration: "reg-1", TaxType: "vat", Currency: pack.Currency}
	var accounts [2]TaxpayerAccount
	var errs [2]error
	var started, finished sync.WaitGroup
	started.Add(len(accounts))
	for i := range accounts {
		finished.Go(func() {
			// Release both transactions together, even if the other failed to begin.
			arrive := sync.OnceFunc(started.Done)
			defer arrive()
			errs[i] = st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
				arrive()
				started.Wait()
				account, err := FindOrOpenAccount(ctx, tx, pack, key, "tp-1")
				accounts[i] = account
				return err
			})
		})
	}
	finished.Wait()
	if err := errors.Join(errs[:]...); err != nil {
		t.Fatal(err)
	}
	got := accounts[0]
	if got != accounts[1] || got.ID <= 0 || got.Reference == "" || got.Revision != 0 {
		t.Fatalf("concurrent opens = %+v, want the same new account", accounts)
	}
	var rows int
	err := st.QueryRow(t.Context(), "SELECT count(*) FROM taxpayer_account").Scan(&rows)
	if err != nil || rows != 1 {
		t.Fatalf("account count = %d, %v", rows, err)
	}
	if err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := FindOrOpenAccount(ctx, tx, pack, key, "tp-2")
		return err
	}); !errors.Is(err, ErrAccountTaxpayerMismatch) {
		t.Fatalf("changed taxpayer returned %v", err)
	}
}

func TestOpenRefusesForeignCurrency(t *testing.T) {
	t.Parallel()
	pack := &countrypack.Pack{Currency: "local"}
	key := AccountKey{Registration: "reg-1", TaxType: "vat", Currency: "foreign"}
	_, err := FindOrOpenAccount(t.Context(), nil, pack, key, "tp-1")
	if !errors.Is(err, ErrCurrencyNotLedgerCurrency) {
		t.Fatalf("foreign currency returned %v", err)
	}
}

func TestLoadChartPreservesStructureAndRefreshesPackFields(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := accountStore(t)
	root := countrypack.ChartAccount{
		Code: "root", Name: "Assets", Level: 1, Class: "asset",
		NormalSide: "debit", GFSCode: "6", Active: true, Leaf: true,
	}
	if err := LoadChart(ctx, st, []countrypack.ChartAccount{root}); err != nil {
		t.Fatal(err)
	}
	root.Leaf = false
	child := root
	child.Code, child.Name, child.Parent, child.Level = "recv", "Receivable", root.Code, 2
	child.Leaf, child.TaxpayerLevel, child.ManualAllowed, child.Component = true, true, true, "TAXLB"
	for range 2 {
		if err := LoadChart(ctx, st, []countrypack.ChartAccount{child, root}); err != nil {
			t.Fatal(err)
		}
	}
	changed := child
	changed.NormalSide = "credit"
	root.Active = false
	if err := LoadChart(ctx, st, []countrypack.ChartAccount{root, changed}); err == nil || !strings.Contains(err.Error(), child.Code) {
		t.Fatalf("changed normal side returned %v", err)
	}
	if _, err := st.Exec(ctx, "UPDATE ledger_account SET level = 3 WHERE code = $1", child.Code); err == nil || !strings.Contains(err.Error(), child.Code) {
		t.Fatalf("changed level returned %v", err)
	}
	var ok bool
	err := st.QueryRow(ctx, `SELECT p.active AND NOT p.leaf AND c.leaf AND c.taxpayer_level
		AND c.manual_allowed AND c.component = 'TAXLB' AND c.normal_side = 'debit'
		FROM ledger_account c JOIN ledger_account p ON p.code = c.parent WHERE c.code = $1`, child.Code).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("chart after rejected reload = %t, %v", ok, err)
	}

	root.Active, root.Leaf = true, true
	if err := LoadChart(ctx, st, []countrypack.ChartAccount{root}); err != nil {
		t.Fatal(err)
	}
	var active bool
	err = st.QueryRow(ctx, "SELECT active FROM ledger_account WHERE code = $1", child.Code).Scan(&active)
	if err != nil || active {
		t.Fatalf("retired code active = %t, %v", active, err)
	}
}
