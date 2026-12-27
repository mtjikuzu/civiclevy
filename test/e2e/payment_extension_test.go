package e2e

import (
	"context"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

func TestJL39TaxpayerRequestsPaymentExtension(t *testing.T) {
	t.Parallel()
	a := startApp(t, newTestDatabase(t, "jl39").url)
	owner := maintenanceRegisterApprovedIndividual(t, a)
	seedExtensionAssessment(t, a, owner)
	const path = "/api/v1/liabilities/LIAB-1/payment-extensions"
	const body = `{"sequence":1,"reason":"Awaiting payment"}`
	denied := journeyCall(t, a, "another taxpayer", http.MethodPost, path, testTokenApplicant2, body)
	journeyProblem(t, "another taxpayer", denied, http.StatusNotFound)
	submitted := journeyCall(t, a, "request more time", http.MethodPost, path, testTokenApplicant1, body)
	request := journeyDecodeResponse[accounting.Request](t, "request more time", submitted, http.StatusOK)
	if request.Taxpayer != owner.taxpayer || request.State != "pending_approval" || request.Revision != 2 {
		t.Fatalf("request = %+v", request)
	}
	approval := journeyCall(t, a, "grant", http.MethodPost, accounting.RequestsPath+request.Reference+"/decision",
		"accounting-supervisor-a", `{"revision":2,"decision":"approve"}`)
	completed := journeyDecodeResponse[accounting.Request](t, "grant", approval, http.StatusOK)
	if completed.State != "completed" || readJSONString(t, a.accountingStore, `SELECT due_on::text FROM liability_due_date WHERE cause='payment_extension'`) != "2026-04-25" {
		t.Fatal("grant did not move the payment date one calendar month")
	}
}

func seedExtensionAssessment(t *testing.T, a *app, owner maintenanceTaxpayer) {
	t.Helper()
	fx := acctest.New(t)
	fx.Taxpayer, fx.Registration = owner.taxpayer, owner.registration
	handoff := fx.Handoff("JL39", 100)
	handoff["due_date"] = "2026-03-25"
	raw := []byte(journeyBody(t, "assessment", handoff))
	handlers := append(accounting.ChargeHandlers(a.pack, a.clock), accounting.AssessmentHandler(a.pack, a.clock))
	service, err := accounting.NewService(func(kind string) bool {
		_, err := a.pack.ResolvePostingRule(countrypack.PostingKey{Kind: kind}, a.pack.ValidFrom)
		return err == nil
	}, handlers...)
	if err != nil {
		t.Fatal(err)
	}
	err = a.accountingStore.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO registration_view VALUES ($1,'vat',$2,'A','active','active',1)`, owner.registration, owner.taxpayer); err != nil {
			return err
		}
		intake := accounting.HandoffIntake{Pack: a.pack, Clock: a.clock}
		_, err := intake.Apply(ctx, tx, raw, service.PostAssessment)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}
