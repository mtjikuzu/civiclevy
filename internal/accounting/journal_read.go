package accounting

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const journalKind = "ledger_journal"

type journalDetail struct {
	ledgerJournal
	RecordedAt    time.Time      `json:"recorded_at"`
	PostingPeriod string         `json:"posting_period"`
	Actor         string         `json:"actor"`
	PackVersion   string         `json:"pack_version"`
	Entries       []journalEntry `json:"entries"`
}

type journalEntry struct {
	Source            string        `json:"source"`
	Kind              string        `json:"kind"`
	BusinessReference string        `json:"business_reference"`
	EffectiveOn       string        `json:"effective_on"`
	Currency          string        `json:"currency"`
	Nil               bool          `json:"nil"`
	Reason            string        `json:"reason,omitempty"`
	Reverses          string        `json:"reverses_business_reference,omitempty"`
	Lines             []journalLine `json:"lines"`
}

type journalLine struct {
	Number        int    `json:"line_no"`
	LedgerAccount string `json:"ledger_account"`
	Side          string `json:"side"`
	Amount        string `json:"amount"`
	Account       string `json:"account_reference,omitempty"`
	Credit        string `json:"credit_reference,omitempty"`
	Liability     string `json:"liability_reference,omitempty"`
	Component     string `json:"component,omitempty"`
	TaxType       string `json:"tax_type,omitempty"`
	BankAccount   string `json:"bank_account,omitempty"`
}

func (s ledgerReader) journal(ctx context.Context, tx pgx.Tx, r ledgerRequest) (journalDetail, error) {
	var j journalDetail
	var id int64
	var target AccountRead
	// A voucher can name a taxpayer account even when all lines post to
	// general chart leaves. Require the target before releasing evidence.
	err := tx.QueryRow(ctx, `SELECT j.id, j.journal_reference, coalesce(j.voucher_number,''), j.recorded_at,
		j.posting_period, j.actor, j.pack_version, coalesce(j.reason_code,''), coalesce(j.evidence_sha256,''),
		coalesce(a.account_reference,''), coalesce(a.taxpayer_reference,''), coalesce(a.tax_type,'')
		FROM ledger_journal j
		LEFT JOIN request r ON r.voucher_number=j.voucher_number AND j.evidence_sha256 IS NOT NULL
		LEFT JOIN taxpayer_account a ON a.account_reference=r.payload->>'account_reference'
		WHERE j.journal_reference=$1 AND (j.evidence_sha256 IS NULL OR a.id IS NOT NULL)`, r.key).Scan(
		&id, &j.Reference, &j.Voucher, &j.RecordedAt, &j.PostingPeriod, &j.Actor, &j.PackVersion,
		&j.Reason, &j.Evidence, &target.Account, &target.Taxpayer, &target.TaxType)
	if errors.Is(err, pgx.ErrNoRows) {
		return j, domain.ErrNotFound
	}
	if err != nil {
		return j, err
	}
	j.RecordedAt = j.RecordedAt.UTC()
	accounts, err := s.readEntries(ctx, tx, id, &j, target)
	if err != nil {
		return j, err
	}
	// A journal is indivisible. Check all registrations before auditing any
	// successful account read, including a nil assessment with no lines.
	for _, a := range accounts {
		a.Actor = r.actor
		denied, err := a.checkOffice(ctx, tx, s.office)
		if err != nil {
			return j, err
		}
		if denied != nil {
			return j, denied
		}
	}
	for _, a := range accounts {
		if err := s.auditAccount(ctx, tx, r, a.Account); err != nil {
			return j, err
		}
	}
	return j, nil
}

func (s ledgerReader) readEntries(ctx context.Context, tx pgx.Tx, id int64, j *journalDetail, target AccountRead) ([]AccountRead, error) {
	rows, err := tx.Query(ctx, `SELECT e.id, e.source, e.kind, e.business_reference, to_char(e.effective_on,'YYYY-MM-DD'),
		e.currency, e.nil, e.reason, coalesce(original.business_reference,''),
		coalesce(l.line_no,0),coalesce(l.ledger_account,''),coalesce(l.side,''),coalesce(l.amount_minor,0),
		coalesce(a.account_reference,''),coalesce(b.liability_reference,''), coalesce(c.credit_reference,''),
		coalesce(l.component,''),coalesce(l.tax_type,''),coalesce(l.bank_account,''),
		coalesce(a.taxpayer_reference,''),coalesce(a.tax_type,'')
		FROM ledger_entry e
		LEFT JOIN ledger_entry original ON original.id=e.reverses_entry_id
		LEFT JOIN ledger_line l ON l.entry_id=e.id
		LEFT JOIN credit c ON c.id=l.credit_id
		LEFT JOIN assessment n ON e.nil AND n.entry_id=e.id
		LEFT JOIN liability b ON b.id=coalesce(l.liability_id, n.liability_id)
		LEFT JOIN taxpayer_account a ON a.id=coalesce(l.account_id, b.account_id)
		WHERE e.journal_id=$1 ORDER BY e.id, l.line_no`, id)
	if err != nil {
		return nil, err
	}
	var entryID, last, minor int64
	var e journalEntry
	var l journalLine
	var a AccountRead
	var accounts []AccountRead
	seen := map[string]bool{}
	if target.Account != "" {
		accounts = append(accounts, target)
		seen[target.Account] = true
	}
	_, err = pgx.ForEachRow(rows, []any{&entryID, &e.Source, &e.Kind, &e.BusinessReference, &e.EffectiveOn, &e.Currency, &e.Nil, &e.Reason, &e.Reverses,
		&l.Number, &l.LedgerAccount, &l.Side, &minor, &l.Account, &l.Liability, &l.Credit, &l.Component, &l.TaxType, &l.BankAccount, &a.Taxpayer, &a.TaxType}, func() error {
		if entryID != last {
			e.Lines = []journalLine{}
			j.Entries = append(j.Entries, e)
			last = entryID
		}
		if l.Account != "" && !seen[l.Account] {
			seen[l.Account] = true
			a.Account = l.Account
			accounts = append(accounts, a)
		}
		if e.Nil {
			return nil
		}
		if err := formatLedgerAmounts(s.pack, ledgerAmount{minor, &l.Amount}); err != nil {
			return err
		}
		current := &j.Entries[len(j.Entries)-1]
		current.Lines = append(current.Lines, l)
		return nil
	})
	return accounts, err
}
