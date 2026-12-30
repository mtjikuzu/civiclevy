package accounting

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/mtjikuzu/civiclevy/internal/accounting/bankfile"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	bankStatementKind            = "bank_statement"
	bankStatementLoaded          = "loaded"
	bankStatementLineUnexplained = "unexplained"
	bankStatementLineMatched     = "matched"
	bankStatementLineExplained   = "explained"
	reconcileBank                = "reconcile_bank"
	reasonSequenceGap            = "sequence_gap"
	reasonOpeningBalanceChange   = "opening_balance_mismatch"
	statementFilePointer         = "/file"

	// BankStatementLoadedAction is the Accounting outbox action for a loaded bank file.
	BankStatementLoadedAction = "bank_statement_loaded"
	// BankStatementLoadedType is the CloudEvents type of a loaded bank file.
	BankStatementLoadedType = "io.civiclevy.accounting.bank_statement_loaded"
	// SchemaBankStatementLoaded identifies the versioned bank file load payload.
	SchemaBankStatementLoaded = "BankStatementLoaded"
)

// BankStatement is a loaded bank file with its entry lines. Statements carry
// opening and closing balances; notifications and intraday reports omit them.
type BankStatement struct {
	Reference      string              `json:"statement_reference"`
	BankAccount    string              `json:"bank_account"`
	Kind           string              `json:"kind"`
	SequenceNo     int                 `json:"sequence_no"`
	StatementOn    string              `json:"statement_on"`
	FileSHA256     string              `json:"file_sha256"`
	OpeningBalance string              `json:"opening_balance,omitempty"`
	ClosingBalance string              `json:"closing_balance,omitempty"`
	State          string              `json:"state"`
	Revision       int                 `json:"revision"`
	Lines          []BankStatementLine `json:"lines"`
}

// BankStatementLine is one signed entry from a bank file. BatchEntryReference
// names the batch entry that an itemised line belongs to. CreditorReference is
// a structured creditor reference separate from the free text.
// ReturnReasonCode and the original entry and end to end references describe
// a returned entry. LedgerLines lists the cash lines currently matched to it.
type BankStatementLine struct {
	LineReference             string   `json:"line_reference"`
	EntryReference            string   `json:"entry_reference"`
	BatchEntryReference       string   `json:"batch_entry_reference,omitempty"`
	ValueOn                   string   `json:"value_on"`
	Amount                    string   `json:"amount"`
	ReferenceText             string   `json:"reference_text"`
	CreditorReference         string   `json:"creditor_reference,omitempty"`
	ReturnReasonCode          string   `json:"return_reason_code,omitempty"`
	OriginalEntryReference    string   `json:"original_entry_reference,omitempty"`
	OriginalEndToEndReference string   `json:"original_end_to_end_reference,omitempty"`
	State                     string   `json:"state"`
	ExplainedReason           string   `json:"explained_reason,omitempty"`
	LedgerLines               []string `json:"ledger_lines,omitempty"`
	Revision                  int      `json:"revision"`
}

// BankStatementLoaded reports a bank file committed with its line count.
type BankStatementLoaded struct {
	domain.PayloadSchema
	StatementReference string             `json:"statement_reference"`
	BankAccount        string             `json:"bank_account"`
	Kind               string             `json:"kind"`
	LineCount          int                `json:"line_count"`
	RepeatedLines      []RepeatedBankLine `json:"repeated_lines,omitempty"`
}

// RepeatedBankLine preserves a new observation of an existing reconciliation
// line. Its own cursor lets readers resume after either report.
type RepeatedBankLine struct {
	ID          int64  `json:"id"`
	LineID      int64  `json:"line_id"`
	ValueOn     string `json:"value_on"`
	AmountMinor int64  `json:"amount_minor"`
}

// Schema identifies the versioned bank file load payload for the Accounting outbox.
func (s BankStatementLoaded) Schema() domain.PayloadSchema { return s.PayloadSchema }

type bankStatements struct {
	store       *Store
	pack        *countrypack.Pack
	writer      *audit.Writer
	clock       clock.Clock
	uploadLimit int64
}

func unknownBankIssue() requestIssues {
	return requestIssues{{Pointer: "/bank_account", Reason: errUnknownBank.Error(), Detail: "Choose a bank account from the pack."}}
}

func (s bankStatements) bankAccount(code string) (countrypack.BankAccount, bool) {
	for _, bank := range s.pack.Accounting.BankAccounts {
		if bank.Code == code {
			return bank, true
		}
	}
	return countrypack.BankAccount{}, false
}

func (s bankStatements) load(ctx context.Context, actorID, bankAccount, path, digest string) (BankStatement, error) {
	bank, ok := s.bankAccount(bankAccount)
	if !ok {
		return BankStatement{}, unknownBankIssue()
	}
	content, err := os.Open(path) //nolint:gosec // path is the server-created temporary upload file
	if err != nil {
		return BankStatement{}, err
	}
	defer func() { _ = content.Close() }()
	at := s.clock.Now().UTC().Truncate(time.Microsecond)
	var result BankStatement
	err = s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var txErr error
		result, txErr = s.loadInTx(ctx, tx, bankStatementLoad{
			actorID: actorID, bankAccount: bankAccount, statementFormat: bank.StatementFormat,
			digest: digest, content: content, at: at,
		})
		return txErr
	})
	if err != nil {
		return BankStatement{}, err
	}
	return result, nil
}

type bankStatementLoad struct {
	actorID         string
	bankAccount     string
	statementFormat string
	digest          string
	content         io.Reader
	at              time.Time
}

func (s bankStatements) loadInTx(ctx context.Context, tx pgx.Tx, load bankStatementLoad) (BankStatement, error) {
	if err := lockBankAccount(ctx, tx, load.bankAccount); err != nil {
		return BankStatement{}, err
	}
	loaded, err := statementFileLoaded(ctx, tx, load.bankAccount, load.digest)
	if err != nil || loaded {
		return BankStatement{}, err
	}
	batch := bankLineBatch{
		tx: tx, pack: s.pack, bankAccount: load.bankAccount, statementFormat: load.statementFormat,
		ids: make(map[string]int64),
	}
	sink := bankfile.StreamSink{
		Header: func(header bankfile.Statement) error {
			return batch.start(ctx, header, load.digest)
		},
		Line: func(line bankfile.Line) error {
			return batch.add(ctx, line)
		},
	}
	if _, err := bankfile.ParseStream(load.content, s.pack.FractionalDigits, sink); err != nil {
		return BankStatement{}, statementFileIssue(err)
	}
	if err := batch.flush(ctx); err != nil {
		return BankStatement{}, err
	}
	result := batch.result
	if err := publishBankStatementLoaded(ctx, tx, result, batch.repeated, load.at); err != nil {
		return BankStatement{}, err
	}
	if result.Kind != bankfile.KindStatement {
		return result, nil
	}
	if err := matchBankAccount(ctx, tx, s.pack, load.bankAccount, load.actorID); err != nil {
		return BankStatement{}, err
	}
	return s.selectStatement(ctx, tx, result.Reference)
}

func publishBankStatementLoaded(ctx context.Context, tx pgx.Tx, statement BankStatement,
	repeated []RepeatedBankLine, at time.Time,
) error {
	var sequence int
	if err := tx.QueryRow(ctx, `SELECT nextval('outbox_sequence_seq')`).Scan(&sequence); err != nil {
		return err
	}
	event := accountingEvent[BankStatementLoaded]{
		SpecVersion: cloudEventsVersion, Source: accountingSource, Type: BankStatementLoadedType,
		ID: "bank-statement-loaded:" + statement.Reference, Subject: statement.Reference,
		Time: at, Sequence: sequence, Revision: 1,
		Data: BankStatementLoaded{
			PayloadSchema:      domain.VersionOne(SchemaBankStatementLoaded),
			StatementReference: statement.Reference, BankAccount: statement.BankAccount,
			Kind: statement.Kind, LineCount: len(statement.Lines), RepeatedLines: repeated,
		},
	}
	var batch pgx.Batch
	event.enqueue(&batch)
	return tx.SendBatch(ctx, &batch).Close()
}

func statementFileIssue(err error) error {
	var issue *bankfile.Error
	if errors.As(err, &issue) {
		return requestIssues{{Pointer: issue.Pointer, Reason: issue.Reason, Detail: issue.Detail}}
	}
	return err
}

func checkStatementSequence(ctx context.Context, tx pgx.Tx, bankAccount string,
	parsed bankfile.Statement,
) error {
	lastSequence, lastClosing, hasPrevious, err := lastStatement(ctx, tx, bankAccount)
	if err != nil {
		return err
	}
	expected := 1
	if hasPrevious {
		expected = lastSequence + 1
	}
	if parsed.SequenceNo != expected {
		return requestIssues{{
			Pointer: "/sequence_no", Reason: reasonSequenceGap,
			Detail: fmt.Sprintf("Load the next statement in sequence, %d.", expected),
		}}
	}
	if hasPrevious && parsed.OpeningBalance != lastClosing {
		return requestIssues{{
			Pointer: "/opening_balance", Reason: reasonOpeningBalanceChange,
			Detail: "The opening balance must equal the previous statement's closing balance.",
		}}
	}
	return nil
}

func statementFileLoaded(ctx context.Context, tx pgx.Tx, bankAccount, digest string) (bool, error) {
	var loaded bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(
		SELECT FROM bank_statement WHERE bank_account=$1 AND file_sha256=$2)`,
		bankAccount, digest).Scan(&loaded)
	if err == nil && loaded {
		err = domain.NewConflict(domain.ReasonStatementAlreadyLoaded, statementFilePointer,
			"The bank file has already been loaded.")
	}
	return loaded, err
}

func lastStatement(ctx context.Context, tx pgx.Tx, bankAccount string) (int, int64, bool, error) {
	var sequence int
	var closing int64
	err := tx.QueryRow(ctx, `SELECT sequence_no, closing_balance_minor FROM bank_statement
		WHERE bank_account=$1 AND kind = 'statement'
		ORDER BY sequence_no DESC LIMIT 1`, bankAccount).Scan(&sequence, &closing)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, 0, false, nil
	}
	return sequence, closing, err == nil, err
}

const bankLineBatchSize = 250

type bankLineBatch struct {
	tx              pgx.Tx
	pack            *countrypack.Pack
	bankAccount     string
	statementFormat string
	statementID     int64
	sequenceNo      int
	ids             map[string]int64
	pending         []bankLinePending
	repeated        []RepeatedBankLine
	result          BankStatement
}

type bankLinePending struct {
	line     bankfile.Line
	amount   string
	parentID *int64
}

func (b *bankLineBatch) start(ctx context.Context, header bankfile.Statement, digest string) error {
	if !bankfile.FormatMatches(b.statementFormat, header.Format) {
		return requestIssues{{
			Pointer: statementFilePointer, Reason: bankfile.ReasonFileFormatUnknown,
			Detail: fmt.Sprintf("The bank account expects %s statement files, not %s.", b.statementFormat, header.Format),
		}}
	}
	if header.Kind == bankfile.KindStatement {
		if err := checkStatementSequence(ctx, b.tx, b.bankAccount, header); err != nil {
			return err
		}
	}
	id, result, err := insertBankStatementRow(ctx, b.tx, b.pack, b.bankAccount, header, digest)
	if err != nil {
		return err
	}
	b.statementID = id
	b.sequenceNo = header.SequenceNo
	b.result = result
	return nil
}

func insertBankStatementRow(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack,
	bankAccount string, parsed bankfile.Statement, digest string,
) (int64, BankStatement, error) {
	result := BankStatement{
		BankAccount: bankAccount, Kind: parsed.Kind, SequenceNo: parsed.SequenceNo,
		StatementOn: parsed.StatementOn, FileSHA256: digest, State: bankStatementLoaded,
		Revision: 1, Lines: []BankStatementLine{},
	}
	var opening, closing any
	if parsed.Kind == bankfile.KindStatement {
		if err := formatLedgerAmounts(pack,
			ledgerAmount{parsed.OpeningBalance, &result.OpeningBalance},
			ledgerAmount{parsed.ClosingBalance, &result.ClosingBalance}); err != nil {
			return 0, BankStatement{}, err
		}
		opening, closing = parsed.OpeningBalance, parsed.ClosingBalance
	}
	var id int64
	err := tx.QueryRow(ctx, `INSERT INTO bank_statement
		(bank_account, kind, sequence_no, statement_on, file_sha256,
		 opening_balance_minor, closing_balance_minor)
		VALUES ($1, $2, $3, $4::text::date, $5, $6, $7)
		RETURNING id, statement_reference`,
		bankAccount, parsed.Kind, parsed.SequenceNo, parsed.StatementOn, digest,
		opening, closing).Scan(&id, &result.Reference)
	if err != nil {
		return 0, BankStatement{}, bankStatementConflict(err)
	}
	return id, result, nil
}

func (b *bankLineBatch) add(ctx context.Context, line bankfile.Line) error {
	if line.BatchEntryReference != "" {
		if _, ok := b.ids[line.BatchEntryReference]; !ok {
			if err := b.flush(ctx); err != nil {
				return err
			}
		}
	}
	parentID, err := batchLineParent(b.ids, line.BatchEntryReference)
	if err != nil {
		return err
	}
	var amount string
	if err := formatLedgerAmounts(b.pack, ledgerAmount{line.Amount, &amount}); err != nil {
		return err
	}
	b.pending = append(b.pending, bankLinePending{line: line, amount: amount, parentID: parentID})
	if len(b.pending) >= bankLineBatchSize {
		return b.flush(ctx)
	}
	return nil
}

func (b *bankLineBatch) flush(ctx context.Context) error {
	if len(b.pending) == 0 {
		return nil
	}
	ids, err := b.insertPending(ctx)
	if err != nil {
		return err
	}
	for i, pending := range b.pending {
		id := ids[i]
		line := pending.line
		b.ids[line.EntryReference] = id
		b.result.Lines = append(b.result.Lines, BankStatementLine{
			LineReference:  strconv.FormatInt(id, 10),
			EntryReference: line.EntryReference, BatchEntryReference: line.BatchEntryReference,
			ValueOn: line.ValueOn, Amount: pending.amount, ReferenceText: line.ReferenceText,
			CreditorReference: line.CreditorReference, ReturnReasonCode: line.ReturnReasonCode,
			OriginalEntryReference:    line.OriginalEntryReference,
			OriginalEndToEndReference: line.OriginalEndToEndReference,
			State:                     bankStatementLineUnexplained, Revision: 1,
		})
	}
	b.pending = b.pending[:0]
	return nil
}

func (b *bankLineBatch) insertPending(ctx context.Context) ([]int64, error) {
	batch := &pgx.Batch{}
	for _, pending := range b.pending {
		batch.Queue(bankLineInsertSQL, b.statementID, b.bankAccount, b.sequenceNo,
			pending.line.EntryReference, pending.line.ValueOn, pending.line.Amount,
			pending.line.ReferenceText, pending.line.CreditorReference,
			pending.line.ReturnReasonCode, pending.line.OriginalEntryReference,
			pending.line.OriginalEndToEndReference, pending.parentID)
	}
	results := b.tx.SendBatch(ctx, batch)
	ids := make([]int64, len(b.pending))
	for i, pending := range b.pending {
		var cursor int64
		err := results.QueryRow().Scan(&ids[i], &cursor)
		if err != nil {
			_ = results.Close()
			return nil, bankStatementConflict(err)
		}
		if ids[i] != cursor {
			b.repeated = append(b.repeated, RepeatedBankLine{
				ID: cursor, LineID: ids[i], ValueOn: pending.line.ValueOn, AmountMinor: pending.line.Amount,
			})
		}
	}
	if err := results.Close(); err != nil {
		return nil, bankStatementConflict(err)
	}
	return ids, nil
}

// A conflict keeps the original reconciliation line. The identity allocated
// by this insert still orders the observation within this account's reports.
const bankLineInsertSQL = `WITH inserted AS (
	INSERT INTO bank_statement_line
	(statement_id, bank_account, sequence_no, entry_reference, value_on, amount_minor,
	 reference_text, creditor_reference, return_reason_code,
	 original_entry_reference, original_end_to_end_reference, parent_line_id)
	VALUES ($1, $2, $3, $4, $5::text::date, $6, $7, $8, $9, $10, $11, $12)
	ON CONFLICT (bank_account, sequence_no, entry_reference) DO NOTHING
	RETURNING id
)
SELECT id, id FROM inserted
UNION ALL
SELECT id, currval('bank_statement_line_id_seq') FROM bank_statement_line
WHERE bank_account=$2 AND sequence_no=$3 AND entry_reference=$4
  AND NOT EXISTS (SELECT FROM inserted)`

func batchLineParent(ids map[string]int64, batchReference string) (*int64, error) {
	if batchReference == "" {
		return nil, nil
	}
	id, ok := ids[batchReference]
	if !ok {
		return nil, requestIssues{{
			Pointer: statementFilePointer, Reason: bankfile.ReasonFileMalformed,
			Detail: "item line names an unknown batch entry " + batchReference + ".",
		}}
	}
	return &id, nil
}

func bankStatementConflict(err error) error {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" {
		return err
	}
	switch pgErr.ConstraintName {
	case "bank_statement_account_file":
		return domain.NewConflict(domain.ReasonStatementAlreadyLoaded, statementFilePointer,
			"The bank file has already been loaded.")
	case "bank_statement_account_sequence":
		return requestIssues{{
			Pointer: "/sequence_no", Reason: reasonSequenceGap,
			Detail: "The statement sequence number repeats or skips ahead.",
		}}
	case "bank_statement_line_entry_key":
		return requestIssues{{
			Pointer: "/lines", Reason: bankfile.ReasonDuplicateEntryReference,
			Detail: "Each statement line must have a unique entry_reference.",
		}}
	}
	return err
}

func (s bankStatements) read(ctx context.Context, actor auth.Principal, correlation, ref string) (BankStatement, error) {
	event := audit.Event{
		Actor: actor.ID, Office: string(actor.Office), Channel: audit.ChannelStaff,
		Correlation: correlation, TargetKind: bankStatementKind, Target: ref,
		Purpose: "read_bank_statement", Reason: reconcileBank,
	}
	var result BankStatement
	var denied error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		result, err = s.selectStatement(ctx, tx, ref)
		if errors.Is(err, domain.ErrNotFound) {
			denied = err
			event.Target = bankStatementKind
			event.Reason = string(domain.CodeNotFound)
			return s.writer.RecordReadDenied(ctx, tx, event)
		}
		if err != nil {
			return err
		}
		return s.writer.RecordRead(ctx, tx, event)
	})
	if err != nil || denied != nil {
		return BankStatement{}, errors.Join(err, denied)
	}
	return result, nil
}

func (s bankStatements) selectStatement(ctx context.Context, tx pgx.Tx, ref string) (BankStatement, error) {
	result := BankStatement{Lines: []BankStatementLine{}}
	var id int64
	var opening, closing pgtype.Int8
	err := tx.QueryRow(ctx, `SELECT id, statement_reference, bank_account, kind, sequence_no,
		to_char(statement_on, 'YYYY-MM-DD'), file_sha256,
		opening_balance_minor, closing_balance_minor, state, revision
		FROM bank_statement WHERE statement_reference=$1`, ref).
		Scan(&id, &result.Reference, &result.BankAccount, &result.Kind, &result.SequenceNo,
			&result.StatementOn, &result.FileSHA256, &opening, &closing,
			&result.State, &result.Revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return BankStatement{}, domain.ErrNotFound
	}
	if err != nil {
		return BankStatement{}, err
	}
	if opening.Valid && closing.Valid {
		if err := formatLedgerAmounts(s.pack,
			ledgerAmount{opening.Int64, &result.OpeningBalance},
			ledgerAmount{closing.Int64, &result.ClosingBalance}); err != nil {
			return BankStatement{}, err
		}
	}
	result.Lines, err = s.selectStatementLines(ctx, tx, id)
	return result, err
}

const bankLineSelect = `SELECT l.id, l.entry_reference, to_char(l.value_on, 'YYYY-MM-DD'),
	l.amount_minor, l.reference_text, l.creditor_reference, l.return_reason_code,
	l.original_entry_reference, l.original_end_to_end_reference,
	l.state, l.revision, COALESCE(p.entry_reference, ''), COALESCE(l.explained_reason, ''),
	ARRAY(SELECT m.ledger_line_id::text FROM bank_match m
		WHERE m.statement_line_id = l.id
		  AND NOT EXISTS (SELECT 1 FROM bank_match_removal r WHERE r.match_id = m.id)
		ORDER BY m.id)
	FROM bank_statement_line l
	LEFT JOIN bank_statement_line p ON p.id = l.parent_line_id`

func (s bankStatements) selectStatementLines(ctx context.Context, tx pgx.Tx, statementID int64) ([]BankStatementLine, error) {
	rows, err := tx.Query(ctx, bankLineSelect+` WHERE l.statement_id=$1 ORDER BY l.id`, statementID)
	if err != nil {
		return nil, err
	}
	return collectBankLines(rows, s.pack)
}

func collectBankLines(rows pgx.Rows, pack *countrypack.Pack) ([]BankStatementLine, error) {
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (BankStatementLine, error) {
		var line BankStatementLine
		var id, amount int64
		if err := row.Scan(&id, &line.EntryReference, &line.ValueOn, &amount,
			&line.ReferenceText, &line.CreditorReference, &line.ReturnReasonCode,
			&line.OriginalEntryReference, &line.OriginalEndToEndReference,
			&line.State, &line.Revision, &line.BatchEntryReference,
			&line.ExplainedReason, &line.LedgerLines); err != nil {
			return line, err
		}
		line.LineReference = strconv.FormatInt(id, 10)
		if len(line.LedgerLines) == 0 {
			line.LedgerLines = nil
		}
		return line, formatLedgerAmounts(pack, ledgerAmount{amount, &line.Amount})
	})
}
