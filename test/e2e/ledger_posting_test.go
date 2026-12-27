package e2e

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
)

// ledgerRegistration names a VAT registration for the ledger helpers: the
// registration's own taxpayer comes from the registry.
func ledgerRegistration(t *testing.T, a *app, registrationRef string) *a1sRegistration {
	t.Helper()
	taxpayerRef := readJSONString(t, a.store,
		`SELECT taxpayer FROM type_registration WHERE reference = $1`, registrationRef)
	party := &a1sParty{t: t, a: a, taxpayerRef: taxpayerRef}
	return &a1sRegistration{party: party, taxType: a1sVAT, returnType: "vat_monthly", reference: registrationRef}
}

// ledgerPostThenNilReplace has Accounting post a filed return with tax due for
// the registration and then replace it with a nil return, both through the
// production handoff intake that Filing's handoffs take. The first posting
// raises a debit and the replacement reverses it, so the ledger holds two
// journals and answers an explicit settled zero for the registration's account.
func ledgerPostThenNilReplace(t *testing.T, a *app, registrationRef, label string) {
	t.Helper()
	vat := ledgerRegistration(t, a, registrationRef)
	a1sApplyHandoff(t, a, vat.firstPosting(label, 120000, ""))
	a1sApplyHandoff(t, a, vat.nilReplacement(label, 120000))
}

// ledgerBalance reads the ledger's balance answer for one registration at the
// clock's now, the query the registry's gates run.
func ledgerBalance(t *testing.T, a *app, registrationRef string) accounting.BalanceSnapshot {
	t.Helper()
	balance, err := accounting.BalanceQuery{Store: a.accountingStore, Pack: a.pack}.Balance(t.Context(),
		accounting.AccountKey{Registration: registrationRef, TaxType: a1sVAT, Currency: a.pack.Currency}, a.clock.Now())
	if err != nil {
		t.Fatalf("ledger balance of %s: %v", registrationRef, err)
	}
	return balance
}

// requireLedgerZero expects the ledger to answer a settled zero for the
// registration: the balance the registry's gates read from the journal.
func requireLedgerZero(t *testing.T, a *app, registrationRef string) {
	t.Helper()
	account := ledgerBalance(t, a, registrationRef)
	if account.Kind != a1sKindNone || account.Amount != epZero || account.AvailableCredit != epZero ||
		account.NotYetDue != epZero || account.TaxType != a1sVAT {
		t.Fatalf("ledger balance of %s = %+v, want a settled zero", registrationRef, account)
	}
}

// ledgerJournals counts the journals the ledger holds for one registration, the
// proof that Accounting posted and that the registry wrote no balance of its own.
func ledgerJournals(t *testing.T, a *app, registrationRef string) int64 {
	t.Helper()
	return readJSONCount(t, a.accountingStore,
		`SELECT count(DISTINCT h.journal_id) FROM taxpayer_account a
		 JOIN account_chain h ON h.account_id = a.id
		 WHERE a.registration_reference = $1`, registrationRef)
}
