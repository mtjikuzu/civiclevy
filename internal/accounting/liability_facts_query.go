package accounting

import (
	"context"
	"encoding/base64"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// OpenLiabilitiesQuery publishes the ledger's open liabilities with the fields
// the liability_settlement_changed event carries. It never writes.
type OpenLiabilitiesQuery struct {
	Store *Store
	Pack  *countrypack.Pack
}

// OpenLiability is one open liability at its account revision.
type OpenLiability struct {
	LiabilityReference    string            `json:"liability_reference"`
	AccountReference      string            `json:"account_reference"`
	RegistrationReference string            `json:"registration_reference"`
	TaxType               string            `json:"tax_type"`
	Currency              string            `json:"currency"`
	Origin                string            `json:"origin"`
	PeriodStart           string            `json:"period_start"`
	PeriodEnd             string            `json:"period_end"`
	DueDate               string            `json:"due_date"`
	Settlement            string            `json:"settlement"`
	OpenByComponent       map[string]string `json:"open_by_component"`
	Revision              int               `json:"revision"`
}

// OpenLiabilityPage is one page of open liabilities and the opaque cursor for
// the next page. NextCursor is empty on the last page.
type OpenLiabilityPage struct {
	Liabilities []OpenLiability `json:"liabilities"`
	NextCursor  string          `json:"next_cursor,omitempty"`
}

const openLiabilitiesSQL = `SELECT l.liability_reference, a.account_reference,
	a.registration_reference, a.tax_type, a.currency, l.origin,
	l.period_start::text, l.period_end::text,
	(SELECT due_on::text FROM liability_due_date WHERE liability_id=l.id
	 ORDER BY recorded_at DESC, id DESC LIMIT 1),
	l.settlement, a.revision,
	(SELECT jsonb_object_agg(component, greatest(debit_minor-credit_minor,0))
	   FROM liability_balance WHERE liability_id=l.id)
	FROM liability l JOIN taxpayer_account a ON a.id=l.account_id
	WHERE l.settlement IN ('open', 'part_settled')
	  AND ($1::text='' OR l.liability_reference COLLATE "C" > $1)
	ORDER BY l.liability_reference COLLATE "C"
	LIMIT $2`

type openLiabilityRow struct {
	reference, account, registration, taxType, currency, origin string
	periodStart, periodEnd, dueDate, settlement                 string
	revision                                                    int
	open                                                        map[string]int64
}

// OpenLiabilities returns open liabilities in liability reference order
// strictly after the opaque cursor.
func (q OpenLiabilitiesQuery) OpenLiabilities(ctx context.Context,
	cursor string, limit int,
) (OpenLiabilityPage, error) {
	if q.Store == nil || q.Pack == nil || limit < 1 {
		return OpenLiabilityPage{}, ErrBalanceUnavailable
	}
	after, err := decodeOpenLiabilityCursor(cursor)
	if err != nil {
		return OpenLiabilityPage{}, err
	}
	var page OpenLiabilityPage
	err = q.Store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, balanceIsolation); err != nil {
			return err
		}
		if _, err := readBalanceSources(ctx, tx); err != nil {
			return err
		}
		var readErr error
		page, readErr = q.read(ctx, tx, after, limit)
		return readErr
	})
	if err != nil {
		return OpenLiabilityPage{}, balanceFailure(err)
	}
	return page, nil
}

func (q OpenLiabilitiesQuery) read(ctx context.Context, tx pgx.Tx,
	after string, limit int,
) (OpenLiabilityPage, error) {
	rows, err := tx.Query(ctx, openLiabilitiesSQL, after, limit+1)
	if err != nil {
		return OpenLiabilityPage{}, err
	}
	records, err := pgx.CollectRows(rows, scanOpenLiabilityRow)
	if err != nil {
		return OpenLiabilityPage{}, err
	}
	more := len(records) > limit
	if more {
		records = records[:limit]
	}
	page := OpenLiabilityPage{Liabilities: make([]OpenLiability, 0, len(records))}
	for _, record := range records {
		fact, err := q.formatOpenLiability(record)
		if err != nil {
			return OpenLiabilityPage{}, err
		}
		page.Liabilities = append(page.Liabilities, fact)
	}
	if more && len(page.Liabilities) > 0 {
		page.NextCursor = encodeOpenLiabilityCursor(
			page.Liabilities[len(page.Liabilities)-1].LiabilityReference)
	}
	return page, nil
}

func scanOpenLiabilityRow(row pgx.CollectableRow) (openLiabilityRow, error) {
	var record openLiabilityRow
	err := row.Scan(&record.reference, &record.account, &record.registration,
		&record.taxType, &record.currency, &record.origin, &record.periodStart,
		&record.periodEnd, &record.dueDate, &record.settlement, &record.revision,
		&record.open)
	return record, err
}

func (q OpenLiabilitiesQuery) formatOpenLiability(record openLiabilityRow) (OpenLiability, error) {
	minor := record.open
	if len(minor) == 0 {
		minor = map[string]int64{planTaxComponent: 0}
	}
	open := make(map[string]string, len(minor))
	for component, value := range minor {
		money, err := domain.NewMoney(record.currency, q.Pack.FractionalDigits, value)
		if err != nil {
			return OpenLiability{}, err
		}
		open[component] = money.String()
	}
	return OpenLiability{
		LiabilityReference: record.reference, AccountReference: record.account,
		RegistrationReference: record.registration, TaxType: record.taxType,
		Currency: record.currency, Origin: record.origin,
		PeriodStart: record.periodStart, PeriodEnd: record.periodEnd,
		DueDate: record.dueDate, Settlement: record.settlement,
		OpenByComponent: open, Revision: record.revision,
	}, nil
}

func encodeOpenLiabilityCursor(reference string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(reference))
}

func decodeOpenLiabilityCursor(cursor string) (string, error) {
	if cursor == "" {
		return "", nil
	}
	decoded, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return "", ErrBalanceUnavailable
	}
	return string(decoded), nil
}
