package wiring

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/registration"
)

func TestAccountingReconciliationRoutesRequireStore(t *testing.T) {
	t.Parallel()
	c, pack := a1rPack(t)
	if routes := accountingReconciliationRoutes(nil, pack, c); routes != nil {
		t.Fatalf("nil store routes = %d, want none", len(routes))
	}
}

func TestProjectionDifferenceTellsRegistryBalanceIncomplete(t *testing.T) {
	t.Parallel()
	registry, ledger := a1rStores(t)
	c, pack := a1rPack(t)
	at := c.Now()
	a1rSeedCase(t, registry, pack, at)
	a1rPostReturn(t, ledger, c, pack)
	ctx := t.Context()
	err := ledger.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "RESET ROLE"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE accounting.liability_balance
			SET debit_minor=debit_minor+100`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "SET ROLE "+accounting.RuntimeRole)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	job := accounting.ProjectionReconciliation{Store: ledger, Pack: pack, Clock: c}
	if err := job.RunDaily(ctx, "wiring-projection"); err != nil {
		t.Fatal(err)
	}
	var differences int
	err = ledger.QueryRow(ctx, `SELECT count(*) FROM accounting.reconciliation_difference
		WHERE stream='liability_balance' AND state='open'`).Scan(&differences)
	if err != nil || differences != 1 {
		t.Fatalf("open differences = %d, %v", differences, err)
	}
	svc := a1rService(t, pack, c, registry, ledger, a1rEnv(string(BalanceSourceAccounting)))
	check := a1rGate(t, svc)
	if check.Outcome != registration.SuspensionCheckFailed || check.Detail["reason"] != "balance_incomplete" {
		t.Fatalf("balances gate = %+v, want balance_incomplete", check)
	}
	if view := a1rGateView(t, svc); view.SuspensionPermitted {
		t.Fatalf("suspension permitted after projection difference: %+v", view)
	}
}
