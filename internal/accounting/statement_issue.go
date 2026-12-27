package accounting

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	statementConsolidated = "consolidated"
	statementInterim      = "interim"
	reasonChannelUnknown  = "channel_unknown"
	reasonSubjectRequired = "subject_required"

	// StatementIssuedAction is the Accounting outbox action for an issued statement.
	StatementIssuedAction = "statement_issued"
	// StatementIssuedType is the CloudEvents type delivered to owner notices.
	StatementIssuedType = "io.civiclevy.accounting.statement_issued"
	// SchemaStatementIssued identifies the versioned statement issue payload.
	SchemaStatementIssued = "StatementIssued"
)

// StatementIssueRequest asks Accounting to fix and deliver a statement.
type StatementIssueRequest struct {
	TaxpayerReference     string `json:"taxpayer_reference,omitempty"`
	RegistrationReference string `json:"registration_reference,omitempty"`
	StatementType         string `json:"statement_type,omitempty"`
	TaxType               string `json:"tax_type,omitempty"`
	AccountReference      string `json:"account_reference,omitempty"`
	From                  string `json:"from"`
	To                    string `json:"to"`
	AsOf                  string `json:"as_of,omitempty"`
	RecordedBefore        string `json:"recorded_before,omitempty"`
	Cutoff                string `json:"cutoff,omitempty"`
	Channel               string `json:"channel"`
}

// StatementIssue is one fixed statement with its rendered document and digest.
type StatementIssue struct {
	IssueReference        string    `json:"issue_reference"`
	StatementType         string    `json:"statement_type"`
	TaxpayerReference     string    `json:"taxpayer_reference"`
	RegistrationReference string    `json:"registration_reference,omitempty"`
	TaxType               string    `json:"tax_type,omitempty"`
	From                  string    `json:"from"`
	To                    string    `json:"to"`
	AsOf                  string    `json:"as_of,omitempty"`
	Cutoff                time.Time `json:"cutoff"`
	OpeningBalance        string    `json:"opening_balance"`
	ClosingBalance        string    `json:"closing_balance"`
	Channel               string    `json:"channel"`
	DocumentSHA256        string    `json:"document_sha256"`
	Document              []byte    `json:"document"`
}

type statementIssueDraft struct {
	actor         auth.Principal
	requestID     string
	request       StatementIssueRequest
	channel       string
	taxpayer      string
	registration  string
	statementType string
	query         statementQuery
	cutoff        time.Time
}

// StatementIssued reports a fixed statement document for delivery.
type StatementIssued struct {
	domain.PayloadSchema
	IssueReference    string    `json:"issue_reference"`
	TaxpayerReference string    `json:"taxpayer_reference"`
	StatementType     string    `json:"statement_type"`
	From              string    `json:"from"`
	To                string    `json:"to"`
	Cutoff            time.Time `json:"cutoff"`
	Channel           string    `json:"channel"`
	DocumentSHA256    string    `json:"document_sha256"`
	Document          []byte    `json:"document"`
}

// Schema identifies the versioned statement issue payload for the Accounting outbox.
func (s StatementIssued) Schema() domain.PayloadSchema { return s.PayloadSchema }

// StatementIssuer fixes and delivers statements for a taxpayer or registration.
type StatementIssuer struct {
	store  *Store
	pack   *countrypack.Pack
	clock  clock.Clock
	lookup ScopeLookup
}

// NewStatementIssuer builds the Accounting statement issuer.
func NewStatementIssuer(st *Store, pack *countrypack.Pack, c clock.Clock, lookup ScopeLookup) StatementIssuer {
	return StatementIssuer{store: st, pack: pack, clock: c, lookup: lookup}
}

// Issue validates the request, fixes the statement at its recording cutoff,
// renders and stores it, and publishes the delivery event.
func (s StatementIssuer) Issue(ctx context.Context, actor auth.Principal, requestID string, req StatementIssueRequest) (StatementIssue, error) {
	if s.store == nil || s.pack == nil || s.clock == nil {
		return StatementIssue{}, domain.ErrUnavailable
	}
	channel := strings.TrimSpace(req.Channel)
	if !slices.Contains(s.pack.Accounting.Statements.DeliveryChannels, channel) {
		return StatementIssue{}, requestIssues{{
			Pointer: "/channel", Reason: reasonChannelUnknown,
			Detail: "Choose a statement delivery channel from the current pack.",
		}}
	}
	taxpayer := strings.TrimSpace(req.TaxpayerReference)
	registration := strings.TrimSpace(req.RegistrationReference)
	if taxpayer == "" && registration == "" {
		return StatementIssue{}, requestIssues{{
			Pointer: "/taxpayer_reference", Reason: reasonSubjectRequired,
			Detail: "Supply a taxpayer reference or a registration reference.",
		}}
	}
	query, err := statementIssueQuery(req, s.clock.Now())
	if err != nil {
		return StatementIssue{}, err
	}
	statementType, err := statementIssueType(req, taxpayer, registration)
	if err != nil {
		return StatementIssue{}, err
	}
	now := s.clock.Now().UTC().Truncate(time.Microsecond)
	cutoff := now
	if query.recordedBefore != nil {
		cutoff = *query.recordedBefore
	} else {
		query.recordedBefore = &cutoff
	}
	draft := statementIssueDraft{
		actor: actor, requestID: requestID, request: req, channel: channel,
		taxpayer: taxpayer, registration: registration, statementType: statementType,
		query: query, cutoff: cutoff,
	}
	var result StatementIssue
	err = s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		result, err = s.issueTx(ctx, tx, draft)
		return err
	})
	if err != nil {
		return StatementIssue{}, err
	}
	return result, nil
}

func statementIssueQuery(req StatementIssueRequest, now time.Time) (statementQuery, error) {
	values := url.Values{}
	values.Set("from", req.From)
	values.Set("to", req.To)
	if req.AsOf != "" {
		values.Set("as_of", req.AsOf)
	}
	recordedBefore := strings.TrimSpace(req.RecordedBefore)
	if recordedBefore == "" {
		recordedBefore = strings.TrimSpace(req.Cutoff)
	}
	if recordedBefore != "" {
		values.Set("recorded_before", recordedBefore)
	}
	return parseStatementQuery(values, now)
}

func statementIssueType(req StatementIssueRequest, taxpayer, registration string) (string, error) {
	statementType := strings.ToLower(strings.TrimSpace(req.StatementType))
	if statementType == "" {
		if (registration != "" && taxpayer == "") || strings.TrimSpace(req.AccountReference) != "" ||
			strings.TrimSpace(req.TaxType) != "" {
			return statementInterim, nil
		}
		return statementConsolidated, nil
	}
	if statementType != statementInterim && statementType != statementConsolidated {
		return "", requestIssues{{
			Pointer: "/statement_type", Reason: string(domain.CodeInvalid),
			Detail: "Choose an interim or consolidated statement.",
		}}
	}
	return statementType, nil
}

func (s StatementIssuer) issueTx(ctx context.Context, tx pgx.Tx, draft statementIssueDraft) (StatementIssue, error) {
	resolved, err := resolveStatementTaxpayer(ctx, tx, draft.taxpayer, draft.registration)
	if err != nil {
		return StatementIssue{}, err
	}
	draft.taxpayer = resolved
	issuedAt := s.clock.Now().UTC().Truncate(time.Microsecond)
	var number int64
	if err := tx.QueryRow(ctx, `SELECT nextval('statement_issue_reference_seq')`).Scan(&number); err != nil {
		return StatementIssue{}, err
	}
	reference := fmt.Sprintf("SI-%d", number)
	opening, closing, document, taxType, issuedRegistration, err := s.buildStatementDocument(
		ctx, tx, reference, draft)
	if err != nil {
		return StatementIssue{}, err
	}
	hash := fmt.Sprintf("%x", sha256.Sum256(document))
	var asOf any
	if draft.query.asOf != nil {
		asOf = *draft.query.asOf
	}
	_, err = tx.Exec(ctx, `INSERT INTO statement_issue
		(issue_reference,subject,registration_reference,statement_type,tax_type,range_from,range_to,as_of,cutoff,
		 opening_balance_minor,closing_balance_minor,document,document_sha256,channel,generated_by,generated_at)
		VALUES ($1,$2,$3,$4,$5,$6::date,$7::date,NULLIF($8::text,'')::date,$9,$10,$11,$12,$13,$14,$15,$16)`,
		reference, draft.taxpayer, issuedRegistration, draft.statementType, taxType,
		draft.query.from, draft.query.to, asOf, draft.cutoff,
		opening, closing, document, hash, draft.channel, string(draft.actor.ID), issuedAt)
	if err != nil {
		return StatementIssue{}, err
	}
	if err := enqueueStatementIssued(ctx, tx, StatementIssue{
		IssueReference: reference, StatementType: draft.statementType, TaxpayerReference: draft.taxpayer,
		RegistrationReference: issuedRegistration, TaxType: taxType, From: draft.query.from, To: draft.query.to,
		Cutoff: draft.cutoff, Channel: draft.channel, DocumentSHA256: hash, Document: document,
	}, issuedAt); err != nil {
		return StatementIssue{}, err
	}
	out := StatementIssue{
		IssueReference: reference, StatementType: draft.statementType, TaxpayerReference: draft.taxpayer,
		RegistrationReference: issuedRegistration, TaxType: taxType, From: draft.query.from, To: draft.query.to,
		Cutoff: draft.cutoff, Channel: draft.channel, DocumentSHA256: hash, Document: document,
	}
	if draft.query.asOf != nil {
		out.AsOf = *draft.query.asOf
	}
	if err := formatLedgerAmounts(s.pack, ledgerAmount{opening, &out.OpeningBalance}, ledgerAmount{closing, &out.ClosingBalance}); err != nil {
		return StatementIssue{}, err
	}
	return out, nil
}

func resolveStatementTaxpayer(ctx context.Context, tx pgx.Tx, taxpayer, registration string) (string, error) {
	if taxpayer != "" {
		return taxpayer, nil
	}
	if registration == "" {
		return "", requestIssues{{
			Pointer: "/taxpayer_reference", Reason: reasonSubjectRequired,
			Detail: "Supply a taxpayer reference or a registration reference.",
		}}
	}
	err := tx.QueryRow(ctx, `SELECT taxpayer_reference FROM taxpayer_account
		WHERE registration_reference=$1 ORDER BY id LIMIT 1`, registration).Scan(&taxpayer)
	if errors.Is(err, pgx.ErrNoRows) {
		err = tx.QueryRow(ctx, `SELECT taxpayer_reference FROM registration_view
			WHERE registration_reference=$1 ORDER BY tax_type LIMIT 1`, registration).Scan(&taxpayer)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return "", domain.ErrNotFound
	}
	return taxpayer, err
}

func (s StatementIssuer) buildStatementDocument(ctx context.Context, tx pgx.Tx, reference string,
	draft statementIssueDraft,
) (opening, closing int64, document []byte, taxType, issuedRegistration string, err error) {
	reader := accountReader(s)
	issue := StatementIssue{
		IssueReference: reference, StatementType: draft.statementType, TaxpayerReference: draft.taxpayer,
		RegistrationReference: draft.registration, From: draft.query.from, To: draft.query.to, Cutoff: draft.cutoff,
	}
	if draft.query.asOf != nil {
		issue.AsOf = *draft.query.asOf
	}
	if draft.statementType == statementInterim {
		account, findErr := statementInterimAccount(ctx, tx, draft.taxpayer, draft.registration, draft.request)
		if findErr != nil {
			return 0, 0, nil, "", "", findErr
		}
		if err := s.authorizeAccount(ctx, tx, draft.actor, draft.requestID, account); err != nil {
			return 0, 0, nil, "", "", err
		}
		statement, buildErr := reader.buildStatement(ctx, tx, account, draft.query)
		if buildErr != nil {
			return 0, 0, nil, "", "", buildErr
		}
		opening, closing, err = s.balanceMinor(statement.OpeningBalance, statement.ClosingBalance)
		if err != nil {
			return 0, 0, nil, "", "", err
		}
		taxType, issuedRegistration = account.TaxType, account.Registration
		issue.TaxType, issue.RegistrationReference = taxType, issuedRegistration
		return opening, closing, renderInterimStatementPDF(s.pack, issue, statement), taxType, issuedRegistration, nil
	}
	accounts, balanceErr := balanceAccounts(ctx, tx, draft.taxpayer, s.pack.Currency)
	if balanceErr != nil {
		return 0, 0, nil, "", "", balanceErr
	}
	if len(accounts) == 0 {
		return 0, 0, nil, "", "", domain.ErrNotFound
	}
	if err := s.authorizeConsolidated(ctx, tx, draft.actor, draft.requestID, draft.taxpayer, accounts); err != nil {
		return 0, 0, nil, "", "", err
	}
	statement, buildErr := reader.buildConsolidatedStatement(ctx, tx,
		AccountRead{Actor: draft.actor, RequestID: draft.requestID, Taxpayer: draft.taxpayer}, accounts, draft.query)
	if buildErr != nil {
		return 0, 0, nil, "", "", buildErr
	}
	opening, closing, err = s.balanceMinor(statement.TotalOpeningBalance, statement.TotalClosingBalance)
	if err != nil {
		return 0, 0, nil, "", "", err
	}
	return opening, closing, renderConsolidatedStatementPDF(s.pack, issue, statement), "", draft.registration, nil
}

func (s StatementIssuer) balanceMinor(opening, closing string) (int64, int64, error) {
	openMinor, err := s.pack.MoneyMinor(opening)
	if err != nil {
		return 0, 0, err
	}
	closeMinor, err := s.pack.MoneyMinor(closing)
	if err != nil {
		return 0, 0, err
	}
	return openMinor, closeMinor, nil
}

func statementInterimAccount(ctx context.Context, tx pgx.Tx, taxpayer, registration string, req StatementIssueRequest) (accountSummary, error) {
	var accounts []accountSummary
	var err error
	switch {
	case strings.TrimSpace(req.AccountReference) != "":
		accounts, err = findAccounts(ctx, tx, strings.TrimSpace(req.AccountReference), "")
	case registration != "":
		accounts, err = findAccounts(ctx, tx, "", registration)
	case strings.TrimSpace(req.TaxType) != "":
		accounts, err = statementAccountsByTaxpayer(ctx, tx, taxpayer, strings.TrimSpace(req.TaxType))
	default:
		accounts, err = statementAccountsByTaxpayer(ctx, tx, taxpayer, "")
	}
	if err != nil {
		return accountSummary{}, err
	}
	matching := accounts[:0]
	for _, account := range accounts {
		if (taxpayer == "" || account.Taxpayer == taxpayer) && (registration == "" || account.Registration == registration) {
			matching = append(matching, account)
		}
	}
	accounts = matching
	switch len(accounts) {
	case 0:
		return accountSummary{}, domain.ErrNotFound
	case 1:
		return accounts[0], nil
	default:
		return accountSummary{}, requestIssues{{
			Pointer: "/account_reference", Reason: string(domain.CodeInvalid),
			Detail: "Name one account or registration for an interim statement.",
		}}
	}
}

func statementAccountsByTaxpayer(ctx context.Context, tx pgx.Tx, taxpayer, taxType string) ([]accountSummary, error) {
	rows, err := tx.Query(ctx, `SELECT account_reference,registration_reference,taxpayer_reference,tax_type,currency,revision
		FROM taxpayer_account
		WHERE taxpayer_reference=$1 AND ($2='' OR tax_type=$2)
		ORDER BY tax_type,currency,account_reference`, taxpayer, taxType)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[accountSummary])
}

func (s StatementIssuer) authorizeAccount(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID string, account accountSummary,
) error {
	if actor.HasRole(auth.RoleService) {
		return nil
	}
	reader := accountReader(s)
	officer := hasAccountRole(actor, s.pack.Permissions[readAccount])
	visible, denied, err := reader.visibleAccounts(ctx, tx,
		AccountRead{Actor: actor, RequestID: requestID, Account: account.Reference}, "", officer)
	if err != nil {
		return err
	}
	if len(visible) == 0 {
		if denied != nil {
			return denied
		}
		return domain.ErrNotFound
	}
	return nil
}

func (s StatementIssuer) authorizeConsolidated(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID, taxpayer string, accounts []BalanceSnapshot,
) error {
	if actor.HasRole(auth.RoleService) {
		return nil
	}
	reader := accountReader(s)
	officer := hasAccountRole(actor, s.pack.Permissions[readAccount])
	r := AccountRead{Actor: actor, RequestID: requestID, Taxpayer: taxpayer}
	if denied := r.checkRole(officer); denied != nil {
		return denied
	}
	if !officer && reader.lookup == nil {
		return domain.ErrUnavailable
	}
	denied, err := reader.authorize(ctx, tx, r, officer, accounts)
	if err != nil {
		return err
	}
	if denied != nil {
		if err := r.auditRead(ctx, tx, s.clock, officer, denied); err != nil {
			return err
		}
		return denied
	}
	if officer {
		for _, account := range accounts {
			r.Account = account.Reference
			if err := r.auditRead(ctx, tx, s.clock, true, nil); err != nil {
				return err
			}
		}
	}
	return nil
}

func enqueueStatementIssued(ctx context.Context, tx pgx.Tx, issue StatementIssue, issuedAt time.Time) error {
	var sequence int
	if err := tx.QueryRow(ctx, `SELECT nextval('outbox_sequence_seq')`).Scan(&sequence); err != nil {
		return err
	}
	payload := StatementIssued{
		PayloadSchema: domain.VersionOne(SchemaStatementIssued), IssueReference: issue.IssueReference,
		TaxpayerReference: issue.TaxpayerReference, StatementType: issue.StatementType,
		From: issue.From, To: issue.To, Cutoff: issue.Cutoff, Channel: issue.Channel,
		DocumentSHA256: issue.DocumentSHA256, Document: issue.Document,
	}
	event := accountingEvent[StatementIssued]{
		SpecVersion: cloudEventsVersion, ID: "statement-issued:" + issue.IssueReference,
		Source: accountingSource, Type: StatementIssuedType, Subject: issue.TaxpayerReference,
		Time: issuedAt, Sequence: sequence, Revision: 1, Data: payload,
	}
	var batch pgx.Batch
	event.enqueue(&batch)
	return tx.SendBatch(ctx, &batch).Close()
}

// Read returns one stored statement issue after checking the caller's scope.
func (s StatementIssuer) Read(ctx context.Context, actor auth.Principal, requestID, reference string) (StatementIssue, error) {
	if s.store == nil || s.pack == nil || s.clock == nil {
		return StatementIssue{}, domain.ErrUnavailable
	}
	var result StatementIssue
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		result, err = s.readIssueTx(ctx, tx, reference)
		if err != nil {
			return err
		}
		return s.authorizeIssueRead(ctx, tx, actor, requestID, result)
	})
	if err != nil {
		return StatementIssue{}, err
	}
	return result, nil
}

func (s StatementIssuer) readIssueTx(ctx context.Context, tx pgx.Tx, reference string) (StatementIssue, error) {
	var result StatementIssue
	var asOf *string
	var opening, closing int64
	err := tx.QueryRow(ctx, `SELECT issue_reference,statement_type,subject,registration_reference,tax_type,
		to_char(range_from,'YYYY-MM-DD'),to_char(range_to,'YYYY-MM-DD'),
		to_char(as_of,'YYYY-MM-DD'),cutoff,opening_balance_minor,closing_balance_minor,
		channel,document_sha256,document
		FROM statement_issue WHERE issue_reference=$1`, reference).Scan(
		&result.IssueReference, &result.StatementType, &result.TaxpayerReference,
		&result.RegistrationReference, &result.TaxType, &result.From, &result.To,
		&asOf, &result.Cutoff, &opening, &closing, &result.Channel,
		&result.DocumentSHA256, &result.Document)
	if errors.Is(err, pgx.ErrNoRows) {
		return StatementIssue{}, domain.ErrNotFound
	}
	if err != nil {
		return StatementIssue{}, err
	}
	result.Cutoff = result.Cutoff.UTC()
	if asOf != nil {
		result.AsOf = *asOf
	}
	if err := formatLedgerAmounts(s.pack, ledgerAmount{opening, &result.OpeningBalance},
		ledgerAmount{closing, &result.ClosingBalance}); err != nil {
		return StatementIssue{}, err
	}
	return result, nil
}

func (s StatementIssuer) authorizeIssueRead(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID string, issue StatementIssue,
) error {
	if actor.HasRole(auth.RoleService) {
		return nil
	}
	accounts, err := balanceAccounts(ctx, tx, issue.TaxpayerReference, s.pack.Currency)
	if err != nil {
		return err
	}
	if len(accounts) == 0 {
		return domain.ErrNotFound
	}
	return s.authorizeConsolidated(ctx, tx, actor, requestID, issue.TaxpayerReference, accounts)
}
