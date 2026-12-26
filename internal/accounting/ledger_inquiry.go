package accounting

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	inquiryKind = "ledger_inquiry"
	monthLayout = "2006-01"
)

var errInvalidPeriod = errors.New("period_invalid")

type ledgerInquiry struct {
	Code       string          `json:"code"`
	Period     string          `json:"period"`
	Currency   string          `json:"currency"`
	NormalSide string          `json:"normal_side"`
	Through    *string         `json:"through_journal_reference"`
	Months     []ledgerMonth   `json:"months"`
	Journals   []ledgerJournal `json:"journals,omitzero"`
	Subsidiary []ledgerShare   `json:"subsidiary,omitzero"`
}

type ledgerMonth struct {
	Period  string `json:"period"`
	Opening string `json:"opening"`
	Debits  string `json:"debits"`
	Credits string `json:"credits"`
	Closing string `json:"closing"`
}

type ledgerJournal struct {
	Reference string `json:"journal_reference"`
	Voucher   string `json:"voucher_number,omitempty"`
	Reason    string `json:"reason_code,omitempty"`
	Evidence  string `json:"evidence_sha256,omitempty"`
}

type ledgerShare struct {
	Account string `json:"account_reference,omitempty"`
	Balance string `json:"balance"`
}

func (s ledgerReader) inquiry(ctx context.Context, tx pgx.Tx, r ledgerRequest) (ledgerInquiry, error) {
	end, err := time.Parse(monthLayout, r.period)
	if err != nil || end.Year() == 0 {
		return ledgerInquiry{}, errInvalidPeriod
	}
	// Read the period totals, their committed checkpoint and the chart in
	// one snapshot, even if a worker finishes another page mid-inquiry.
	if _, err := tx.Exec(ctx, "SET TRANSACTION ISOLATION LEVEL REPEATABLE READ"); err != nil {
		return ledgerInquiry{}, err
	}
	result := ledgerInquiry{Code: r.key, Period: r.period, Currency: s.pack.Currency}
	through, taxpayerLevel, err := result.readCheckpoint(ctx, tx)
	if err != nil {
		return ledgerInquiry{}, err
	}
	result.Months, err = s.months(ctx, tx, result, end)
	if err != nil {
		return ledgerInquiry{}, err
	}
	if r.journals || r.voucher != "" || r.reference != "" {
		result.Journals, err = inquiryJournals(ctx, tx, r, through)
		if err != nil {
			return ledgerInquiry{}, err
		}
	}
	if r.subsidiary && taxpayerLevel {
		result.Subsidiary, err = s.shares(ctx, tx, r, result.NormalSide, through)
	}
	return result, err
}

// A run's upper bound can include uncounted journals. The latest nonempty
// checkpoint advances in the same transaction as each page of totals.
func (result *ledgerInquiry) readCheckpoint(ctx context.Context, tx pgx.Tx) (int64, bool, error) {
	var through int64
	var taxpayerLevel bool
	err := tx.QueryRow(ctx, `SELECT a.normal_side, a.taxpayer_level, coalesce(j.id,0), j.journal_reference
		FROM ledger_account a LEFT JOIN ledger_journal j ON j.id=(
			SELECT checkpoint::bigint FROM job_run WHERE kind=$2 AND checkpoint<>'' ORDER BY id DESC LIMIT 1
		) WHERE a.code=$1`, result.Code, periodTotals).Scan(&result.NormalSide, &taxpayerLevel, &through, &result.Through)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, domain.ErrNotFound
	}
	return through, taxpayerLevel, err
}

// Collapse earlier history into one opening row. Fill gaps before taking
// the running balance so months without postings still carry it forward.
func (s ledgerReader) months(ctx context.Context, tx pgx.Tx, inquiry ledgerInquiry, end time.Time) ([]ledgerMonth, error) {
	// The empty first key sorts before all posting months and holds the carry.
	const history = 12
	periods := make([]string, history+2)
	for back := 0; back <= history; back++ {
		periods[len(periods)-1-back] = end.AddDate(0, -back, 0).Format(monthLayout)
	}
	rows, err := tx.Query(ctx, ledgerTree+`, movement AS (
		SELECT CASE WHEN period < $2 THEN '' ELSE period END AS month,
			sum(debit_minor) AS debit, sum(credit_minor) AS credit
		FROM period_total JOIN tree ON ledger_account=tree.code WHERE period <= $3 GROUP BY 1
	), balances AS (
		SELECT month, coalesce(debit,0) AS dr, coalesce(credit,0) AS cr,
			sum(coalesce(debit-credit,0)) OVER (ORDER BY month) *
				CASE WHEN $5='debit' THEN 1 ELSE -1 END AS closing
		FROM unnest($4::text[]) AS calendar(month) LEFT JOIN movement USING (month)
	)
	SELECT month, lag(closing) OVER (ORDER BY month)::bigint, dr::bigint, cr::bigint, closing::bigint
	FROM balances ORDER BY month OFFSET 1`, inquiry.Code, periods[1], inquiry.Period, periods, inquiry.NormalSide)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (ledgerMonth, error) {
		var m ledgerMonth
		var opening, debit, credit, closing int64
		if err := row.Scan(&m.Period, &opening, &debit, &credit, &closing); err != nil {
			return m, err
		}
		for _, amount := range []struct {
			minor int64
			field *string
		}{
			{opening, &m.Opening}, {debit, &m.Debits}, {credit, &m.Credits}, {closing, &m.Closing},
		} {
			value, err := domain.NewMoney(inquiry.Currency, s.pack.FractionalDigits, amount.minor)
			if err != nil {
				return m, err
			}
			*amount.field = value.String()
		}
		return m, nil
	})
}

func inquiryJournals(ctx context.Context, tx pgx.Tx, r ledgerRequest, through int64) ([]ledgerJournal, error) {
	rows, err := tx.Query(ctx, ledgerTree+`
		SELECT j.journal_reference, coalesce(j.voucher_number,''),
			CASE WHEN v.office=$6 THEN j.reason_code ELSE '' END,
			CASE WHEN v.office=$6 THEN j.evidence_sha256 ELSE '' END
		FROM ledger_journal j
		LEFT JOIN request r ON r.voucher_number=j.voucher_number AND j.evidence_sha256 IS NOT NULL
		LEFT JOIN taxpayer_account a ON a.account_reference=r.payload->>'account_reference'
		LEFT JOIN registration_view v ON v.registration_reference=a.registration_reference
				AND v.tax_type=a.tax_type AND v.taxpayer_reference=a.taxpayer_reference
		WHERE j.posting_period=$2 AND j.id <= $3 AND ($4='' OR j.voucher_number=$4)
			AND ($5='' OR j.journal_reference=$5)
			AND EXISTS (SELECT FROM ledger_entry e JOIN ledger_line l ON l.entry_id=e.id
				JOIN tree ON tree.code=l.ledger_account WHERE e.journal_id=j.id)
		ORDER BY j.id`, r.key, r.period, through, r.voucher, r.reference, r.actor.Office)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[ledgerJournal])
}

// Keep the shared balance reconcilable without disclosing account references
// outside the officer's active office, including registrations not yet known.
func (s ledgerReader) shares(ctx context.Context, tx pgx.Tx, r ledgerRequest, side string, through int64) ([]ledgerShare, error) {
	rows, err := tx.Query(ctx, `SELECT CASE WHEN v.office=$4 THEN a.account_reference ELSE '' END AS account,
		sum(CASE WHEN l.side=$5 THEN l.amount_minor ELSE -l.amount_minor END)::bigint
		FROM ledger_line l JOIN ledger_entry e ON e.id=l.entry_id JOIN ledger_journal j ON j.id=e.journal_id
		JOIN taxpayer_account a ON a.id=l.account_id
		LEFT JOIN registration_view v ON v.registration_reference=a.registration_reference
			AND v.taxpayer_reference=a.taxpayer_reference AND v.tax_type=a.tax_type
		WHERE l.ledger_account=$1 AND j.posting_period <= $2 AND j.id <= $3
		GROUP BY 1 ORDER BY 1`, r.key, r.period, through, r.actor.Office, side)
	if err != nil {
		return nil, err
	}
	shares, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (ledgerShare, error) {
		var share ledgerShare
		var minor int64
		if err := row.Scan(&share.Account, &minor); err != nil {
			return share, err
		}
		value, err := domain.NewMoney(s.pack.Currency, s.pack.FractionalDigits, minor)
		share.Balance = value.String()
		return share, err
	})
	if err != nil {
		return nil, err
	}
	for _, share := range shares {
		if share.Account == "" {
			continue
		}
		if err := s.auditAccount(ctx, tx, r, share.Account); err != nil {
			return nil, err
		}
	}
	return shares, nil
}

func (s ledgerReader) auditAccount(ctx context.Context, tx pgx.Tx, r ledgerRequest, account string) error {
	return s.writer.RecordRead(ctx, tx, audit.Event{
		Actor: r.actor.ID, Office: string(r.actor.Office), Channel: audit.ChannelStaff, Correlation: r.requestID,
		TargetKind: "account", Target: account, Purpose: readAccount, Reason: readAccount,
	})
}
