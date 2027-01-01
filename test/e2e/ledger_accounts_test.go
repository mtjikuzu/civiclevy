package e2e

import (
	"context"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

func TestJL2TaxpayerAccountReads(t *testing.T) {
	t.Parallel()
	a := startAppWithSteppedDelivery(t, newTestDatabase(t, "jl2reads").url)
	fx := registerTaxpayerWithVAT(t, a, registrationSetup{})
	a.dispatchPass(t)
	get := func(path, token string) httpResult {
		return journeyCall(t, a, "account read", http.MethodGet, path, token, "")
	}
	list := "/api/v1/registrations/" + fx.VAT.Reference + "/taxpayer-accounts"
	accounts := journeyDecodeResponse[[]struct {
		Reference string `json:"account_reference"`
		Revision  int
	}](t, "activated accounts", get(list, testTokenApplicant1), http.StatusOK)
	if len(accounts) != 1 || accounts[0].Revision != 0 || accounts[0].Reference == "" {
		t.Fatalf("activated accounts = %+v", accounts)
	}
	ref := accounts[0].Reference
	path := "/api/v1/taxpayer-accounts/" + ref
	journal := postReturnForAccountRead(t, a, fx)
	result := journeyDecodeResponse[struct {
		Revision   int
		Components []struct{ Component, Debit, Credit, Balance string }
	}](t, "posted account", get(path, testTokenApplicant1), http.StatusOK)
	if result.Revision != 1 || len(result.Components) != 1 || result.Components[0].Component != "TAXLB" ||
		result.Components[0].Balance != "123.45" || result.Components[0].Debit != "123.45" || result.Components[0].Credit != "0.00" {
		t.Fatalf("posted balance = %+v", result)
	}
	for _, p := range []string{path, list} {
		journeyProblem(t, "another taxpayer", get(p, testTokenApplicant2), http.StatusNotFound)
	}
	const officerToken = "accounting-a"
	journeyStatus(t, "officer journal", get("/api/v1/journals/"+journal, officerToken), http.StatusOK)
	officer := get(path, officerToken)
	journeyStatus(t, "officer account", officer, http.StatusOK)
	if count := journeyCount(t, a, `SELECT count(*) FROM core.audit_record WHERE target_kind='account' AND target=$1
		 AND actor='principal-accounting-a' AND office='A' AND action=$2 AND request_id=$3`, ref, audit.ActionProtectedRead, officer.Header.Get("X-Request-ID")); count != 1 {
		t.Fatalf("protected account reads = %d", count)
	}
	a.finishDelivery(t)
}

func postReturnForAccountRead(t *testing.T, a *app, fx approvedTaxpayer) string {
	t.Helper()
	f := acctest.New(t)
	f.Registration, f.Taxpayer = fx.VAT.Reference, mandatesTaxpayerByTIN(t, a, fx.TIN)
	handlers := append(accounting.ChargeHandlers(a.pack, a.clock), accounting.AssessmentHandler(a.pack, a.clock))
	service, err := accounting.NewService(func(kind string) bool {
		_, err := a.pack.ResolvePostingRule(countrypack.PostingKey{Kind: kind}, a.pack.ValidFrom)
		return err == nil
	}, handlers...)
	if err != nil {
		t.Fatal(err)
	}
	raw := []byte(journeyBody(t, "assessment", f.Handoff("READ-1", 12345)))
	intake := accounting.HandoffIntake{Pack: a.pack, Clock: a.clock}
	var ref string
	err = a.accountingStore.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		result, err := intake.Apply(ctx, tx, raw, service.PostAssessment)
		if result.Refusal != "" {
			t.Fatalf("assessment refused: %s", result.Refusal)
		}
		if err != nil {
			return err
		}
		return tx.QueryRow(ctx, "SELECT journal_reference FROM ledger_journal WHERE id=$1", result.JournalID).Scan(&ref)
	})
	if err != nil {
		t.Fatal(err)
	}
	return ref
}
