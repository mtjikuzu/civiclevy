package credential

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func TestE14tRevokedCredentialCannotBecomeValid(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistryAdmin(t)
	const taxpayer = "taxpayer-revoked"
	seedTaxpayer(t, st, taxpayer)
	signer, _ := e9aSigner(t)
	req := e9aSignedIssueRequest(t, signer, "issue", taxpayer)
	if _, err := IssueSigned(t.Context(), st, req, testNow); err != nil {
		t.Fatal(err)
	}
	if err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := InvalidateForTaxpayerTx(ctx, tx, taxpayer, "2026-06-18", testNow)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	snapshot := func() [2]int {
		var counts [2]int
		if err := st.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM history_record),(SELECT count(*) FROM domain_events_outbox)`).Scan(&counts[0], &counts[1]); err != nil {
			t.Fatal(err)
		}
		return counts
	}
	before := snapshot()
	if _, err := IssueSigned(t.Context(), st, req, testNow); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("revoked to valid: %v", err)
	}
	if _, err := st.Exec(t.Context(), `UPDATE issued_credential SET status='valid', invalidated_at=NULL, invalidation_effective_date=NULL WHERE taxpayer=$1`, taxpayer); err == nil {
		t.Fatal("database allowed revoked serial to become valid")
	}
	if snapshot() != before {
		t.Fatal("invalid move changed history or outbox")
	}
}

func TestCredentialTransitionTable(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ from, to, action string }{
		{statusPending, StatusValid, "credential_issued"},
		{StatusValid, statusExpired, "credential_expired"},
		{StatusValid, StatusInvalid, "credential_revoked"},
		{statusExpired, StatusInvalid, "credential_revoked"},
		{StatusInvalid, StatusValid, ""},
		{statusExpired, StatusValid, ""},
		{StatusInvalid, statusExpired, ""},
		{StatusValid, StatusValid, ""},
	} {
		action, err := (Credential{Status: tc.from}).transition(tc.to)
		if action != tc.action || (tc.action == "") != errors.Is(err, domain.ErrConflict) {
			t.Fatalf("%s to %s: %s %v", tc.from, tc.to, action, err)
		}
	}
}

func TestRefundLapseThenRevocationKeepsSeparateHistory(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistryAdmin(t)
	const taxpayer = "refund-lifecycle"
	seedTaxpayer(t, st, taxpayer)
	signer, _ := e9aSigner(t)
	end := testNow.AddDate(0, 0, 1)
	after := end.AddDate(0, 0, 1)
	in := IssueInput{Kind: KindRefund, IssuanceKey: "refund-annual", Taxpayer: taxpayer, TIN: "synthetic", TaxType: "vat", RegistrationReference: "mission", EffectiveDate: testNow.Format(time.DateOnly), IssuedAt: testNow, ValidUntil: &end, Refund: &RefundTerms{Period: "annual", Signatories: []string{"A"}, Ceiling: "123.45"}}
	signed, err := signer.Sign(in)
	if err != nil {
		t.Fatal(err)
	}
	req := SignedIssueRequest{Kind: in.Kind, IssuanceKey: in.IssuanceKey, Taxpayer: taxpayer, TaxType: in.TaxType, RegistrationReference: in.RegistrationReference, EffectiveDate: in.EffectiveDate, IssuedAt: testNow, KeyID: signer.KeyID(), Signed: signed}
	if _, err := IssueSigned(t.Context(), st, req, testNow); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
			day := after.Format(time.DateOnly)
			if err := RecordExpiryTx(ctx, tx, day, after); err != nil {
				return err
			}
			return RevokeRefundTx(ctx, tx, in.RegistrationReference, day, after)
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	var states []string
	if err := st.QueryRow(t.Context(), `SELECT array_agg(previous_state||'/'||next_state ORDER BY id) FROM history_record WHERE basis_reference=$1`, signedReference(signed.Serial)).Scan(&states); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(states, []string{"pending/valid", "valid/expired", "expired/invalid"}) {
		t.Fatal(states)
	}
}

func TestSignedIssueRollsBackWhenHistoryFails(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistryAdmin(t)
	seedTaxpayer(t, st, "issuer")
	signer, _ := e9aSigner(t)
	req := e9aSignedIssueRequest(t, signer, "issue", "issuer")
	if _, err := st.Exec(t.Context(), `ALTER TABLE history_record ADD CHECK (action <> 'credential_issued')`); err != nil {
		t.Fatal(err)
	}
	err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := IssueSigned(ctx, tx, req, testNow)
		return err
	})
	if err == nil {
		t.Fatal("history write should have failed")
	}
	var count int
	if err := st.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM credential_stream)+(SELECT count(*) FROM issued_credential)+(SELECT count(*) FROM domain_events_outbox)`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("rows after rollback: %d, %v", count, err)
	}
}

func TestSupersessionRefusesStaleRevisionAndRollsBackWriteFailures(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistryAdmin(t)
	const taxpayer = "supersession"
	seedTaxpayer(t, st, taxpayer)
	signer, _ := e9aSigner(t)
	req := e9aSignedIssueRequest(t, signer, "original", taxpayer)
	first, err := IssueSigned(t.Context(), st, req, testNow)
	if err != nil {
		t.Fatal(err)
	}
	assertSupersessionRejectsStaleRevision(t, st, first, taxpayer, req.EffectiveDate)
	assertSupersessionRollsBackWriteFailures(t, st, taxpayer, req.EffectiveDate)
}

func assertSupersessionRejectsStaleRevision(t *testing.T, st *store.Store, first SignedRecord, taxpayer, effectiveDate string) {
	t.Helper()
	err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		for _, tc := range []struct {
			status   string
			revision int
		}{{StatusValid, 2}, {StatusInvalid, 1}} {
			item := currentCredential{Credential: Credential{Reference: first.Reference, Taxpayer: taxpayer, Status: tc.status}, revision: tc.revision}
			if _, err := revoke(ctx, tx, []currentCredential{item}, effectiveDate, testNow); !errors.Is(err, errTransition) {
				t.Fatalf("expected conflict with %s revision %d: %v", tc.status, tc.revision, err)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func assertSupersessionRollsBackWriteFailures(t *testing.T, st *store.Store, taxpayer, effectiveDate string) {
	t.Helper()
	for _, failure := range []string{
		`ALTER TABLE issued_credential ADD CHECK (status='valid')`,
		`ALTER TABLE credential_stream ADD CHECK (revision=1)`,
		`ALTER TABLE domain_events_outbox ADD CHECK (data->>'action'<>'credential_revoked')`,
	} {
		err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, failure); err != nil {
				t.Fatal(err)
			}
			_, err := SupersedeTx(ctx, tx, taxpayer, "", effectiveDate, testNow)
			return err
		})
		if err == nil {
			t.Fatalf("superseded despite %s", failure)
		}
		records, err := ListByTaxpayer(t.Context(), st, taxpayer)
		if err != nil || len(records) != 1 || records[0].Status != StatusValid {
			t.Fatalf("original after rollback: %v %v", records, err)
		}
	}
}

func TestCredentialChangesRequireUsableTransaction(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistryAdmin(t)
	if _, err := IssueSigned(t.Context(), signedRowsDB{}, SignedIssueRequest{}, testNow); err == nil {
		t.Fatal("accepted a nontransactional handle")
	}
	err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		day := testNow.Format(time.DateOnly)
		if err := RevokeRefundTx(cancelled, tx, "mission", day, testNow); err == nil {
			t.Fatal("revocation ignored cancellation")
		}
		if err := RecordExpiryTx(cancelled, tx, day, testNow); err == nil {
			t.Fatal("expiry ignored cancellation")
		}
		if _, err := SupersedeTx(cancelled, tx, "owner", "", day, testNow); err == nil {
			t.Fatal("replacement ignored cancellation")
		}
		return context.Canceled
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
