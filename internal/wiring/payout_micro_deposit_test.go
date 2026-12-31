package wiring

import (
	"bytes"
	"crypto/ed25519"
	"fmt"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/registration"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	wiringMicroTaxpayer   = "TP-000001"
	wiringMicroClaimPayer = "TP-990001"
	wiringMicroClaimRef   = "RFC-WM-1"
	wiringMicroAccountA   = "PAYOUT000001"
	wiringMicroAccountB   = "PAYOUT000002"
	wiringMicroClaimOwner = "principal-claim-owner"
	wiringMicroClaimParty = "party-wiring-micro-claim"
)

func seedWiringMicroClaimPayer(t *testing.T, registry *store.Store, at time.Time) {
	t.Helper()
	statements := []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO party_application
			(reference, kind, purpose, state, owner, source, maker, office, pack_version,
			 revision, created_at, updated_at, lineage)
			VALUES ('app-wiring-micro-claim', 'individual', 'full', 'draft', $1,
			 'self_service', $1, 'A', 'EXAMPLE-1', 1, $2, $2, 'app-wiring-micro-claim')`,
			[]any{wiringMicroClaimOwner, at}},
		{`INSERT INTO party
			(reference, application, kind, owner, office, pack_version, revision,
			 display_name, created_at, updated_at)
			VALUES ($1, 'app-wiring-micro-claim', 'individual', $2, 'A', 'EXAMPLE-1',
			 1, 'Wiring Claimant', $3, $3)`,
			[]any{wiringMicroClaimParty, wiringMicroClaimOwner, at}},
		{`INSERT INTO party_profile_version (party, revision, profile, recorded_at)
			VALUES ($1, 1, '{"contact":{"email":"claim@example.test","phone":"+12345670"}}'::jsonb, $2)`,
			[]any{wiringMicroClaimParty, at}},
		{`INSERT INTO taxpayer (reference, party, tin, registered_on, status, created_at)
			VALUES ($1, $2, '000000992', '2026-12-15', 'active', $3)`,
			[]any{wiringMicroClaimPayer, wiringMicroClaimParty, at}},
	}
	for i, statement := range statements {
		if _, err := registry.Exec(t.Context(), statement.sql, statement.args...); err != nil {
			t.Fatalf("seed micro claim payer statement %d: %v", i+1, err)
		}
	}
}

func wiringMicroPayoutAccount(t *testing.T, svc *paymentsmodule.PayoutAccountService,
	owner auth.Principal, taxpayer, identifier, holder string,
) paymentsmodule.PayoutAccount {
	t.Helper()
	account, err := svc.Create(t.Context(), owner, "micro-create",
		paymentsmodule.CreatePayoutAccountRequest{
			TaxpayerReference: taxpayer, AccountIdentifier: identifier,
			HolderName: holder, StepUpProof: registration.DefaultOneTimeCode,
		})
	if err != nil {
		t.Fatal(err)
	}
	return account
}

func verifyWiringMicroClaimAccount(t *testing.T, svc *paymentsmodule.PayoutAccountService,
	reference string,
) {
	t.Helper()
	officer := auth.Principal{ID: "micro-maker",
		Roles: []auth.Role{paymentsmodule.RolePaymentsOfficer}}
	letter := paymentsmodule.PayoutAccountVerificationRequest{
		Method: "bank_letter", EvidenceSHA256: fmt.Sprintf("%064x", 1),
	}
	if _, err := svc.Verify(t.Context(), officer, "micro-letter", reference, letter); err != nil {
		t.Fatal(err)
	}
	officer.ID = "micro-checker"
	letter.Decision = paymentsmodule.PayoutAccountStateVerified
	if _, err := svc.Verify(t.Context(), officer, "micro-confirm", reference, letter); err != nil {
		t.Fatal(err)
	}
}

func pendingWiringMicroDeposit(t *testing.T, services *Services,
	account string,
) (string, string) {
	t.Helper()
	var reference, remittance string
	err := services.PaymentsStore.QueryRow(t.Context(), `SELECT d.reference, d.remittance_text
		FROM payments.payout_verification_deposit d
		JOIN payments.payout_account_check c ON c.reference = d.reference
		WHERE c.account = $1 AND c.state = 'pending'`, account).Scan(&reference, &remittance)
	if err != nil {
		t.Fatal(err)
	}
	return reference, remittance[len("Verification deposit "):]
}

func seedWiringMicroClaim(t *testing.T, services *Services, pack *countrypack.Pack,
	account paymentsmodule.PayoutAccount,
) {
	t.Helper()
	_, err := services.PaymentsStore.Exec(t.Context(), `INSERT INTO payments.refund_claim
		(reference,taxpayer,account_reference,tax_type,payout_account_reference,amount_minor,currency,
		 fractional_digits,intake,state,refund_reference,requested_by,created_at,pack_version,
		 net_residual_minor,voucher_number)
		VALUES ($1,$2,'ACC-WM','vat',$3,2000000,$4,$5,'claim','queued',$1,$6,$7,$8,1250000,$9)`,
		wiringMicroClaimRef, account.TaxpayerReference, account.Reference,
		pack.Currency, pack.FractionalDigits, wiringMicroClaimOwner,
		services.Clock.Now().UTC(), pack.Edition, "VOUCHER-"+wiringMicroClaimRef)
	if err != nil {
		t.Fatalf("seed micro refund claim: %v", err)
	}
}

func releaseWiringMicroBatch(t *testing.T, services *Services, pack *countrypack.Pack) string {
	t.Helper()
	batches := paymentsmodule.NewPayoutBatchService(paymentsmodule.PayoutBatchDeps{
		Store: services.PaymentsStore, Pack: pack, Clock: services.Clock,
		Signer: mustWiringPayoutSigner(t), Channel: mustWiringPayoutChannel(t),
	})
	preparer := auth.Principal{ID: "micro-preparer",
		Roles: []auth.Role{auth.Role("treasury_officer")}}
	releaser := auth.Principal{ID: "micro-releaser",
		Roles: []auth.Role{auth.Role("treasury_officer")}}
	batch, err := batches.Prepare(t.Context(), preparer, "micro-prepare",
		paymentsmodule.PayoutBatchRequest{Claims: []string{wiringMicroClaimRef}})
	if err != nil {
		t.Fatal(err)
	}
	if len(batch.Instructions) != 2 {
		t.Fatalf("micro batch instructions = %+v", batch.Instructions)
	}
	if _, err := batches.Release(t.Context(), releaser, "micro-release", batch.Reference); err != nil {
		t.Fatal(err)
	}
	return batch.Reference
}

func mustWiringPayoutSigner(t *testing.T) paymentsmodule.PayoutSigner {
	t.Helper()
	signer, err := NewSoftwarePayoutSigner("wiring-micro-key",
		bytes.Repeat([]byte{0x44}, ed25519.SeedSize))
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

func mustWiringPayoutChannel(t *testing.T) paymentsmodule.PayoutChannel {
	t.Helper()
	channel, err := NewFilePayoutChannel(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return channel
}

func wiringMicroStatusXML(batchRef, claimRef, depositRef string) []byte {
	return []byte(`<Document xmlns="urn:iso:std:iso:20022:tech:xsd:pain.002.001.10">` +
		`<CstmrPmtStsRpt><GrpHdr><MsgId>STATUS-WM-1</MsgId>` +
		`<CreDtTm>2026-12-15T12:05:00Z</CreDtTm></GrpHdr>` +
		`<OrgnlGrpInfAndSts><OrgnlMsgId>` + batchRef + `</OrgnlMsgId>` +
		`<OrgnlMsgNmId>pain.001.001.09</OrgnlMsgNmId><GrpSts>ACCP</GrpSts></OrgnlGrpInfAndSts>` +
		`<OrgnlPmtInfAndSts><OrgnlPmtInfId>` + batchRef + `</OrgnlPmtInfId>` +
		`<TxInfAndSts><OrgnlEndToEndId>` + claimRef + `</OrgnlEndToEndId><TxSts>PDNG</TxSts></TxInfAndSts>` +
		`<TxInfAndSts><OrgnlEndToEndId>` + depositRef + `</OrgnlEndToEndId><TxSts>ACSC</TxSts></TxInfAndSts>` +
		`</OrgnlPmtInfAndSts></CstmrPmtStsRpt></Document>`)
}

func assertWiringMicroLedgerJournal(t *testing.T, services *Services, ledger *store.Store,
	depositRef string,
) {
	t.Helper()
	var amount int64
	if err := services.PaymentsStore.QueryRow(t.Context(), `SELECT amount_minor
		FROM payments.payout_account_check WHERE reference = $1`, depositRef).Scan(&amount); err != nil {
		t.Fatal(err)
	}
	var journals, deposits int
	var ledgerAmount int64
	if err := ledger.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM accounting.ledger_journal),
		(SELECT count(*) FROM accounting.verification_deposit WHERE deposit_reference = $1),
		COALESCE((SELECT amount_minor FROM accounting.verification_deposit
			WHERE deposit_reference = $1 AND bank_account = 'refunds'), 0)`,
		depositRef).Scan(&journals, &deposits, &ledgerAmount); err != nil {
		t.Fatal(err)
	}
	if journals != 1 || deposits != 1 || ledgerAmount != amount {
		t.Fatalf("ledger journals=%d deposits=%d amount=%d err=nil; want 1/1/%d",
			journals, deposits, ledgerAmount, amount)
	}
}

func TestMicroDepositSettlementPostsOneVerificationJournal(t *testing.T) {
	t.Parallel()
	services, registry, ledger, pack := paymentNoticeServices(t)
	seedWiringMicroClaimPayer(t, registry, services.Clock.Now())
	accounts := noticePayoutService(services, pack)
	owner := auth.Principal{ID: "principal-owner", Roles: []auth.Role{auth.RoleApplicant}}
	claimOwner := auth.Principal{ID: wiringMicroClaimOwner,
		Roles: []auth.Role{auth.RoleApplicant}}
	micro := wiringMicroPayoutAccount(t, accounts, owner, wiringMicroTaxpayer,
		wiringMicroAccountA, "Wiring Taxpayer")
	claimAccount := wiringMicroPayoutAccount(t, accounts, claimOwner, wiringMicroClaimPayer,
		wiringMicroAccountB, "Wiring Claimant")
	verifyWiringMicroClaimAccount(t, accounts, claimAccount.Reference)
	if _, err := accounts.Verify(t.Context(), owner, "micro-start", micro.Reference,
		paymentsmodule.PayoutAccountVerificationRequest{Method: "micro_deposit"}); err != nil {
		t.Fatal(err)
	}
	depositRef, code := pendingWiringMicroDeposit(t, services, micro.Reference)
	seedWiringMicroClaim(t, services, pack, claimAccount)
	batchRef := releaseWiringMicroBatch(t, services, pack)
	status := paymentsmodule.NewPayoutStatusService(paymentsmodule.PayoutStatusDeps{
		Store: services.PaymentsStore, Pack: pack, Clock: services.Clock,
	})
	actor := auth.Principal{ID: "micro-releaser", Roles: []auth.Role{auth.Role("treasury_officer")}}
	loaded, err := status.Load(t.Context(), actor, "micro-status",
		wiringMicroStatusXML(batchRef, wiringMicroClaimRef, depositRef))
	if err != nil || !loaded.Applied {
		t.Fatalf("status load = %+v, %v", loaded, err)
	}
	verified, err := accounts.Verify(t.Context(), owner, "micro-code", micro.Reference,
		paymentsmodule.PayoutAccountVerificationRequest{
			Method: "micro_deposit", Code: code,
		})
	if err != nil || verified.State != paymentsmodule.PayoutAccountStateVerified {
		t.Fatalf("verified micro account = %+v, %v", verified, err)
	}
	result, err := services.Dispatcher.DispatchDue(t.Context())
	if err != nil || result.Failed != 0 || result.DeadLettered != 0 {
		t.Fatalf("DispatchDue = %+v, %v", result, err)
	}
	assertWiringMicroLedgerJournal(t, services, ledger, depositRef)
}
