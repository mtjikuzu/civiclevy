package credential

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

var testNow = time.Date(2026, 6, 18, 12, 0, 0, 0, time.UTC)

func seedTaxpayer(t *testing.T, st *store.Store, reference string) {
	t.Helper()
	_, err := st.Exec(t.Context(),
		`INSERT INTO taxpayer (reference, party, tin, registered_on, status, created_at)
		 VALUES ($1, $2, $3, $4, 'active', $5)`,
		reference, "party-"+reference, reference+"-tin", "2026-06-01", testNow,
	)
	if err != nil {
		t.Fatalf("insert taxpayer %s: %v", reference, err)
	}
}

func TestIssueListAndInvalidateCredentials(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistry(t)
	seedTaxpayer(t, st, "taxpayer-1")
	seedTaxpayer(t, st, "taxpayer-2")

	seedCredentials(t, st)
	assertIssueValidation(t, st)

	before, err := ListByTaxpayer(t.Context(), st, "taxpayer-1")
	if err != nil || len(before) != 2 {
		t.Fatalf("credentials before invalidation = %+v/%v", before, err)
	}

	updated := invalidateTaxpayerCredentials(t, st)
	if len(updated) != 2 {
		t.Fatalf("invalidated credentials = %+v, want 2", updated)
	}
	assertInvalidatedCredentials(t, updated)

	after, err := ListByTaxpayer(t.Context(), st, "taxpayer-1")
	if err != nil || len(after) != 2 {
		t.Fatalf("credentials after invalidation = %+v/%v", after, err)
	}
	assertPersistedInvalidated(t, after)
	untouched, err := ListByTaxpayer(t.Context(), st, "taxpayer-2")
	if err != nil || len(untouched) != 1 || untouched[0].Status != StatusValid {
		t.Fatalf("other taxpayer credentials = %+v/%v", untouched, err)
	}
}

func seedCredentials(t *testing.T, st *store.Store) {
	t.Helper()
	first, err := Issue(t.Context(), st, IssueRequest{
		Reference: "cred-1", Taxpayer: "taxpayer-1", TaxType: "vat",
		Kind: KindTaxType, Serial: "SER-1", IssuedAt: testNow.Add(-time.Hour),
	}, testNow)
	if err != nil {
		t.Fatalf("issue first credential: %v", err)
	}
	if first.Status != StatusValid || first.TaxType != "vat" || first.Kind != KindTaxType ||
		first.Serial != "SER-1" || first.InvalidatedAt != nil {
		t.Fatalf("issued credential = %+v", first)
	}
	second, err := Issue(t.Context(), st, IssueRequest{
		Reference: "cred-2", Taxpayer: "taxpayer-1",
	}, testNow)
	if err != nil {
		t.Fatalf("issue second credential: %v", err)
	}
	if second.Kind != KindRegistration || second.Serial != "cred-2" {
		t.Fatalf("defaulted credential = %+v", second)
	}
	other, err := Issue(t.Context(), st, IssueRequest{
		Reference: "cred-other", Taxpayer: "taxpayer-2",
	}, testNow)
	if err != nil {
		t.Fatalf("issue other credential: %v", err)
	}
	if other.Taxpayer != "taxpayer-2" {
		t.Fatalf("other credential = %+v", other)
	}
}

func assertIssueValidation(t *testing.T, st *store.Store) {
	t.Helper()
	if _, err := Issue(t.Context(), st, IssueRequest{
		Reference: "cred-1", Taxpayer: "taxpayer-1",
	}, testNow); !errors.Is(err, ErrDuplicateCredential) {
		t.Fatalf("duplicate issue = %v, want ErrDuplicateCredential", err)
	}
	if _, err := Issue(t.Context(), nil, IssueRequest{Reference: "x", Taxpayer: "y"}, testNow); err == nil {
		t.Fatal("issue with nil database unexpectedly succeeded")
	}
	if _, err := Issue(t.Context(), st, IssueRequest{Reference: " ", Taxpayer: "taxpayer-1"}, testNow); err == nil {
		t.Fatal("issue without reference unexpectedly succeeded")
	}
}

func invalidateTaxpayerCredentials(t *testing.T, st *store.Store) []Credential {
	t.Helper()
	var updated []Credential
	err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		rows, err := InvalidateForTaxpayerTx(ctx, tx, "taxpayer-1", "2026-06-18", testNow)
		if err != nil {
			return err
		}
		updated = rows
		replay, err := InvalidateForTaxpayerTx(ctx, tx, "taxpayer-1", "2026-06-18", testNow.Add(time.Hour))
		if err != nil {
			return err
		}
		if len(replay) != 0 {
			t.Fatalf("replayed invalidation updated %d credentials, want 0", len(replay))
		}
		return nil
	})
	if err != nil {
		t.Fatalf("invalidate credentials: %v", err)
	}
	return updated
}

func assertInvalidatedCredentials(t *testing.T, updated []Credential) {
	t.Helper()
	for _, item := range updated {
		if item.Status != StatusInvalid || item.InvalidatedAt == nil ||
			!item.InvalidatedAt.Equal(testNow) || item.InvalidationEffectiveDate != "2026-06-18" {
			t.Fatalf("invalidated credential = %+v", item)
		}
	}
}

func assertPersistedInvalidated(t *testing.T, after []Credential) {
	t.Helper()
	for _, item := range after {
		if item.Status != StatusInvalid || item.InvalidationEffectiveDate != "2026-06-18" {
			t.Fatalf("persisted invalidated credential = %+v", item)
		}
	}
}

func TestCredentialValidationAndErrorPaths(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistry(t)
	seedTaxpayer(t, st, "taxpayer-3")
	assertListErrorPaths(t, st)
	assertInvalidationValidation(t, st)
	assertCanceledContextErrors(t, st)
	cred, err := Issue(t.Context(), st, IssueRequest{Reference: "cred-3", Taxpayer: "taxpayer-3"}, testNow)
	if err != nil || cred.Reference != "cred-3" {
		t.Fatalf("issue for canceled context test = %+v/%v", cred, err)
	}
	if domain.ErrConflict == nil {
		t.Fatal("domain conflict sentinel missing")
	}
}

func assertListErrorPaths(t *testing.T, st *store.Store) {
	t.Helper()
	if _, err := ListByTaxpayer(t.Context(), nil, "taxpayer-3"); err == nil {
		t.Fatal("list with nil database unexpectedly succeeded")
	}
	if blockers, err := ListByTaxpayer(t.Context(), st, "missing"); err != nil || len(blockers) != 0 {
		t.Fatalf("missing taxpayer credentials = %+v/%v", blockers, err)
	}
}

func assertInvalidationValidation(t *testing.T, st *store.Store) {
	t.Helper()
	if _, err := InvalidateForTaxpayerTx(t.Context(), nil, "taxpayer-3", "2026-06-18", testNow); err == nil {
		t.Fatal("invalidation without transaction unexpectedly succeeded")
	}
	err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		assertInvalidationRejects(ctx, t, tx)
		return nil
	})
	if err != nil {
		t.Fatalf("validation transaction: %v", err)
	}
}

func assertInvalidationRejects(ctx context.Context, t *testing.T, tx pgx.Tx) {
	t.Helper()
	if _, err := InvalidateForTaxpayerTx(ctx, tx, " ", "2026-06-18", testNow); err == nil {
		t.Fatal("invalidation without taxpayer unexpectedly succeeded")
	}
	if _, err := InvalidateForTaxpayerTx(ctx, tx, "taxpayer-3", "not-a-day", testNow); err == nil {
		t.Fatal("invalidation with invalid date unexpectedly succeeded")
	}
}

func assertCanceledContextErrors(t *testing.T, st *store.Store) {
	t.Helper()
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Issue(canceled, st, IssueRequest{Reference: "cred-x", Taxpayer: "taxpayer-3"}, testNow); err == nil {
		t.Fatal("canceled issue unexpectedly succeeded")
	}
	if _, err := ListByTaxpayer(canceled, st, "taxpayer-3"); err == nil {
		t.Fatal("canceled list unexpectedly succeeded")
	}
	if err := st.WithTx(t.Context(), func(_ context.Context, tx pgx.Tx) error {
		if _, err := InvalidateForTaxpayerTx(canceled, tx, "taxpayer-3", "2026-06-18", testNow); err == nil {
			t.Fatal("canceled invalidation unexpectedly succeeded")
		}
		return nil
	}); err != nil {
		t.Fatalf("canceled invalidation transaction: %v", err)
	}
}

func TestInvalidateForTaxTypeOnlyAffectsSelectedAccount(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistry(t)
	seedTaxpayer(t, st, "taxpayer-4")
	seedTaxTypeCredentials(t, st)
	assertTaxTypeTxRequired(t)
	updated := invalidateTaxTypeCredentials(t, st)
	if len(updated) != 1 || updated[0].Reference != "cred-vat-4" ||
		updated[0].Status != StatusInvalid || updated[0].InvalidationEffectiveDate != "2026-06-18" {
		t.Fatalf("invalidated tax type credentials = %+v, want only VAT", updated)
	}
	all, err := ListByTaxpayer(t.Context(), st, "taxpayer-4")
	if err != nil {
		t.Fatalf("list credentials: %v", err)
	}
	assertTaxTypeCredentialStates(t, all)
}

func seedTaxTypeCredentials(t *testing.T, st *store.Store) {
	t.Helper()
	for _, input := range []IssueRequest{
		{Reference: "cred-reg-4", Taxpayer: "taxpayer-4"},
		{Reference: "cred-vat-4", Taxpayer: "taxpayer-4", TaxType: "vat", Kind: KindTaxType},
		{Reference: "cred-income-4", Taxpayer: "taxpayer-4", TaxType: "income_tax", Kind: KindTaxType},
	} {
		if _, err := Issue(t.Context(), st, input, testNow); err != nil {
			t.Fatalf("issue %s: %v", input.Reference, err)
		}
	}
}

func assertTaxTypeTxRequired(t *testing.T) {
	t.Helper()
	if _, err := InvalidateForTaxTypeTx(t.Context(), nil, "taxpayer-4", "vat", "2026-06-18", testNow); err == nil {
		t.Fatal("tax type invalidation without transaction unexpectedly succeeded")
	}
}

func invalidateTaxTypeCredentials(t *testing.T, st *store.Store) []Credential {
	t.Helper()
	var updated []Credential
	err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		assertTaxTypeInvalidArgs(ctx, t, tx)
		var err error
		updated, err = invalidateTaxTypeTwice(ctx, tx)
		return err
	})
	if err != nil {
		t.Fatalf("invalidate tax type credentials: %v", err)
	}
	return updated
}

func assertTaxTypeInvalidArgs(ctx context.Context, t *testing.T, tx pgx.Tx) {
	t.Helper()
	for _, args := range [][3]string{
		{" ", "vat", "2026-06-18"},
		{"taxpayer-4", " ", "2026-06-18"},
		{"taxpayer-4", "vat", "not-a-day"},
	} {
		if _, err := InvalidateForTaxTypeTx(ctx, tx, args[0], args[1], args[2], testNow); err == nil {
			t.Fatalf("invalid tax type invalidation %+v unexpectedly succeeded", args)
		}
	}
}

func invalidateTaxTypeTwice(ctx context.Context, tx pgx.Tx) ([]Credential, error) {
	rows, err := InvalidateForTaxTypeTx(ctx, tx, "taxpayer-4", "vat", "2026-06-18", testNow)
	if err != nil {
		return nil, err
	}
	replay, err := InvalidateForTaxTypeTx(ctx, tx, "taxpayer-4", "vat", "2026-06-18", testNow.Add(time.Hour))
	if err != nil {
		return nil, err
	}
	if len(replay) != 0 {
		return nil, fmt.Errorf("replayed tax type invalidation updated %d credentials, want 0", len(replay))
	}
	return rows, nil
}

func assertTaxTypeCredentialStates(t *testing.T, all []Credential) {
	t.Helper()
	for _, item := range all {
		switch item.Reference {
		case "cred-vat-4":
			if item.Status != StatusInvalid || item.InvalidationEffectiveDate != "2026-06-18" {
				t.Fatalf("VAT credential = %+v, want invalid", item)
			}
		default:
			if item.Status != StatusValid {
				t.Fatalf("unrelated credential %s = %+v, want valid", item.Reference, item)
			}
		}
	}
}
