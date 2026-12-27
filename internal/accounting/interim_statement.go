package accounting

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	reasonRangeInvalid     = "range_invalid"
	reasonCutoffInFuture   = "cutoff_in_future"
	reasonStatementInvalid = "invalid_format"
)

// AccountStatement is an interim statement for one taxpayer account across an
// effective-day range at an optional recording cutoff.
type AccountStatement struct {
	Account        string                 `json:"account_reference"`
	Currency       string                 `json:"currency"`
	From           string                 `json:"from"`
	To             string                 `json:"to"`
	AsOf           string                 `json:"as_of,omitempty"`
	RecordedBefore *time.Time             `json:"recorded_before,omitempty"`
	OpeningBalance string                 `json:"opening_balance"`
	Lines          []AccountStatementLine `json:"lines"`
	ClosingBalance string                 `json:"closing_balance"`
	WrittenOff     []StatementWriteOff    `json:"written_off,omitempty"`
}

// AccountStatementLine is one ledger line on the account in effective order.
type AccountStatementLine struct {
	JournalReference  string    `json:"journal_reference"`
	BusinessReference string    `json:"business_reference"`
	Source            string    `json:"source"`
	Kind              string    `json:"kind"`
	EffectiveOn       string    `json:"effective_on"`
	RecordedAt        time.Time `json:"recorded_at"`
	LineNo            int       `json:"line_no"`
	LedgerAccount     string    `json:"ledger_account"`
	Component         string    `json:"component,omitempty"`
	Debit             string    `json:"debit"`
	Credit            string    `json:"credit"`
}

type statementInputError struct {
	pointer string
	reason  string
	detail  string
}

func (e *statementInputError) Error() string { return e.reason }

type statementQuery struct {
	from, to       string
	asOf           *string
	recordedBefore *time.Time
}

func parseStatementQuery(values url.Values, now time.Time) (statementQuery, error) {
	from, err := time.Parse(time.DateOnly, values.Get("from"))
	if err != nil {
		return statementQuery{}, &statementInputError{"/from", reasonRangeInvalid, "from must be a date in YYYY-MM-DD format"}
	}
	to, err := time.Parse(time.DateOnly, values.Get("to"))
	if err != nil {
		return statementQuery{}, &statementInputError{"/to", reasonRangeInvalid, "to must be a date in YYYY-MM-DD format"}
	}
	if from.After(to) {
		return statementQuery{}, &statementInputError{"/from", reasonRangeInvalid, "from must not be after to"}
	}
	query := statementQuery{from: from.Format(time.DateOnly), to: to.Format(time.DateOnly)}
	if raw := values.Get("as_of"); raw != "" {
		asOf, err := time.Parse(time.DateOnly, raw)
		if err != nil {
			return statementQuery{}, &statementInputError{"/as_of", reasonRangeInvalid, "as_of must be a date in YYYY-MM-DD format"}
		}
		formatted := asOf.Format(time.DateOnly)
		query.asOf = &formatted
	}
	if raw := values.Get("recorded_before"); raw != "" {
		cutoff, err := time.Parse(time.RFC3339Nano, raw)
		if err != nil {
			return statementQuery{}, &statementInputError{"/recorded_before", reasonStatementInvalid, "recorded_before must be an RFC 3339 timestamp"}
		}
		cutoff = cutoff.UTC().Truncate(time.Microsecond)
		if cutoff.After(now.UTC()) {
			return statementQuery{}, &statementInputError{"/recorded_before", reasonCutoffInFuture, "recorded_before cannot be in the future"}
		}
		query.recordedBefore = &cutoff
	}
	return query, nil
}

func (s accountReader) readStatement(ctx context.Context, r AccountRead, values url.Values) (AccountStatement, error) {
	if s.store == nil {
		return AccountStatement{}, domain.ErrUnavailable
	}
	officer := hasAccountRole(r.Actor, s.pack.Permissions[readAccount])
	var result AccountStatement
	var denied *domain.Error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		visible, refusal, err := s.visibleAccounts(ctx, tx, r, "", officer)
		if err != nil {
			return err
		}
		denied = refusal
		if denied != nil {
			return r.auditRead(ctx, tx, s.clock, officer, denied)
		}
		query, err := parseStatementQuery(values, s.clock.Now())
		if err != nil {
			return err
		}
		result, err = s.buildStatement(ctx, tx, visible[0], query)
		return err
	})
	if err != nil {
		var input *statementInputError
		if errors.As(err, &input) {
			return AccountStatement{}, input
		}
		return AccountStatement{}, err
	}
	if denied != nil {
		return AccountStatement{}, denied
	}
	return result, nil
}

func (s accountReader) buildStatement(ctx context.Context, tx pgx.Tx, a accountSummary, q statementQuery) (AccountStatement, error) {
	opening, err := statementOpening(ctx, tx, a.Reference, q)
	if err != nil {
		return AccountStatement{}, err
	}
	lines, debit, credit, err := s.statementLines(ctx, tx, a.Reference, q)
	if err != nil {
		return AccountStatement{}, err
	}
	out := AccountStatement{
		Account: a.Reference, Currency: a.Currency, From: q.from, To: q.to,
		RecordedBefore: q.recordedBefore, Lines: lines,
	}
	if q.asOf != nil {
		out.AsOf = *q.asOf
	}
	day, cutoff := statementClosing(q, s.clock.Now())
	writtenOff, err := s.accountStatementWriteOffs(ctx, tx, a.Reference, day, cutoff)
	if err != nil {
		return AccountStatement{}, err
	}
	out.WrittenOff = writtenOff
	if err := formatLedgerAmounts(s.pack,
		ledgerAmount{opening, &out.OpeningBalance},
		ledgerAmount{opening + debit - credit, &out.ClosingBalance}); err != nil {
		return AccountStatement{}, err
	}
	return out, nil
}

func statementOpening(ctx context.Context, tx pgx.Tx, account string, q statementQuery) (int64, error) {
	var opening int64
	err := tx.QueryRow(ctx, `SELECT coalesce(sum(CASE WHEN l.side='debit' THEN l.amount_minor ELSE -l.amount_minor END),0)::bigint
		FROM taxpayer_account a
		JOIN ledger_line l ON l.account_id=a.id
		JOIN ledger_entry e ON e.id=l.entry_id
		JOIN ledger_journal j ON j.id=e.journal_id
		WHERE a.account_reference=$1 AND e.effective_on < $2::date
			AND ($3::text IS NULL OR e.effective_on <= $3::text::date)
			AND ($4::timestamptz IS NULL OR j.recorded_at <= $4::timestamptz)`,
		account, q.from, q.asOf, q.recordedBefore).Scan(&opening)
	return opening, err
}

func (s accountReader) statementLines(ctx context.Context, tx pgx.Tx, account string, q statementQuery) ([]AccountStatementLine, int64, int64, error) {
	rows, err := tx.Query(ctx, `SELECT j.journal_reference, e.business_reference, e.source, e.kind,
			to_char(e.effective_on,'YYYY-MM-DD'), j.recorded_at,
			l.line_no, l.ledger_account, l.component,
			CASE WHEN l.side='debit' THEN l.amount_minor ELSE 0 END::bigint,
			CASE WHEN l.side='credit' THEN l.amount_minor ELSE 0 END::bigint
		FROM taxpayer_account a
		JOIN ledger_line l ON l.account_id=a.id
		JOIN ledger_entry e ON e.id=l.entry_id
		JOIN ledger_journal j ON j.id=e.journal_id
		WHERE a.account_reference=$1 AND e.effective_on >= $2::date AND e.effective_on <= $3::date
			AND ($4::text IS NULL OR e.effective_on <= $4::text::date)
			AND ($5::timestamptz IS NULL OR j.recorded_at <= $5::timestamptz)
		ORDER BY e.effective_on, j.id, e.id, l.line_no`,
		account, q.from, q.to, q.asOf, q.recordedBefore)
	if err != nil {
		return nil, 0, 0, err
	}
	lines := make([]AccountStatementLine, 0)
	var debitTotal, creditTotal int64
	var line AccountStatementLine
	var recorded time.Time
	var debit, credit int64
	_, err = pgx.ForEachRow(rows, []any{
		&line.JournalReference, &line.BusinessReference, &line.Source, &line.Kind,
		&line.EffectiveOn, &recorded, &line.LineNo, &line.LedgerAccount, &line.Component, &debit, &credit,
	}, func() error {
		line.RecordedAt = recorded.UTC()
		if err := formatLedgerAmounts(s.pack, ledgerAmount{debit, &line.Debit}, ledgerAmount{credit, &line.Credit}); err != nil {
			return err
		}
		lines = append(lines, line)
		debitTotal += debit
		creditTotal += credit
		return nil
	})
	return lines, debitTotal, creditTotal, err
}

func (s accountReader) serveStatement(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	w.Header().Set("Cache-Control", "no-store")
	if !statementGET(w, r) {
		return
	}
	actor, _ := auth.PrincipalFrom(ctx)
	result, err := s.readStatement(ctx,
		AccountRead{Actor: actor, RequestID: api.RequestID(ctx), Account: r.PathValue("account")},
		r.URL.Query())
	writeStatementResult(w, r, result, err)
}

func statementGET(w http.ResponseWriter, r *http.Request) bool {
	if r.Method == http.MethodGet {
		return true
	}
	w.Header().Set("Allow", http.MethodGet)
	api.WriteProblem(w, r, api.Problem{Status: http.StatusMethodNotAllowed, Instance: api.RequestID(r.Context())})
	return false
}

func writeStatementResult(w http.ResponseWriter, r *http.Request, result any, err error) {
	if err != nil {
		var input *statementInputError
		if errors.As(err, &input) {
			api.WriteProblem(w, r, api.Problem{
				Type: api.TypeBlank, Title: http.StatusText(http.StatusUnprocessableEntity),
				Status: http.StatusUnprocessableEntity, Instance: api.RequestID(r.Context()),
				Detail: api.SafeDetail(http.StatusUnprocessableEntity),
				Errors: []api.FieldError{{Pointer: input.pointer, Reason: input.reason, Detail: input.detail}},
			})
			return
		}
		api.WriteErrorProblem(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(result)
}
