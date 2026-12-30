package accounting

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestAccountReferenceQueryReadsAccountIdentity(t *testing.T) {
	t.Parallel()
	st := accountStore(t)
	pack := &countrypack.Pack{Currency: "local"}
	key := AccountKey{Registration: "reg-1", TaxType: "vat", Currency: pack.Currency}
	var account TaxpayerAccount
	err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		account, err = FindOrOpenAccount(ctx, tx, pack, key, "tp-1")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	q := AccountReferenceQuery{Store: st}
	got, err := q.AccountReference(t.Context(), account.Reference)
	if err != nil || got.AccountReference != account.Reference || got.RegistrationReference != "reg-1" ||
		got.TaxpayerReference != "tp-1" || got.TaxType != "vat" || got.Currency != pack.Currency {
		t.Fatalf("account reference = %+v, %v", got, err)
	}
	if _, err := q.AccountReference(t.Context(), "ACC-UNKNOWN"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("unknown account = %v", err)
	}
	if _, err := q.AccountReference(t.Context(), " "); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("blank account = %v", err)
	}
	if _, err := (AccountReferenceQuery{}).AccountReference(t.Context(), account.Reference); !errors.Is(err, ErrBalanceUnavailable) {
		t.Fatalf("missing store = %v", err)
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := q.AccountReference(cancelled, account.Reference); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled query = %v", err)
	}
}
