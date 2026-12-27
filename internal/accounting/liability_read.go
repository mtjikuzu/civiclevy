package accounting

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type liabilityReader struct {
	accountReader
}

type liabilityComponent struct {
	Component string `json:"component"`
	Assessed  string `json:"assessed"`
	Cleared   string `json:"cleared"`
	Open      string `json:"open"`
}

type liabilitySummary struct {
	LiabilityReference string `json:"liability_reference"`
	AccountReference   string `json:"account_reference"`
	Origin             string `json:"origin"`
	OriginReference    string `json:"origin_reference"`
	PeriodStart        string `json:"period_start"`
	PeriodEnd          string `json:"period_end"`
	Settlement         string `json:"settlement"`
	NotifiedOn         string `json:"notified_on,omitempty"`
	DueOn              string `json:"due_on"`
	Revision           int    `json:"revision"`
	Assessed           string `json:"assessed"`
	Cleared            string `json:"cleared"`
	Open               string `json:"open"`
	Held               string `json:"held"`
	Collectable        string `json:"collectable"`
}

type liabilityDetail struct {
	liabilitySummary
	RegistrationReference string               `json:"registration_reference"`
	TaxpayerReference     string               `json:"taxpayer_reference"`
	TaxType               string               `json:"tax_type"`
	Currency              string               `json:"currency"`
	Components            []liabilityComponent `json:"components"`
	DueDates              []liabilityDueDate   `json:"due_dates"`
	Charges               []liabilityCharge    `json:"charges"`
	Holds                 []liabilityHold      `json:"holds"`
}

type liabilityDueDate struct {
	DueOn          string    `json:"due_on"`
	StatutoryDueOn string    `json:"statutory_due_on"`
	Cause          string    `json:"cause"`
	RecordedAt     time.Time `json:"recorded_at"`
}

type liabilityCharge struct {
	Component        string `json:"component"`
	CoversFrom       string `json:"covers_from"`
	CoversTo         string `json:"covers_to"`
	Basis            string `json:"basis"`
	Due              string `json:"due"`
	Posted           string `json:"posted"`
	Capped           bool   `json:"capped"`
	JournalReference string `json:"journal_reference"`
}

type liabilityHold struct {
	Source          string `json:"source"`
	Reference       string `json:"hold_reference"`
	Kind            string `json:"kind"`
	Amount          string `json:"amount"`
	StopsInterest   bool   `json:"stops_interest"`
	StopsPenalty    bool   `json:"stops_penalty"`
	StopsCollection bool   `json:"stops_collection"`
	EffectiveFrom   string `json:"effective_from"`
	EffectiveTo     string `json:"effective_to,omitempty"`
	State           string `json:"state"`
	Revision        int    `json:"revision"`
}

type liabilityHeader struct {
	id int64
	liabilitySummary
	registration string
	taxpayer     string
	taxType      string
	currency     string
}

type liabilityTotals struct {
	assessed, cleared, open int64
}

type liabilityHoldRecord struct {
	liabilityID     int64
	source          string
	reference       string
	kind            string
	amount          *int64
	stopsInterest   bool
	stopsPenalty    bool
	stopsCollection bool
	effectiveFrom   string
	effectiveTo     string
	state           string
	revision        int
}

type componentRecord struct {
	component     string
	debit, credit int64
}

const liabilityHeaderSelect = `SELECT l.id, l.liability_reference, a.account_reference,
	l.origin, l.origin_reference, to_char(l.period_start,'YYYY-MM-DD'),
	to_char(l.period_end,'YYYY-MM-DD'), l.settlement,
	coalesce(to_char(l.notified_on,'YYYY-MM-DD'),''),
	coalesce((SELECT to_char(d.due_on,'YYYY-MM-DD') FROM liability_due_date d
		WHERE d.liability_id=l.id ORDER BY d.recorded_at DESC, d.id DESC LIMIT 1),''),
	l.revision, a.registration_reference, a.taxpayer_reference, a.tax_type, a.currency
	FROM liability l JOIN taxpayer_account a ON a.id=l.account_id`

func (s liabilityReader) list(ctx context.Context, tx pgx.Tx, account string) ([]liabilitySummary, error) {
	headers, err := listLiabilityHeaders(ctx, tx, account)
	if err != nil {
		return nil, err
	}
	totals, err := accountLiabilityTotals(ctx, tx, account)
	if err != nil {
		return nil, err
	}
	holds, err := accountLiabilityHolds(ctx, tx, account)
	if err != nil {
		return nil, err
	}
	summaries := make([]liabilitySummary, 0, len(headers))
	for _, header := range headers {
		summary, err := s.summarize(header, totals[header.id], holds[header.id])
		if err != nil {
			return nil, err
		}
		summaries = append(summaries, summary)
	}
	return summaries, nil
}

func (s liabilityReader) detail(ctx context.Context, tx pgx.Tx, header liabilityHeader) (liabilityDetail, error) {
	components, totals, err := s.components(ctx, tx, header.id)
	if err != nil {
		return liabilityDetail{}, err
	}
	records, err := liabilityHolds(ctx, tx, header.id)
	if err != nil {
		return liabilityDetail{}, err
	}
	holds, err := s.holdViews(records, totals.open)
	if err != nil {
		return liabilityDetail{}, err
	}
	dueDates, err := liabilityDueDates(ctx, tx, header.id)
	if err != nil {
		return liabilityDetail{}, err
	}
	charges, err := s.charges(ctx, tx, header.id)
	if err != nil {
		return liabilityDetail{}, err
	}
	summary, err := s.summarize(header, totals, records)
	if err != nil {
		return liabilityDetail{}, err
	}
	return liabilityDetail{
		liabilitySummary:      summary,
		RegistrationReference: header.registration,
		TaxpayerReference:     header.taxpayer,
		TaxType:               header.taxType,
		Currency:              header.currency,
		Components:            components,
		DueDates:              dueDates,
		Charges:               charges,
		Holds:                 holds,
	}, nil
}

func (s liabilityReader) summarize(header liabilityHeader, totals liabilityTotals, holds []liabilityHoldRecord) (liabilitySummary, error) {
	summary := header.liabilitySummary
	held := heldFromHolds(totals.open, holds)
	collectable := totals.open - held
	err := formatLedgerAmounts(s.pack,
		ledgerAmount{totals.assessed, &summary.Assessed},
		ledgerAmount{totals.cleared, &summary.Cleared},
		ledgerAmount{totals.open, &summary.Open},
		ledgerAmount{held, &summary.Held},
		ledgerAmount{collectable, &summary.Collectable})
	return summary, err
}

func listLiabilityHeaders(ctx context.Context, tx pgx.Tx, account string) ([]liabilityHeader, error) {
	rows, err := tx.Query(ctx, liabilityHeaderSelect+`
		WHERE a.account_reference=$1 ORDER BY l.period_start, l.period_end, l.id`, account)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanLiabilityHeaderRow)
}

func findLiabilityHeader(ctx context.Context, tx pgx.Tx, reference string) (liabilityHeader, error) {
	var header liabilityHeader
	err := tx.QueryRow(ctx, liabilityHeaderSelect+` WHERE l.liability_reference=$1`, reference).Scan(
		&header.id, &header.LiabilityReference, &header.AccountReference, &header.Origin,
		&header.OriginReference, &header.PeriodStart, &header.PeriodEnd, &header.Settlement,
		&header.NotifiedOn, &header.DueOn, &header.Revision, &header.registration, &header.taxpayer,
		&header.taxType, &header.currency)
	if errors.Is(err, pgx.ErrNoRows) {
		return liabilityHeader{}, domain.ErrNotFound
	}
	return header, err
}

func scanLiabilityHeaderRow(row pgx.CollectableRow) (liabilityHeader, error) {
	var header liabilityHeader
	err := row.Scan(&header.id, &header.LiabilityReference, &header.AccountReference, &header.Origin,
		&header.OriginReference, &header.PeriodStart, &header.PeriodEnd, &header.Settlement,
		&header.NotifiedOn, &header.DueOn, &header.Revision, &header.registration, &header.taxpayer,
		&header.taxType, &header.currency)
	return header, err
}

type liabilityTotalRow struct {
	liabilityID int64
	totals      liabilityTotals
}

func accountLiabilityTotals(ctx context.Context, tx pgx.Tx, account string) (map[int64]liabilityTotals, error) {
	rows, err := tx.Query(ctx, `SELECT b.liability_id, sum(b.debit_minor)::bigint,
		sum(b.credit_minor)::bigint, sum(greatest(b.debit_minor-b.credit_minor,0))::bigint
		FROM liability_balance b JOIN liability l ON l.id=b.liability_id
		JOIN taxpayer_account a ON a.id=l.account_id
		WHERE a.account_reference=$1 GROUP BY b.liability_id`, account)
	if err != nil {
		return nil, err
	}
	records, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (liabilityTotalRow, error) {
		var record liabilityTotalRow
		err := row.Scan(&record.liabilityID, &record.totals.assessed,
			&record.totals.cleared, &record.totals.open)
		return record, err
	})
	if err != nil {
		return nil, err
	}
	totals := make(map[int64]liabilityTotals, len(records))
	for _, record := range records {
		totals[record.liabilityID] = record.totals
	}
	return totals, nil
}

func (s liabilityReader) components(ctx context.Context, tx pgx.Tx, liabilityID int64) ([]liabilityComponent, liabilityTotals, error) {
	rows, err := tx.Query(ctx, `SELECT component, debit_minor, credit_minor
		FROM liability_balance WHERE liability_id=$1 ORDER BY component`, liabilityID)
	if err != nil {
		return nil, liabilityTotals{}, err
	}
	records, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (componentRecord, error) {
		var record componentRecord
		err := row.Scan(&record.component, &record.debit, &record.credit)
		return record, err
	})
	if err != nil {
		return nil, liabilityTotals{}, err
	}
	components := make([]liabilityComponent, 0, len(records))
	var totals liabilityTotals
	for _, record := range records {
		open := openMinor(record.debit, record.credit)
		component := liabilityComponent{Component: record.component}
		err := formatLedgerAmounts(s.pack,
			ledgerAmount{record.debit, &component.Assessed},
			ledgerAmount{record.credit, &component.Cleared},
			ledgerAmount{open, &component.Open})
		if err != nil {
			return nil, liabilityTotals{}, err
		}
		components = append(components, component)
		totals.assessed += record.debit
		totals.cleared += record.credit
		totals.open += open
	}
	return components, totals, nil
}

func openMinor(debit, credit int64) int64 {
	return max(debit-credit, 0)
}

func heldFromHolds(open int64, holds []liabilityHoldRecord) int64 {
	if open <= 0 {
		return 0
	}
	var sum int64
	for _, hold := range holds {
		if hold.state != "active" {
			continue
		}
		if hold.amount == nil {
			return open
		}
		sum += *hold.amount
		if sum >= open {
			return open
		}
	}
	return sum
}

func accountLiabilityHolds(ctx context.Context, tx pgx.Tx, account string) (map[int64][]liabilityHoldRecord, error) {
	rows, err := tx.Query(ctx, liabilityHoldSelect+`
		JOIN taxpayer_account a ON a.id=l.account_id
		WHERE a.account_reference=$1 ORDER BY h.liability_id, h.id`, account)
	if err != nil {
		return nil, err
	}
	records, err := pgx.CollectRows(rows, scanLiabilityHoldRow)
	if err != nil {
		return nil, err
	}
	holds := make(map[int64][]liabilityHoldRecord)
	for _, record := range records {
		holds[record.liabilityID] = append(holds[record.liabilityID], record)
	}
	return holds, nil
}

const liabilityHoldSelect = `SELECT h.liability_id, h.source, h.hold_reference, h.kind, h.amount_minor,
	h.stops_interest, h.stops_penalty, h.stops_collection, h.effective_from,
	h.effective_to, h.state, h.revision
	FROM hold h JOIN liability l ON l.id=h.liability_id`

func liabilityHolds(ctx context.Context, tx pgx.Tx, liabilityID int64) ([]liabilityHoldRecord, error) {
	rows, err := tx.Query(ctx, liabilityHoldSelect+` WHERE h.liability_id=$1 ORDER BY h.id`, liabilityID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanLiabilityHoldRow)
}

func scanLiabilityHoldRow(row pgx.CollectableRow) (liabilityHoldRecord, error) {
	var record liabilityHoldRecord
	var amount pgtype.Int8
	var effectiveFrom time.Time
	var effectiveTo pgtype.Timestamptz
	err := row.Scan(&record.liabilityID, &record.source, &record.reference, &record.kind, &amount,
		&record.stopsInterest, &record.stopsPenalty, &record.stopsCollection,
		&effectiveFrom, &effectiveTo, &record.state, &record.revision)
	if amount.Valid {
		value := amount.Int64
		record.amount = &value
	}
	record.effectiveFrom = effectiveFrom.UTC().Format(time.RFC3339Nano)
	if effectiveTo.Valid {
		record.effectiveTo = effectiveTo.Time.UTC().Format(time.RFC3339Nano)
	}
	return record, err
}

func (s liabilityReader) holdViews(records []liabilityHoldRecord, open int64) ([]liabilityHold, error) {
	holds := make([]liabilityHold, 0, len(records))
	for _, record := range records {
		minor := open
		if record.amount != nil {
			minor = *record.amount
		}
		hold := liabilityHold{
			Source: record.source, Reference: record.reference, Kind: record.kind,
			StopsInterest: record.stopsInterest, StopsPenalty: record.stopsPenalty,
			StopsCollection: record.stopsCollection, EffectiveFrom: record.effectiveFrom,
			EffectiveTo: record.effectiveTo, State: record.state, Revision: record.revision,
		}
		if err := formatLedgerAmounts(s.pack, ledgerAmount{minor, &hold.Amount}); err != nil {
			return nil, err
		}
		holds = append(holds, hold)
	}
	return holds, nil
}

func liabilityDueDates(ctx context.Context, tx pgx.Tx, liabilityID int64) ([]liabilityDueDate, error) {
	rows, err := tx.Query(ctx, `SELECT to_char(due_on,'YYYY-MM-DD'),
		to_char(statutory_due_on,'YYYY-MM-DD'), cause, recorded_at
		FROM liability_due_date WHERE liability_id=$1 ORDER BY recorded_at, id`, liabilityID)
	if err != nil {
		return nil, err
	}
	dates, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (liabilityDueDate, error) {
		var date liabilityDueDate
		err := row.Scan(&date.DueOn, &date.StatutoryDueOn, &date.Cause, &date.RecordedAt)
		date.RecordedAt = date.RecordedAt.UTC()
		return date, err
	})
	if err != nil {
		return nil, err
	}
	return dates, nil
}

func (s liabilityReader) charges(ctx context.Context, tx pgx.Tx, liabilityID int64) ([]liabilityCharge, error) {
	rows, err := tx.Query(ctx, `SELECT c.component, to_char(c.covers_from,'YYYY-MM-DD'),
		to_char(c.covers_to,'YYYY-MM-DD'), c.basis_minor, c.due_minor, c.posted_minor, c.capped,
		j.journal_reference
		FROM charge c JOIN ledger_entry e ON e.id=c.entry_id JOIN ledger_journal j ON j.id=e.journal_id
		WHERE c.liability_id=$1 ORDER BY c.entry_id`, liabilityID)
	if err != nil {
		return nil, err
	}
	charges, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (liabilityCharge, error) {
		var charge liabilityCharge
		var basis, due, posted int64
		err := row.Scan(&charge.Component, &charge.CoversFrom, &charge.CoversTo,
			&basis, &due, &posted, &charge.Capped, &charge.JournalReference)
		if err != nil {
			return charge, err
		}
		err = formatLedgerAmounts(s.pack,
			ledgerAmount{basis, &charge.Basis},
			ledgerAmount{due, &charge.Due},
			ledgerAmount{posted, &charge.Posted})
		return charge, err
	})
	if err != nil {
		return nil, err
	}
	return charges, nil
}
