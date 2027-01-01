package e2e

import (
	"context"
	"net/http"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
)

func TestJL30ProjectionReconciliation(t *testing.T) {
	t.Parallel()
	a := startAppWithSteppedDelivery(t, newTestDatabase(t, "jl30projection").url)
	fx := registerTaxpayerWithVAT(t, a, registrationSetup{})
	a.dispatchPass(t)
	taxpayer := mandatesTaxpayerByTIN(t, a, fx.TIN)
	postReturnForAccountRead(t, a, fx)
	job := accounting.ProjectionReconciliation{Store: a.accountingStore, Pack: a.pack, Clock: a.clock}
	if err := job.RunDaily(t.Context(), "jl30-reconcile"); err != nil {
		t.Fatal(err)
	}
	cleanID := latestReconciliationRun(t, a)
	cleanPath := "/api/v1/reconciliation-runs/" + strconv.FormatInt(cleanID, 10)
	get := func(token, path string) httpResult {
		return journeyCall(t, a, "reconciliation run", http.MethodGet, path, token, "")
	}
	clean := journeyDecodeResponse[accounting.ReconciliationRun](t, "clean run",
		get("accounting-a", cleanPath), http.StatusOK)
	if clean.ID != cleanID || clean.Kind != "projection_reconciliation" || clean.State != "finished" ||
		clean.Differences == nil || len(clean.Differences) != 0 {
		t.Fatalf("clean run = %+v", clean)
	}
	journeyProblem(t, "applicant", get("applicant-1", cleanPath), http.StatusForbidden)
	journeyProblem(t, "anonymous", get("", cleanPath), http.StatusUnauthorized)
	journeyProblem(t, "unknown run", get("accounting-a", "/api/v1/reconciliation-runs/9999"), http.StatusNotFound)
	err := a.accountingStore.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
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
	if err := job.RunDaily(t.Context(), "jl30-reconcile-altered"); err != nil {
		t.Fatal(err)
	}
	alteredID := latestReconciliationRun(t, a)
	if alteredID == cleanID {
		t.Fatal("the altered projection did not start a new reconciliation run")
	}
	alteredPath := "/api/v1/reconciliation-runs/" + strconv.FormatInt(alteredID, 10)
	altered := journeyDecodeResponse[accounting.ReconciliationRun](t, "altered run",
		get("accounting-a", alteredPath), http.StatusOK)
	if altered.ID != alteredID || len(altered.Differences) != 1 {
		t.Fatalf("altered run = %+v", altered)
	}
	d := altered.Differences[0]
	if d.Stream != "liability_balance" || d.Subject != "LIAB-1/TAXLB" || d.Side != "debit" ||
		d.Expected != "123.45" || d.Found != "124.45" || d.State != "open" {
		t.Fatalf("difference = %+v", d)
	}
	resp := journeyCall(t, a, "incomplete balance", http.MethodGet,
		"/api/v1/taxpayers/"+taxpayer+"/account-balance", "accounting-a", "")
	problem := journeyProblemResponse(t, "incomplete balance", resp, http.StatusServiceUnavailable)
	if len(problem.Errors) != 1 || problem.Errors[0].Reason != "balance_incomplete" {
		t.Fatalf("incomplete balance problem = %+v", problem)
	}
	a.finishDelivery(t)
}

func latestReconciliationRun(t *testing.T, a *app) int64 {
	t.Helper()
	var id int64
	err := a.accountingStore.QueryRow(t.Context(), `SELECT id FROM accounting.job_run
		WHERE kind='projection_reconciliation' ORDER BY id DESC LIMIT 1`).Scan(&id)
	if err != nil {
		t.Fatalf("latest reconciliation run: %v", err)
	}
	return id
}
