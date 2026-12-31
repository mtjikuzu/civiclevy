package accounting

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// PlanFactsQuery is Accounting's published query behind Release 4's
// LedgerFacts port for plans. It answers what a plan decision needs to know
// about one account and never writes.
type PlanFactsQuery struct {
	Store *Store
	Pack  *countrypack.Pack
}

// PlanFacts is one account at a recording cutoff. ActivePlan is the same
// reference the registry reads from the balance answer, and Unpaid the same
// flag, so a plan decision and the registry never disagree. NotYetDue is the
// balance answer's assessed tax posted but not yet effective. PriorDefaults
// counts the account's earlier plans that were unwound.
type PlanFacts struct {
	AccountReference      string              `json:"account_reference"`
	RegistrationReference string              `json:"registration_reference"`
	TaxpayerReference     string              `json:"taxpayer_reference"`
	TaxType               string              `json:"tax_type"`
	Currency              string              `json:"currency"`
	Cutoff                time.Time           `json:"cutoff"`
	Revision              int                 `json:"revision"`
	ActivePlan            string              `json:"active_plan,omitempty"`
	Unpaid                bool                `json:"unpaid"`
	NotYetDue             string              `json:"not_yet_due"`
	PriorDefaults         int                 `json:"prior_defaults"`
	Liabilities           []PlanFactLiability `json:"liabilities"`
	Holds                 []PlanFactHold      `json:"holds"`
}

// PlanFactLiability is a liability with an amount still open. Instalment
// liabilities carry the reference of the plan that raised them.
type PlanFactLiability struct {
	LiabilityReference string            `json:"liability_reference"`
	Origin             string            `json:"origin"`
	PlanReference      string            `json:"plan_reference,omitempty"`
	DueDate            string            `json:"due_date,omitempty"`
	OpenByComponent    map[string]string `json:"open_by_component"`
}

// States of an instalment in a plan's whole list.
const (
	PlanInstalmentOpen    = "open"
	PlanInstalmentSettled = "settled"
	PlanInstalmentUnwound = "unwound"
)

// PlanInstalment is one instalment of a plan with its derived number and
// current state. Amount is the original capital and interest together.
type PlanInstalment struct {
	Number             int    `json:"number"`
	LiabilityReference string `json:"liability_reference"`
	DueDate            string `json:"due_date"`
	Amount             string `json:"amount"`
	State              string `json:"state"`
}

// PlanPosition is what Payments needs to adopt one plan reference the ledger
// already holds: the owning account's facts, the marker state and the whole
// instalment list in schedule order.
type PlanPosition struct {
	AccountReference      string           `json:"account_reference"`
	RegistrationReference string           `json:"registration_reference"`
	TaxpayerReference     string           `json:"taxpayer_reference"`
	TaxType               string           `json:"tax_type"`
	Currency              string           `json:"currency"`
	State                 string           `json:"state"`
	Instalments           []PlanInstalment `json:"instalments"`
}

// PlanFactHold is a hold in force at the cutoff.
type PlanFactHold struct {
	HoldReference      string     `json:"hold_reference"`
	Source             string     `json:"source"`
	Kind               string     `json:"kind"`
	LiabilityReference string     `json:"liability_reference,omitempty"`
	StopsInterest      bool       `json:"stops_interest"`
	StopsPenalty       bool       `json:"stops_penalty"`
	StopsCollection    bool       `json:"stops_collection"`
	EffectiveFrom      time.Time  `json:"effective_from"`
	EffectiveTo        *time.Time `json:"effective_to,omitempty"`
}

// PlanFacts reads one account's open liabilities, holds and active plan at an
// inclusive recording cutoff. An unknown account is not found, and evidence
// that is still being imported or reconciled is incomplete, never empty.
func (q PlanFactsQuery) PlanFacts(ctx context.Context, account string, cutoff time.Time) (PlanFacts, error) {
	if q.Store == nil || q.Pack == nil || strings.TrimSpace(account) == "" || cutoff.IsZero() {
		return PlanFacts{}, ErrBalanceUnavailable
	}
	var facts PlanFacts
	err := q.Store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		facts, err = q.read(ctx, tx, account, cutoff)
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return PlanFacts{}, domain.ErrNotFound
	}
	if err != nil {
		return PlanFacts{}, balanceFailure(err)
	}
	return facts, nil
}

// PlanInstalments reads the whole instalment list of one plan reference in
// instalment order, including settled and unwound instalments. A reference
// with no instalments has an empty list.
func (q PlanFactsQuery) PlanInstalments(ctx context.Context, planReference string) ([]PlanInstalment, error) {
	if q.Store == nil || q.Pack == nil || strings.TrimSpace(planReference) == "" {
		return nil, ErrBalanceUnavailable
	}
	var result []PlanInstalment
	err := q.Store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		result, err = q.readInstalments(ctx, tx, planReference)
		return err
	})
	if err != nil {
		return nil, balanceFailure(err)
	}
	return result, nil
}

func (q PlanFactsQuery) readInstalments(ctx context.Context, tx pgx.Tx, planReference string) ([]PlanInstalment, error) {
	if _, err := tx.Exec(ctx, balanceIsolation); err != nil {
		return nil, err
	}
	if _, err := readBalanceSources(ctx, tx); err != nil {
		return nil, err
	}
	return q.instalments(ctx, tx, 0, planReference)
}

// PlanPosition reads one plan reference's account facts, marker state and
// whole instalment list in schedule order. A reference the ledger does not
// hold is not found.
func (q PlanFactsQuery) PlanPosition(ctx context.Context, planReference string) (PlanPosition, error) {
	if q.Store == nil || q.Pack == nil || strings.TrimSpace(planReference) == "" {
		return PlanPosition{}, ErrBalanceUnavailable
	}
	var result PlanPosition
	err := q.Store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		result, err = q.readPosition(ctx, tx, planReference)
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return PlanPosition{}, domain.ErrNotFound
	}
	if err != nil {
		return PlanPosition{}, balanceFailure(err)
	}
	return result, nil
}

func (q PlanFactsQuery) readPosition(ctx context.Context, tx pgx.Tx,
	planReference string,
) (PlanPosition, error) {
	if _, err := tx.Exec(ctx, balanceIsolation); err != nil {
		return PlanPosition{}, err
	}
	if _, err := readBalanceSources(ctx, tx); err != nil {
		return PlanPosition{}, err
	}
	var result PlanPosition
	var accountID int64
	err := tx.QueryRow(ctx, `SELECT a.id, a.account_reference, a.registration_reference,
			a.taxpayer_reference, a.tax_type, a.currency, m.state
		FROM plan_marker m JOIN taxpayer_account a ON a.id=m.account_id
		WHERE m.plan_reference=$1`, planReference).Scan(
		&accountID, &result.AccountReference, &result.RegistrationReference,
		&result.TaxpayerReference, &result.TaxType, &result.Currency, &result.State)
	if err != nil {
		return PlanPosition{}, err
	}
	result.Instalments, err = q.instalments(ctx, tx, accountID, planReference)
	return result, err
}

// ActivePlanInstalments reads the whole instalment list of one account's
// active plan in instalment order. An account with no active plan has an
// empty list, and an unknown account is not found.
func (q PlanFactsQuery) ActivePlanInstalments(ctx context.Context, account string) ([]PlanInstalment, error) {
	if q.Store == nil || q.Pack == nil || strings.TrimSpace(account) == "" {
		return nil, ErrBalanceUnavailable
	}
	var result []PlanInstalment
	err := q.Store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		result, err = q.readActiveInstalments(ctx, tx, account)
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, balanceFailure(err)
	}
	return result, nil
}

func (q PlanFactsQuery) readActiveInstalments(ctx context.Context, tx pgx.Tx, account string) ([]PlanInstalment, error) {
	if _, err := tx.Exec(ctx, balanceIsolation); err != nil {
		return nil, err
	}
	if _, err := readBalanceSources(ctx, tx); err != nil {
		return nil, err
	}
	return q.activeInstalments(ctx, tx, account)
}

func (q PlanFactsQuery) activeInstalments(ctx context.Context, tx pgx.Tx, account string) ([]PlanInstalment, error) {
	var accountID int64
	err := tx.QueryRow(ctx, `SELECT id FROM taxpayer_account WHERE account_reference=$1 AND currency=$2`,
		account, q.Pack.Currency).Scan(&accountID)
	if err != nil {
		return nil, err
	}
	var planReference string
	err = tx.QueryRow(ctx, `SELECT plan_reference FROM plan_marker WHERE account_id=$1 AND state=$2`,
		accountID, planStateActive).Scan(&planReference)
	if errors.Is(err, pgx.ErrNoRows) {
		return []PlanInstalment{}, nil
	}
	if err != nil {
		return nil, err
	}
	return q.instalments(ctx, tx, accountID, planReference)
}

// instalments numbers the plan's liabilities from their stored due order and
// reads the latest due day, original amount and state of each.
func (q PlanFactsQuery) instalments(ctx context.Context, tx pgx.Tx, accountID int64, planReference string) ([]PlanInstalment, error) {
	rows, err := tx.Query(ctx, `SELECT row_number() OVER (ORDER BY l.period_start, l.id)::int,
			l.liability_reference,
			coalesce((SELECT due_on::text FROM liability_due_date WHERE liability_id=l.id
				ORDER BY recorded_at DESC, id DESC LIMIT 1),''),
			coalesce((SELECT sum(debit_minor) FROM liability_balance WHERE liability_id=l.id),0)::bigint,
			CASE WHEN EXISTS (SELECT FROM ledger_entry re JOIN ledger_line rl ON rl.entry_id=re.id
					WHERE rl.liability_id=l.id AND re.kind IN ($4,$5)) THEN 'unwound'
				WHEN l.settlement='settled' THEN 'settled'
				ELSE 'open' END
		FROM liability l
		WHERE l.origin=$2 AND l.origin_reference=$3 AND ($1::bigint=0 OR l.account_id=$1)
		ORDER BY l.period_start, l.id`,
		accountID, planKind, planReference, planCapitalReversalKind, planInterestReversal)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (PlanInstalment, error) {
		var item PlanInstalment
		var amount int64
		if err := row.Scan(&item.Number, &item.LiabilityReference, &item.DueDate, &amount, &item.State); err != nil {
			return item, err
		}
		money, err := domain.NewMoney(q.Pack.Currency, q.Pack.FractionalDigits, amount)
		if err != nil {
			return item, err
		}
		item.Amount = money.String()
		return item, nil
	})
}

func (q PlanFactsQuery) read(ctx context.Context, tx pgx.Tx, account string, cutoff time.Time) (PlanFacts, error) {
	if _, err := tx.Exec(ctx, balanceIsolation); err != nil {
		return PlanFacts{}, err
	}
	sources, err := readBalanceSources(ctx, tx)
	if err != nil {
		return PlanFacts{}, err
	}
	var b BalanceSnapshot
	var accountID int64
	var taxpayer string
	err = tx.QueryRow(ctx, `SELECT id,account_reference,registration_reference,tax_type,taxpayer_reference,currency
		FROM taxpayer_account WHERE account_reference=$1 AND currency=$2`,
		account, q.Pack.Currency).Scan(&accountID, &b.Reference, &b.Registration, &b.TaxType, &taxpayer, &b.Currency)
	if err != nil {
		return PlanFacts{}, err
	}
	if _, err := b.read(ctx, tx, q.Pack, cutoff, sources); err != nil {
		return PlanFacts{}, err
	}
	facts := PlanFacts{AccountReference: b.Reference, RegistrationReference: b.Registration,
		TaxpayerReference: taxpayer, TaxType: b.TaxType, Currency: b.Currency, Cutoff: b.Cutoff,
		Revision: b.Revision, ActivePlan: b.ActivePlan, Unpaid: b.Unpaid, NotYetDue: b.NotYetDue}
	if sources.plans {
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM plan_marker WHERE account_id=$1 AND state=$2`,
			accountID, planStateUnwound).Scan(&facts.PriorDefaults); err != nil {
			return PlanFacts{}, err
		}
	}
	if facts.Liabilities, err = q.openLiabilities(ctx, tx, b); err != nil {
		return PlanFacts{}, err
	}
	facts.Holds, err = holdsInForce(ctx, tx, b)
	return facts, err
}

// openLiabilities lists each liability whose components are still owed at the
// cutoff, in due order. Only effective lines count, as they do in the balance.
func (q PlanFactsQuery) openLiabilities(ctx context.Context, tx pgx.Tx, b BalanceSnapshot) ([]PlanFactLiability, error) {
	day := countrypack.StatutoryDay(q.Pack, b.Cutoff)
	rows, err := tx.Query(ctx, `SELECT li.liability_reference, li.origin,
			CASE WHEN li.origin=$4 THEN li.origin_reference ELSE '' END,
			coalesce((SELECT due_on::text FROM liability_due_date WHERE liability_id=li.id
				AND recorded_at <= $2 ORDER BY recorded_at DESC,id DESC LIMIT 1),''),
			l.component,
			sum(CASE l.side WHEN 'debit' THEN l.amount_minor ELSE -l.amount_minor END)::bigint
		FROM taxpayer_account a JOIN account_chain h ON h.account_id=a.id
		JOIN ledger_journal j ON j.id=h.journal_id
		JOIN ledger_entry e ON e.journal_id=j.id
		JOIN ledger_line l ON l.entry_id=e.id AND l.account_id=a.id
		JOIN liability li ON li.id=l.liability_id
		WHERE a.account_reference=$1 AND j.recorded_at <= $2 AND e.effective_on <= $3::text::date
		GROUP BY li.id, l.component
		HAVING sum(CASE l.side WHEN 'debit' THEN l.amount_minor ELSE -l.amount_minor END) > 0
		ORDER BY 4, li.id, l.component`, b.Reference, b.Cutoff, day, planKind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []PlanFactLiability
	for rows.Next() {
		var item PlanFactLiability
		var component string
		var open int64
		if err := rows.Scan(&item.LiabilityReference, &item.Origin, &item.PlanReference, &item.DueDate, &component, &open); err != nil {
			return nil, err
		}
		amount, err := domain.NewMoney(b.Currency, q.Pack.FractionalDigits, open)
		if err != nil {
			return nil, err
		}
		if n := len(result); n > 0 && result[n-1].LiabilityReference == item.LiabilityReference {
			result[n-1].OpenByComponent[component] = amount.String()
			continue
		}
		item.OpenByComponent = map[string]string{component: amount.String()}
		result = append(result, item)
	}
	return result, rows.Err()
}

func holdsInForce(ctx context.Context, tx pgx.Tx, b BalanceSnapshot) ([]PlanFactHold, error) {
	rows, err := tx.Query(ctx, `SELECT h.hold_reference, h.source, h.kind, coalesce(li.liability_reference,''),
			h.stops_interest, h.stops_penalty, h.stops_collection, h.effective_from, h.effective_to
		FROM accounting.hold h JOIN taxpayer_account a ON a.id=h.account_id
		LEFT JOIN liability li ON li.id=h.liability_id
		WHERE a.account_reference=$1 AND h.effective_from <= $2 AND (h.effective_to IS NULL OR h.effective_to > $2)
		ORDER BY h.id`, b.Reference, b.Cutoff)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (PlanFactHold, error) {
		var h PlanFactHold
		err := row.Scan(&h.HoldReference, &h.Source, &h.Kind, &h.LiabilityReference,
			&h.StopsInterest, &h.StopsPenalty, &h.StopsCollection, &h.EffectiveFrom, &h.EffectiveTo)
		return h, err
	})
}
