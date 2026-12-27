package accounting

import (
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Receipt and credit inquiry routes on a taxpayer account.
const (
	AccountReceiptsPath = "/api/v1/taxpayer-accounts/{account}/receipts"
	ReceiptPath         = "/api/v1/receipts/{receipt}"
	AccountCreditsPath  = "/api/v1/taxpayer-accounts/{account}/credits" //nolint:gosec // route name, not a credential
)

// ReceiptSummary is one receipt on a taxpayer account.
type ReceiptSummary struct {
	ReceiptReference string `json:"receipt_reference"`
	PaymentReference string `json:"payment_reference"`
	AccountReference string `json:"account_reference"`
	Amount           string `json:"amount"`
	Currency         string `json:"currency"`
	ValueOn          string `json:"value_on"`
	Channel          string `json:"channel"`
	BankAccount      string `json:"bank_account"`
	Purpose          string `json:"purpose,omitempty"`
	State            string `json:"state"`
	Revision         int    `json:"revision"`
}

// ReceiptAllocation is one allocation of a receipt's credit to a liability.
// Reversal rows appear beside the original they reverse.
type ReceiptAllocation struct {
	JournalReference           string `json:"journal_reference"`
	LiabilityReference         string `json:"liability_reference"`
	Component                  string `json:"component"`
	Amount                     string `json:"amount"`
	ReversesJournalReference   string `json:"reverses_journal_reference,omitempty"`
	ReversedByJournalReference string `json:"reversed_by_journal_reference,omitempty"`
}

// ReceiptDetail is one receipt with where its money went.
type ReceiptDetail struct {
	ReceiptSummary
	Source                string              `json:"source"`
	RegistrationReference string              `json:"registration_reference"`
	TaxType               string              `json:"tax_type"`
	OriginalCurrency      string              `json:"original_currency,omitempty"`
	OriginalAmount        string              `json:"original_amount,omitempty"`
	SettledAmount         string              `json:"settled_amount,omitempty"`
	FxRate                string              `json:"fx_rate,omitempty"`
	LiabilityReference    string              `json:"liability_reference,omitempty"`
	PlanReference         string              `json:"plan_reference,omitempty"`
	PayerText             string              `json:"payer_text,omitempty"`
	Allocations           []ReceiptAllocation `json:"allocations"`
	Allocated             string              `json:"allocated"`
	Unspent               string              `json:"unspent"`
}

// CreditSummary is one credit on a taxpayer account with its spending.
type CreditSummary struct {
	CreditReference  string `json:"credit_reference"`
	AccountReference string `json:"account_reference"`
	Currency         string `json:"currency"`
	Origin           string `json:"origin"`
	OriginReference  string `json:"origin_reference"`
	EffectiveOn      string `json:"effective_on"`
	PeriodStart      string `json:"period_start,omitempty"`
	PeriodEnd        string `json:"period_end,omitempty"`
	Earmark          string `json:"earmark,omitempty"`
	Swept            bool   `json:"swept"`
	Granted          string `json:"granted"`
	Spent            string `json:"spent"`
	Unspent          string `json:"unspent"`
}

type receiptReader struct {
	accountReader
}

func (s receiptReader) serveAccountReceipts(w http.ResponseWriter, r *http.Request) {
	s.serveResource(w, r, s.accountReceipts, r.PathValue("account"))
}

func (s receiptReader) serveReceipt(w http.ResponseWriter, r *http.Request) {
	s.serveResource(w, r, s.receipt, r.PathValue("receipt"))
}

func (s receiptReader) serveAccountCredits(w http.ResponseWriter, r *http.Request) {
	s.serveResource(w, r, s.accountCredits, r.PathValue("account"))
}

func (s receiptReader) accountReceipts(ctx context.Context, actor auth.Principal, requestID, account string) (any, error) {
	return s.readAccountResource(ctx, actor, requestID, account, func(ctx context.Context, tx pgx.Tx, a accountSummary) (any, error) {
		return s.listReceipts(ctx, tx, a.Reference)
	})
}

func (s receiptReader) accountCredits(ctx context.Context, actor auth.Principal, requestID, account string) (any, error) {
	return s.readAccountResource(ctx, actor, requestID, account, func(ctx context.Context, tx pgx.Tx, a accountSummary) (any, error) {
		return s.listCredits(ctx, tx, a.Reference)
	})
}

// readAccountResource applies the account read scope once for all account
// sub-resources and audits every officer attempt.
func (s accountReader) readAccountResource(ctx context.Context, actor auth.Principal, requestID, account string,
	build func(context.Context, pgx.Tx, accountSummary) (any, error)) (any, error) {
	if s.store == nil {
		return nil, domain.ErrUnavailable
	}
	officer := hasAccountRole(actor, s.pack.Permissions[readAccount])
	read := AccountRead{Actor: actor, RequestID: requestID, Account: account}
	var result any
	var denied *domain.Error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if denial := read.checkRole(officer); denial != nil {
			denied = denial
			return read.auditRead(ctx, tx, s.clock, officer, denied)
		}
		visible, err := findAccounts(ctx, tx, account, "")
		if err != nil {
			return err
		}
		if len(visible) == 0 {
			denied = domain.ErrNotFound
			return read.auditRead(ctx, tx, s.clock, officer, denied)
		}
		read.Taxpayer, read.TaxType = visible[0].Taxpayer, visible[0].TaxType
		refusal, err := s.scope(ctx, tx, read, officer)
		if err != nil {
			return err
		}
		if refusal != nil {
			denied = refusal
			return read.auditRead(ctx, tx, s.clock, officer, denied)
		}
		result, err = build(ctx, tx, visible[0])
		return err
	})
	if err != nil {
		return nil, err
	}
	if denied != nil {
		return nil, denied
	}
	return result, nil
}

func (s receiptReader) listReceipts(ctx context.Context, tx pgx.Tx, account string) ([]ReceiptSummary, error) {
	rows, err := tx.Query(ctx, `SELECT r.receipt_reference, r.payment_reference, a.account_reference,
		r.amount_minor, a.currency, to_char(r.value_on,'YYYY-MM-DD'), r.channel, r.bank_account,
		coalesce(r.purpose,''), r.state, r.revision
		FROM receipt r JOIN credit c ON c.id=r.credit_id
		JOIN taxpayer_account a ON a.id=c.account_id
		WHERE a.account_reference=$1 ORDER BY r.value_on, r.receipt_reference`, account)
	if err != nil {
		return nil, err
	}
	receipts := make([]ReceiptSummary, 0)
	var item ReceiptSummary
	var minor int64
	_, err = pgx.ForEachRow(rows, []any{&item.ReceiptReference, &item.PaymentReference, &item.AccountReference,
		&minor, &item.Currency, &item.ValueOn, &item.Channel, &item.BankAccount,
		&item.Purpose, &item.State, &item.Revision}, func() error {
		if err := formatLedgerAmounts(s.pack, ledgerAmount{minor, &item.Amount}); err != nil {
			return err
		}
		receipts = append(receipts, item)
		item = ReceiptSummary{}
		return nil
	})
	return receipts, err
}

func (s receiptReader) listCredits(ctx context.Context, tx pgx.Tx, account string) ([]CreditSummary, error) {
	rows, err := tx.Query(ctx, `SELECT c.credit_reference, a.account_reference, a.currency,
		c.origin, c.origin_reference, to_char(c.effective_on,'YYYY-MM-DD'),
		coalesce(to_char(c.period_start,'YYYY-MM-DD'),''), coalesce(to_char(c.period_end,'YYYY-MM-DD'),''),
		coalesce(c.earmark,''), c.swept, coalesce(b.granted_minor,0), coalesce(b.spent_minor,0)
		FROM credit c JOIN taxpayer_account a ON a.id=c.account_id
		LEFT JOIN credit_balance b ON b.credit_id=c.id
		WHERE a.account_reference=$1 ORDER BY c.effective_on, c.credit_reference`, account)
	if err != nil {
		return nil, err
	}
	credits := make([]CreditSummary, 0)
	var item CreditSummary
	var granted, spent int64
	_, err = pgx.ForEachRow(rows, []any{&item.CreditReference, &item.AccountReference, &item.Currency,
		&item.Origin, &item.OriginReference, &item.EffectiveOn, &item.PeriodStart, &item.PeriodEnd,
		&item.Earmark, &item.Swept, &granted, &spent}, func() error {
		unspent := granted - spent
		if err := formatLedgerAmounts(s.pack,
			ledgerAmount{granted, &item.Granted},
			ledgerAmount{spent, &item.Spent},
			ledgerAmount{unspent, &item.Unspent}); err != nil {
			return err
		}
		credits = append(credits, item)
		item = CreditSummary{}
		return nil
	})
	return credits, err
}

type receiptHeader struct {
	creditID                            int64
	receiptReference, paymentReference  string
	source                              string
	amountMinor, settledMinor           int64
	hasSettled                          bool
	valueOn, channel, bankAccount       string
	purpose, state                      string
	revision                            int
	liabilityReference, planReference   string
	payerText                           string
	originalCurrency, originalAmount    string
	fxRate                              string
	receiptRegistration, receiptTaxType string
	accountReference, taxpayer          string
	accountRegistration, accountTaxType string
	accountCurrency                     string
}

func findReceiptHeader(ctx context.Context, tx pgx.Tx, reference string) (receiptHeader, error) {
	var h receiptHeader
	err := tx.QueryRow(ctx, `SELECT coalesce(r.credit_id,0), r.receipt_reference, r.payment_reference,
		r.source, r.amount_minor, coalesce(r.settled_minor,0), r.settled_minor IS NOT NULL,
		to_char(r.value_on,'YYYY-MM-DD'), r.channel, r.bank_account, coalesce(r.purpose,''),
		r.state, r.revision, coalesce(r.liability_reference,''), coalesce(r.plan_reference,''),
		coalesce(r.payer_text,''), coalesce(r.original_currency,''), coalesce(r.original_amount,''),
		coalesce(r.fx_rate,''), coalesce(r.registration_reference,''), coalesce(r.tax_type,''),
		coalesce(a.account_reference,''), coalesce(a.taxpayer_reference,''),
		coalesce(a.registration_reference,''), coalesce(a.tax_type,''), coalesce(a.currency,'')
		FROM receipt r
		LEFT JOIN credit c ON c.id=r.credit_id
		LEFT JOIN taxpayer_account a ON a.id=c.account_id
		WHERE r.receipt_reference=$1`, reference).Scan(
		&h.creditID, &h.receiptReference, &h.paymentReference, &h.source, &h.amountMinor,
		&h.settledMinor, &h.hasSettled, &h.valueOn, &h.channel, &h.bankAccount, &h.purpose,
		&h.state, &h.revision, &h.liabilityReference, &h.planReference, &h.payerText,
		&h.originalCurrency, &h.originalAmount, &h.fxRate, &h.receiptRegistration, &h.receiptTaxType,
		&h.accountReference, &h.taxpayer, &h.accountRegistration, &h.accountTaxType, &h.accountCurrency)
	if errors.Is(err, pgx.ErrNoRows) {
		return receiptHeader{}, domain.ErrNotFound
	}
	return h, err
}

func (s receiptReader) receipt(ctx context.Context, actor auth.Principal, requestID, reference string) (any, error) {
	if s.store == nil {
		return nil, domain.ErrUnavailable
	}
	officer := hasAccountRole(actor, s.pack.Permissions[readAccount])
	read := AccountRead{Actor: actor, RequestID: requestID}
	var result any
	var denied *domain.Error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		header, refusal, err := s.authorizeReceipt(ctx, tx, read, officer, actor, reference)
		if err != nil || refusal != nil {
			denied = refusal
			return err
		}
		result, err = s.detail(ctx, tx, header)
		return err
	})
	if err != nil {
		return nil, err
	}
	if denied != nil {
		return nil, denied
	}
	return result, nil
}

func (s receiptReader) authorizeReceipt(ctx context.Context, tx pgx.Tx, read AccountRead, officer bool,
	actor auth.Principal, reference string) (receiptHeader, *domain.Error, error) {
	if denial := read.checkRole(officer); denial != nil {
		return receiptHeader{}, denial, read.auditRead(ctx, tx, s.clock, officer, denial)
	}
	header, err := findReceiptHeader(ctx, tx, reference)
	if errors.Is(err, domain.ErrNotFound) {
		denied := domain.ErrNotFound
		return receiptHeader{}, denied, read.auditRead(ctx, tx, s.clock, officer, denied)
	}
	if err != nil {
		return receiptHeader{}, nil, err
	}
	if header.accountReference == "" {
		return s.authorizeSuspense(ctx, tx, read, officer, actor, header)
	}
	read.Account, read.Taxpayer, read.TaxType = header.accountReference, header.taxpayer, header.accountTaxType
	refusal, err := s.scope(ctx, tx, read, officer)
	if err != nil {
		return receiptHeader{}, nil, err
	}
	if refusal != nil {
		return receiptHeader{}, refusal, read.auditRead(ctx, tx, s.clock, officer, refusal)
	}
	return header, nil, nil
}

func (s receiptReader) authorizeSuspense(ctx context.Context, tx pgx.Tx, read AccountRead, officer bool,
	actor auth.Principal, header receiptHeader) (receiptHeader, *domain.Error, error) {
	if !officer {
		denied := domain.ErrNotFound
		return receiptHeader{}, denied, read.auditRead(ctx, tx, s.clock, officer, denied)
	}
	err := audit.NewWriter(s.clock).RecordRead(ctx, tx, audit.Event{
		Actor: actor.ID, Office: string(actor.Office), Channel: audit.ChannelStaff,
		Correlation: read.RequestID, TargetKind: "receipt", Purpose: readAccount,
		Target: header.receiptReference, Reason: readAccount,
	})
	if err != nil {
		return receiptHeader{}, nil, err
	}
	return header, nil, nil
}

func (s receiptReader) detail(ctx context.Context, tx pgx.Tx, h receiptHeader) (ReceiptDetail, error) {
	allocations, net, err := s.allocations(ctx, tx, h.creditID)
	if err != nil {
		return ReceiptDetail{}, err
	}
	summary := ReceiptSummary{
		ReceiptReference: h.receiptReference, PaymentReference: h.paymentReference,
		AccountReference: h.accountReference, Currency: nonEmpty(h.accountCurrency, s.pack.Currency),
		ValueOn: h.valueOn, Channel: h.channel, BankAccount: h.bankAccount,
		Purpose: h.purpose, State: h.state, Revision: h.revision,
	}
	detail := ReceiptDetail{
		ReceiptSummary:        summary,
		Source:                h.source,
		RegistrationReference: nonEmpty(h.accountRegistration, h.receiptRegistration),
		TaxType:               nonEmpty(h.accountTaxType, h.receiptTaxType),
		OriginalCurrency:      h.originalCurrency, OriginalAmount: h.originalAmount,
		FxRate: h.fxRate, LiabilityReference: h.liabilityReference,
		PlanReference: h.planReference, PayerText: h.payerText, Allocations: allocations,
	}
	if h.hasSettled {
		if err := formatLedgerAmounts(s.pack, ledgerAmount{h.settledMinor, &detail.SettledAmount}); err != nil {
			return ReceiptDetail{}, err
		}
	}
	unspent := h.amountMinor - net
	if h.state == problemReversed {
		unspent = 0
	}
	err = formatLedgerAmounts(s.pack,
		ledgerAmount{h.amountMinor, &detail.Amount},
		ledgerAmount{net, &detail.Allocated},
		ledgerAmount{unspent, &detail.Unspent})
	return detail, err
}

func (s receiptReader) allocations(ctx context.Context, tx pgx.Tx, creditID int64) ([]ReceiptAllocation, int64, error) {
	allocations := make([]ReceiptAllocation, 0)
	if creditID == 0 {
		return allocations, 0, nil
	}
	rows, err := tx.Query(ctx, `SELECT j.journal_reference, l.liability_reference, a.component, a.amount_minor,
		a.reverses_allocation_id IS NOT NULL, coalesce(orig_j.journal_reference,''), coalesce(rev_j.journal_reference,'')
		FROM allocation a
		JOIN ledger_entry e ON e.id=a.entry_id
		JOIN ledger_journal j ON j.id=e.journal_id
		JOIN liability l ON l.id=a.liability_id
		LEFT JOIN allocation orig ON orig.id=a.reverses_allocation_id
		LEFT JOIN ledger_entry orig_e ON orig_e.id=orig.entry_id
		LEFT JOIN ledger_journal orig_j ON orig_j.id=orig_e.journal_id
		LEFT JOIN allocation rev ON rev.reverses_allocation_id=a.id
		LEFT JOIN ledger_entry rev_e ON rev_e.id=rev.entry_id
		LEFT JOIN ledger_journal rev_j ON rev_j.id=rev_e.journal_id
		WHERE a.credit_id=$1 ORDER BY a.id`, creditID)
	if err != nil {
		return nil, 0, err
	}
	var net int64
	var item ReceiptAllocation
	var minor int64
	var reversal bool
	_, err = pgx.ForEachRow(rows, []any{&item.JournalReference, &item.LiabilityReference, &item.Component,
		&minor, &reversal, &item.ReversesJournalReference, &item.ReversedByJournalReference}, func() error {
		if err := formatLedgerAmounts(s.pack, ledgerAmount{minor, &item.Amount}); err != nil {
			return err
		}
		if reversal {
			net -= minor
		} else {
			net += minor
		}
		allocations = append(allocations, item)
		item = ReceiptAllocation{}
		return nil
	})
	return allocations, net, err
}

func nonEmpty(primary, fallback string) string {
	if primary != "" {
		return primary
	}
	return fallback
}
