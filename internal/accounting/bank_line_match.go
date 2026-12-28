package accounting

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/idempotency"
)

// Bank statement line matching and explained-difference routes.
const (
	BankStatementLineMatchPath       = "/api/v1/bank-statement-lines/{line}/match"
	BankStatementLineExplanationPath = "/api/v1/bank-statement-lines/{line}/explanation"

	bankMatchManual                = "manual"
	lineAlreadyMatched             = "line_already_matched"
	matchAmountMismatch            = "match_amount_mismatch"
	statementLineField             = "/line"
	ledgerLinesField               = "/ledger_lines"
	explanationReasonField         = "/reason"
	bankLineMatchDescription       = "Treasury officers with reconcile_bank permission match or unmatch a bank statement line in their assigned office."
	bankLineExplanationDescription = "Treasury officers with reconcile_bank permission mark a bank statement line as an explained difference in their assigned office."
)

// BankStatementLineMatchRequest names the cash lines matched to one statement line.
type BankStatementLineMatchRequest struct {
	LedgerLines []string `json:"ledger_lines"`
}

// BankStatementLineExplanationRequest states why a statement line is an explained difference.
type BankStatementLineExplanationRequest struct {
	Reason string `json:"reason"`
}

type bankLineHandler struct {
	store *Store
	pack  *countrypack.Pack
}

func (h bankLineHandler) serveMatch(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost && r.Method != http.MethodDelete {
		w.Header().Set("Allow", "POST, DELETE")
		api.WriteProblem(w, r, api.Problem{Status: http.StatusMethodNotAllowed, Instance: api.RequestID(r.Context())})
		return
	}
	p, ok := auth.PrincipalFrom(r.Context())
	if !ok || p.ID == "" {
		api.WriteErrorProblem(w, r, domain.ErrUnauthorized)
		return
	}
	if h.store == nil {
		api.WriteErrorProblem(w, r, domain.ErrUnavailable)
		return
	}
	idempotency.New(h.store).Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.writeMatch(w, r, p)
	})).ServeHTTP(w, r)
}

func (h bankLineHandler) writeMatch(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	if err := h.authorize(p); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	line, err := parseStatementLineID(r.PathValue("line"))
	if err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	if r.Method == http.MethodDelete {
		result, err := h.removeStatementLineMatch(r.Context(), p, line)
		writeRequestResult(w, r, result, err)
		return
	}
	var body BankStatementLineMatchRequest
	if err := api.DecodeJSON(r, &body); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	ledgerLines, issues := parseLedgerLines(body.LedgerLines)
	if issues != nil {
		writeRequestResult(w, r, nil, issues)
		return
	}
	result, err := h.matchStatementLine(r.Context(), p, line, ledgerLines)
	writeRequestResult(w, r, result, err)
}

func (h bankLineHandler) serveExplanation(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, r, http.MethodPost)
		return
	}
	p, ok := auth.PrincipalFrom(r.Context())
	if !ok || p.ID == "" {
		api.WriteErrorProblem(w, r, domain.ErrUnauthorized)
		return
	}
	if h.store == nil {
		api.WriteErrorProblem(w, r, domain.ErrUnavailable)
		return
	}
	idempotency.New(h.store).Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.writeExplanation(w, r, p)
	})).ServeHTTP(w, r)
}

func (h bankLineHandler) writeExplanation(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	if err := h.authorize(p); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	line, err := parseStatementLineID(r.PathValue("line"))
	if err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	var body BankStatementLineExplanationRequest
	if err := api.DecodeJSON(r, &body); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	reason := strings.TrimSpace(body.Reason)
	if reason == "" {
		writeRequestResult(w, r, nil, requestIssues{{
			Pointer: explanationReasonField, Reason: string(domain.CodeInvalid),
			Detail: "Supply a reason for the explained difference.",
		}})
		return
	}
	result, err := h.explainStatementLine(r.Context(), p, line, reason)
	writeRequestResult(w, r, result, err)
}

func (h bankLineHandler) authorize(actor auth.Principal) error {
	if h.pack == nil || !hasAccountRole(actor, h.pack.Permissions[reconcileBank]) {
		return domain.NewForbidden(domain.ReasonRoleMissing, "/roles", "An accounting treasury role is required.")
	}
	if actor.Office == "" || !actor.OfficeScoped(actor.Office) {
		return domain.NewForbidden(domain.ReasonOfficeScope, "/office", "an assigned office is required")
	}
	return nil
}

func parseStatementLineID(raw string) (int64, error) {
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id < 1 {
		return 0, domain.ErrNotFound
	}
	return id, nil
}

func parseLedgerLines(raw []string) ([]int64, requestIssues) {
	if len(raw) == 0 {
		return nil, ledgerLinesIssue(string(domain.CodeInvalid), "Supply at least one cash line reference.")
	}
	ids := make([]int64, 0, len(raw))
	seen := make(map[int64]bool, len(raw))
	for _, ref := range raw {
		id, err := strconv.ParseInt(strings.TrimSpace(ref), 10, 64)
		if err != nil || id < 1 || seen[id] {
			return nil, ledgerLinesIssue(string(domain.CodeInvalid),
				"Each ledger_lines entry must be a distinct cash line reference.")
		}
		seen[id] = true
		ids = append(ids, id)
	}
	return ids, nil
}

func ledgerLinesIssue(reason, detail string) requestIssues {
	return requestIssues{{Pointer: ledgerLinesField, Reason: reason, Detail: detail}}
}

type statementLineLock struct {
	id          int64
	bankAccount string
	amountMinor int64
}

func loadStatementLine(ctx context.Context, tx pgx.Tx, id int64) (statementLineLock, error) {
	var line statementLineLock
	err := tx.QueryRow(ctx, `SELECT id, bank_account, amount_minor
		FROM bank_statement_line WHERE id = $1`, id).
		Scan(&line.id, &line.bankAccount, &line.amountMinor)
	if errors.Is(err, pgx.ErrNoRows) {
		return statementLineLock{}, domain.ErrNotFound
	}
	return line, err
}

func checkStatementLineUnlocked(ctx context.Context, tx pgx.Tx, line statementLineLock) error {
	if err := lockBankAccount(ctx, tx, line.bankAccount); err != nil {
		return err
	}
	var locked bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM locked_bank_line WHERE id=$1)`, line.id).Scan(&locked)
	if err != nil {
		return err
	}
	if locked {
		return domain.NewConflict(domain.ReasonReconciliationLocked, statementLineField,
			"An approved reconciliation locks matches in its range.")
	}
	return nil
}

func (h bankLineHandler) matchStatementLine(ctx context.Context, actor auth.Principal,
	lineID int64, ledgerIDs []int64,
) (BankStatementLine, error) {
	var result BankStatementLine
	err := h.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		line, err := prepareStatementLine(ctx, tx, lineID)
		if err != nil {
			return err
		}
		if err := requireUnmatchedStatementLine(ctx, tx, line.id,
			"The statement line already has a live match."); err != nil {
			return err
		}
		lines, err := validateMatchLedgerLines(ctx, tx, h.pack, line, ledgerIDs)
		if err != nil {
			return err
		}
		if err := insertManualMatches(ctx, tx, line.id, lines, actor); err != nil {
			return err
		}
		if err := setStatementLineState(ctx, tx, line.id, bankStatementLineMatched); err != nil {
			return err
		}
		result, err = selectStatementLine(ctx, tx, h.pack, line.id)
		return err
	})
	return result, err
}

func prepareStatementLine(ctx context.Context, tx pgx.Tx, lineID int64) (statementLineLock, error) {
	line, err := loadStatementLine(ctx, tx, lineID)
	if err != nil {
		return line, err
	}
	return line, checkStatementLineUnlocked(ctx, tx, line)
}

func requireUnmatchedStatementLine(ctx context.Context, tx pgx.Tx, lineID int64, detail string) error {
	matched, err := statementLineHasLiveMatch(ctx, tx, lineID)
	if err != nil {
		return err
	}
	if matched {
		return domain.NewConflict(lineAlreadyMatched, statementLineField, detail)
	}
	return nil
}

func insertManualMatches(ctx context.Context, tx pgx.Tx, lineID int64,
	lines []matchedLedgerLine, actor auth.Principal,
) error {
	for _, cash := range lines {
		if _, err := tx.Exec(ctx, `INSERT INTO bank_match (statement_line_id, ledger_line_id, method, actor)
			VALUES ($1, $2, $3, $4)`,
			lineID, cash.id, bankMatchManual, string(actor.ID)); err != nil {
			return bankMatchConflict(err)
		}
	}
	return nil
}

func setStatementLineState(ctx context.Context, tx pgx.Tx, lineID int64, state string) error {
	_, err := tx.Exec(ctx, `UPDATE bank_statement_line
		SET state = $2, explained_reason = NULL, explained_by = NULL, revision = revision + 1
		WHERE id = $1`, lineID, state)
	return err
}

type matchedLedgerLine struct {
	id            int64
	ledgerAccount string
	side          string
	amountMinor   int64
	locked        bool
}

func matchCandidates(ctx context.Context, tx pgx.Tx, bank string, ids []int64) ([]matchedLedgerLine, error) {
	rows, err := tx.Query(ctx, `SELECT l.id, l.ledger_account, l.side, l.amount_minor,
			EXISTS(SELECT FROM bank_reconciliation b WHERE b.bank_account=$2 AND b.state='approved_locked'
				AND e.effective_on BETWEEN b.from_on AND b.to_on)
		FROM ledger_line l JOIN ledger_entry e ON e.id=l.entry_id WHERE l.id = ANY($1) ORDER BY l.id`, ids, bank)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (matchedLedgerLine, error) {
		var cash matchedLedgerLine
		err := row.Scan(&cash.id, &cash.ledgerAccount, &cash.side, &cash.amountMinor, &cash.locked)
		return cash, err
	})
}

func (cash matchedLedgerLine) checkEligibility(ctx context.Context, tx pgx.Tx, chartAccount string) error {
	if cash.ledgerAccount != chartAccount {
		return ledgerLinesIssue(string(domain.CodeInvalid),
			"Every ledger line must name a cash line on the statement's bank account.")
	}
	if cash.locked {
		return domain.NewConflict(domain.ReasonReconciliationLocked, ledgerLinesField, "An approved reconciliation locks the cash line.")
	}
	matched, err := ledgerLineHasLiveMatch(ctx, tx, cash.id)
	if err != nil {
		return err
	}
	if matched {
		return domain.NewConflict(lineAlreadyMatched, ledgerLinesField,
			"The cash line already has a live match.")
	}
	return nil
}

func validateMatchLedgerLines(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack,
	line statementLineLock, ids []int64,
) ([]matchedLedgerLine, error) {
	chartAccount, ok := bankLedgerAccount(pack, line.bankAccount)
	if !ok {
		return nil, errUnknownBank
	}
	lines, err := matchCandidates(ctx, tx, line.bankAccount, ids)
	if err != nil {
		return nil, err
	}
	if len(lines) != len(ids) {
		return nil, ledgerLinesIssue(string(domain.CodeInvalid),
			"Every ledger line must name a cash line on the statement's bank account.")
	}
	var total int64
	for _, cash := range lines {
		if err := cash.checkEligibility(ctx, tx, chartAccount); err != nil {
			return nil, err
		}
		if cash.side == "debit" {
			total += cash.amountMinor
		} else {
			total -= cash.amountMinor
		}
	}
	if total != line.amountMinor {
		return nil, ledgerLinesIssue(matchAmountMismatch,
			"The cash lines must sum to the statement line amount.")
	}
	return lines, nil
}

func (h bankLineHandler) removeStatementLineMatch(ctx context.Context, actor auth.Principal,
	lineID int64,
) (BankStatementLine, error) {
	var result BankStatementLine
	err := h.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		line, err := prepareStatementLine(ctx, tx, lineID)
		if err != nil {
			return err
		}
		if err := removeLiveMatches(ctx, tx, line.id, actor); err != nil {
			return err
		}
		result, err = selectStatementLine(ctx, tx, h.pack, line.id)
		return err
	})
	return result, err
}

func removeLiveMatches(ctx context.Context, tx pgx.Tx, lineID int64, actor auth.Principal) error {
	matchIDs, err := statementLineLiveMatchIDs(ctx, tx, lineID)
	if err != nil {
		return err
	}
	for _, matchID := range matchIDs {
		if _, err := tx.Exec(ctx, `INSERT INTO bank_match_removal (match_id, actor) VALUES ($1, $2)`,
			matchID, string(actor.ID)); err != nil {
			return err
		}
	}
	if len(matchIDs) == 0 {
		return nil
	}
	return setStatementLineState(ctx, tx, lineID, bankStatementLineUnexplained)
}

func (h bankLineHandler) explainStatementLine(ctx context.Context, actor auth.Principal,
	lineID int64, reason string,
) (BankStatementLine, error) {
	var result BankStatementLine
	err := h.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		line, err := prepareStatementLine(ctx, tx, lineID)
		if err != nil {
			return err
		}
		if err := requireUnmatchedStatementLine(ctx, tx, line.id,
			"A matched statement line cannot be an explained difference."); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE bank_statement_line
			SET state = $2, explained_reason = $3, explained_by = $4, revision = revision + 1
			WHERE id = $1`, line.id, bankStatementLineExplained, reason, string(actor.ID)); err != nil {
			return err
		}
		result, err = selectStatementLine(ctx, tx, h.pack, line.id)
		return err
	})
	return result, err
}

func statementLineHasLiveMatch(ctx context.Context, tx pgx.Tx, lineID int64) (bool, error) {
	var matched bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(
		SELECT 1 FROM bank_match m
		WHERE m.statement_line_id = $1
		  AND NOT EXISTS (SELECT 1 FROM bank_match_removal r WHERE r.match_id = m.id))`, lineID).Scan(&matched)
	return matched, err
}

func ledgerLineHasLiveMatch(ctx context.Context, tx pgx.Tx, lineID int64) (bool, error) {
	var matched bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(
		SELECT 1 FROM bank_match m
		WHERE m.ledger_line_id = $1
		  AND NOT EXISTS (SELECT 1 FROM bank_match_removal r WHERE r.match_id = m.id))`, lineID).Scan(&matched)
	return matched, err
}

func statementLineLiveMatchIDs(ctx context.Context, tx pgx.Tx, lineID int64) ([]int64, error) {
	rows, err := tx.Query(ctx, `SELECT m.id FROM bank_match m
		WHERE m.statement_line_id = $1
		  AND NOT EXISTS (SELECT 1 FROM bank_match_removal r WHERE r.match_id = m.id)
		ORDER BY m.id`, lineID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}

func selectStatementLine(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack,
	lineID int64,
) (BankStatementLine, error) {
	var line BankStatementLine
	var id, amount int64
	err := tx.QueryRow(ctx, `SELECT l.id, l.entry_reference, to_char(l.value_on, 'YYYY-MM-DD'),
		l.amount_minor, l.reference_text, l.creditor_reference, l.return_reason_code,
		l.original_entry_reference, l.original_end_to_end_reference,
		l.state, l.revision, COALESCE(p.entry_reference, ''), COALESCE(l.explained_reason, '')
		FROM bank_statement_line l
		LEFT JOIN bank_statement_line p ON p.id = l.parent_line_id
		WHERE l.id = $1`, lineID).Scan(&id, &line.EntryReference, &line.ValueOn, &amount,
		&line.ReferenceText, &line.CreditorReference, &line.ReturnReasonCode,
		&line.OriginalEntryReference, &line.OriginalEndToEndReference,
		&line.State, &line.Revision, &line.BatchEntryReference,
		&line.ExplainedReason)
	if errors.Is(err, pgx.ErrNoRows) {
		return BankStatementLine{}, domain.ErrNotFound
	}
	if err != nil {
		return BankStatementLine{}, err
	}
	line.LineReference = strconv.FormatInt(id, 10)
	if err := formatLedgerAmounts(pack, ledgerAmount{amount, &line.Amount}); err != nil {
		return BankStatementLine{}, err
	}
	rows, err := tx.Query(ctx, `SELECT m.ledger_line_id FROM bank_match m
		WHERE m.statement_line_id = $1
		  AND NOT EXISTS (SELECT 1 FROM bank_match_removal r WHERE r.match_id = m.id)
		ORDER BY m.id`, id)
	if err != nil {
		return BankStatementLine{}, err
	}
	refs, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return BankStatementLine{}, err
	}
	for _, ref := range refs {
		line.LedgerLines = append(line.LedgerLines, strconv.FormatInt(ref, 10))
	}
	return line, nil
}

func bankMatchConflict(err error) error {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" ||
		pgErr.ConstraintName != "bank_match_ledger_line_live" {
		return err
	}
	return domain.NewConflict(lineAlreadyMatched, ledgerLinesField,
		"The cash line already has a live match.")
}
