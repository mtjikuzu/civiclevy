package accounting

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	// RefundableBalancesPath searches accounts by refundable net credit.
	RefundableBalancesPath = "/api/v1/refundable-balances"
	refundableBalanceKind  = "refundable_balance"
)

// RefundableBalance is one account in the officer search, carrying the
// taxpayer's collectable debt and refundable net credit across all accounts.
type RefundableBalance struct {
	AccountReference      string `json:"account_reference"`
	RegistrationReference string `json:"registration_reference"`
	TaxpayerReference     string `json:"taxpayer_reference"`
	TaxType               string `json:"tax_type"`
	Currency              string `json:"currency"`
	Credit                string `json:"credit"`
	ReservedCredit        string `json:"reserved_credit"`
	AvailableCredit       string `json:"available_credit"`
	CollectableDebt       string `json:"collectable_debt"`
	RefundableNetCredit   string `json:"refundable_net_credit"`
}

// RefundableBalanceQuery is Accounting's published query behind Release 4's
// LedgerFacts port: CE-05 and the account credit facts it depends on.
type RefundableBalanceQuery struct {
	Store *Store
	Pack  *countrypack.Pack
}

// RefundableBalance returns a taxpayer's accounts with the collectable debt
// and refundable net credit across all of them at one recording cutoff.
func (q RefundableBalanceQuery) RefundableBalance(ctx context.Context, taxpayer string, cutoff time.Time) (ConsolidatedBalance, error) {
	if q.Store == nil || q.Pack == nil || strings.TrimSpace(taxpayer) == "" || cutoff.IsZero() {
		return ConsolidatedBalance{}, ErrBalanceUnavailable
	}
	var result ConsolidatedBalance
	err := q.Store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, balanceIsolation); err != nil {
			return err
		}
		sources, err := readBalanceSources(ctx, tx)
		if err != nil {
			return err
		}
		accounts, err := balanceAccounts(ctx, tx, taxpayer, q.Pack.Currency)
		if err != nil {
			return err
		}
		if len(accounts) == 0 {
			return domain.ErrNotFound
		}
		result = ConsolidatedBalance{
			Taxpayer: taxpayer, Currency: q.Pack.Currency,
			Cutoff: cutoff.UTC().Truncate(time.Microsecond), Accounts: accounts,
		}
		return result.calculateWith(ctx, tx, q.Pack, sources)
	})
	if err != nil {
		return ConsolidatedBalance{}, balanceFailure(err)
	}
	return result, nil
}

func parseRefundableMinimum(pack *countrypack.Pack, raw string) (domain.Money, *statementInputError) {
	minimum, err := pack.Money(raw)
	if err != nil {
		return domain.Money{}, &statementInputError{"/minimum", reasonRangeInvalid,
			"minimum must be a non-negative amount at the pack scale"}
	}
	return minimum, nil
}

type officeAccount struct {
	taxpayer string
	account  BalanceSnapshot
	inOffice bool
}

func (s accountReader) serveRefundableBalances(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		api.WriteProblem(w, r, api.Problem{Status: http.StatusMethodNotAllowed, Instance: api.RequestID(ctx)})
		return
	}
	actor, _ := auth.PrincipalFrom(ctx)
	rows, err := s.refundableBalances(ctx, AccountRead{Actor: actor, RequestID: api.RequestID(ctx)}, r.URL.Query())
	if err != nil {
		var input *statementInputError
		if errors.As(err, &input) {
			api.WriteProblem(w, r, api.Problem{
				Type: api.TypeBlank, Title: http.StatusText(http.StatusUnprocessableEntity),
				Status: http.StatusUnprocessableEntity, Instance: api.RequestID(ctx),
				Detail: api.SafeDetail(http.StatusUnprocessableEntity),
				Errors: []api.FieldError{{Pointer: input.pointer, Reason: input.reason, Detail: input.detail}},
			})
			return
		}
		writeBalanceProblem(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(rows)
}

// refundableBalances finds accounts in the officer's active office whose
// taxpayer has refundable net credit at or above the requested minimum. It
// requires every account of a taxpayer to be in that office, so a partial
// account list never understates collectable debt.
func (s accountReader) refundableBalances(ctx context.Context, r AccountRead, values url.Values) ([]RefundableBalance, error) {
	if s.store == nil {
		return nil, ErrBalanceUnavailable
	}
	officer := hasAccountRole(r.Actor, s.pack.Permissions[readAccount])
	var rows []RefundableBalance
	var denied *domain.Error
	var input *statementInputError
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		event, writer := s.refundableAudit(r)
		if refused := s.refundableAccess(r, officer); refused != nil {
			denied = refused
			event.Reason = string(refused.Reason())
			return writer.RecordReadDenied(ctx, tx, event)
		}
		minimum, minErr := parseRefundableMinimum(s.pack, values.Get("minimum"))
		if minErr != nil {
			input = minErr
			event.Reason = minErr.reason
			return writer.RecordReadDenied(ctx, tx, event)
		}
		if err := s.searchRefundable(ctx, tx, r.Actor.Office, minimum, &rows); err != nil {
			return err
		}
		return writer.RecordRead(ctx, tx, event)
	})
	if err != nil {
		return nil, err
	}
	if denied != nil {
		return nil, denied
	}
	if input != nil {
		return nil, input
	}
	return rows, nil
}

func (s accountReader) refundableAudit(r AccountRead) (audit.Event, *audit.Writer) {
	return audit.Event{
		Actor: r.Actor.ID, Office: string(r.Actor.Office), Channel: audit.ChannelStaff,
		Correlation: r.RequestID, TargetKind: refundableBalanceKind, Target: refundableBalanceKind,
		Purpose: readAccount, Reason: readAccount,
	}, audit.NewWriter(s.clock)
}

func (s accountReader) refundableAccess(r AccountRead, officer bool) *domain.Error {
	if !officer {
		return domain.NewForbidden(domain.ReasonRoleMissing, "/roles", "caller lacks an account read role")
	}
	if r.Actor.Office == "" || !r.Actor.OfficeScoped(r.Actor.Office) {
		return domain.NewForbidden(domain.ReasonOfficeScope, "/office", "an assigned office is required")
	}
	return nil
}

func (s accountReader) searchRefundable(ctx context.Context, tx pgx.Tx, office auth.Office, minimum domain.Money, out *[]RefundableBalance) error {
	if _, err := tx.Exec(ctx, balanceIsolation); err != nil {
		return err
	}
	sources, err := readBalanceSources(ctx, tx)
	if err != nil {
		return err
	}
	rows, err := s.refundableForOffice(ctx, tx, refundableQuery{
		office: office, minimum: minimum,
		cutoff: s.clock.Now().UTC().Truncate(time.Microsecond), sources: sources,
	})
	if err != nil {
		return err
	}
	*out = rows
	return nil
}

type refundableQuery struct {
	office  auth.Office
	minimum domain.Money
	cutoff  time.Time
	sources balanceSources
}

func (s accountReader) refundableForOffice(ctx context.Context, tx pgx.Tx, q refundableQuery) ([]RefundableBalance, error) {
	rows, err := tx.Query(ctx, `SELECT a.taxpayer_reference, a.account_reference, a.registration_reference,
			a.tax_type, a.currency, coalesce(v.office = $2, false)
		FROM taxpayer_account a
		LEFT JOIN registration_view v ON v.registration_reference=a.registration_reference
			AND v.taxpayer_reference=a.taxpayer_reference AND v.tax_type=a.tax_type
		WHERE a.currency=$1
		ORDER BY a.taxpayer_reference COLLATE "C", a.account_reference COLLATE "C"`,
		s.pack.Currency, q.office)
	if err != nil {
		return nil, err
	}
	groups, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (officeAccount, error) {
		var g officeAccount
		err := row.Scan(&g.taxpayer, &g.account.Reference, &g.account.Registration,
			&g.account.TaxType, &g.account.Currency, &g.inOffice)
		return g, err
	})
	if err != nil {
		return nil, err
	}
	result := make([]RefundableBalance, 0)
	for start := 0; start < len(groups); {
		end := start + 1
		for end < len(groups) && groups[end].taxpayer == groups[start].taxpayer {
			end++
		}
		accounts := make([]BalanceSnapshot, 0, end-start)
		allowed := true
		for _, g := range groups[start:end] {
			allowed = allowed && g.inOffice
			accounts = append(accounts, g.account)
		}
		if allowed {
			if err := s.appendRefundable(ctx, tx, &result, groups[start].taxpayer, accounts, q); err != nil {
				return nil, err
			}
		}
		start = end
	}
	return result, nil
}

func (s accountReader) appendRefundable(ctx context.Context, tx pgx.Tx, result *[]RefundableBalance, taxpayer string, accounts []BalanceSnapshot, q refundableQuery) error {
	b := ConsolidatedBalance{Taxpayer: taxpayer, Currency: s.pack.Currency, Cutoff: q.cutoff, Accounts: accounts}
	if err := b.calculateWith(ctx, tx, s.pack, q.sources); err != nil {
		return err
	}
	refundable, err := s.pack.Money(b.RefundableNetCredit)
	if err != nil {
		return err
	}
	if refundable.MinorUnits() < q.minimum.MinorUnits() {
		return nil
	}
	// The local office filter selects candidates. Recheck each qualifying
	// taxpayer before returning any account balances to the former office.
	if s.office == nil {
		return ErrBalanceUnavailable
	}
	current, err := s.office(ctx, taxpayer, q.office)
	if err != nil || current == "" {
		return ErrBalanceUnavailable
	}
	if current != q.office {
		return nil
	}
	for _, a := range b.Accounts {
		*result = append(*result, RefundableBalance{
			AccountReference: a.Reference, RegistrationReference: a.Registration,
			TaxpayerReference: b.Taxpayer, TaxType: a.TaxType, Currency: a.Currency,
			Credit: a.Credit, ReservedCredit: a.ReservedCredit, AvailableCredit: a.AvailableCredit,
			CollectableDebt: b.CollectableArrears, RefundableNetCredit: b.RefundableNetCredit,
		})
	}
	return nil
}
