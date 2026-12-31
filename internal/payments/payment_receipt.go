package payments

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/publiclimit"
)

// Payment receipt routes and identifiers.
const (
	PaymentReceiptPath             = "/api/v1/payment-receipts/{receipt}"
	PaymentReceiptCopiesPath       = PaymentReceiptPath + "/copies"
	PaymentReceiptVerificationPath = PaymentReceiptPath + "/verification"

	paymentReceiptPrefix                 = "payment-receipt-"
	paymentReceiptNumberPattern          = "%s%06d"
	paymentReceiptTable                  = "payments.receipt"
	paymentReceiptCopyTable              = "payments.receipt_copy"
	paymentReceiptNotReadyPointer        = "/receipt"
	paymentReceiptNotReadyDetail         = "The payment receipt is not ready until the ledger answers every part."
	paymentReceiptReversedAction         = "payment_reversed"
	paymentReceiptReversedField          = "reversed_on"
	paymentReceiptVerificationURL        = "/api/v1/payment-receipts/{receipt}/verification"
	paymentReceiptCopyReasonPointer      = "/reason"
	paymentReceiptCopyReasonRequired     = "reason_required"
	paymentReceiptCopyReasonUnknown      = "reason_code_unknown"
	paymentReceiptCopyRequiredDetail     = "Supply a reason for issuing a receipt copy."
	paymentReceiptCopyUnknownDetail      = "Choose a receipt copy reason configured by the pack."
	paymentReceiptCopyRoleRequiredDetail = "A payments officer role is required to issue a receipt copy."
	paymentReceiptCopyColumns            = `receipt, copy_number, reason, actor, issued_at`
	paymentReceiptTargetKind             = "payment_receipt"
	paymentReceiptCopyAction             = "payment_receipt_copy_issued"
	paymentReceiptCopyPurpose            = "payment_receipt_copy"
	paymentReceiptCopyField              = "copies"
)

// PaymentReceiptAllocation is one liability component the ledger cleared.
type PaymentReceiptAllocation struct {
	LiabilityReference string `json:"liability_reference"`
	Component          string `json:"component"`
	Amount             string `json:"amount"`
}

// PaymentReceiptView is the served shape of one issued payment receipt.
type PaymentReceiptView struct {
	Number           string                     `json:"number"`
	PaymentReference string                     `json:"payment_reference"`
	ReferenceNumber  string                     `json:"reference_number"`
	Channel          string                     `json:"channel"`
	ValueDate        string                     `json:"value_date"`
	Amount           string                     `json:"amount"`
	Currency         string                     `json:"currency"`
	Allocated        bool                       `json:"allocated"`
	Allocations      []PaymentReceiptAllocation `json:"allocations"`
	State            string                     `json:"state"`
	ReversedOn       string                     `json:"reversed_on,omitempty"`
	Serial           string                     `json:"serial"`
	DocumentSHA256   string                     `json:"document_sha256"`
	IssuedAt         time.Time                  `json:"issued_at"`
	Credential       string                     `json:"credential"`
	Copies           []PaymentReceiptCopyView   `json:"copies"`
}

// PaymentReceiptCopyView is one numbered copy issued for an original receipt.
type PaymentReceiptCopyView struct {
	ReceiptNumber string    `json:"receipt_number"`
	Copy          bool      `json:"copy"`
	CopyNumber    int       `json:"copy_number"`
	Reason        string    `json:"reason"`
	Actor         string    `json:"actor"`
	IssuedAt      time.Time `json:"issued_at"`
}

// PaymentReceiptCopyRequest asks to issue a copy of an issued receipt.
type PaymentReceiptCopyRequest struct {
	Reason string `json:"reason"`
}

// PaymentReceiptVerification confirms a receipt signature and current payment
// state. No facts are disclosed when the proof or stored row fails to verify.
type PaymentReceiptVerification struct {
	Valid            bool                       `json:"valid"`
	SignatureValid   bool                       `json:"signature_valid"`
	Status           string                     `json:"status,omitempty"`
	State            string                     `json:"state,omitempty"`
	ReversedOn       string                     `json:"reversed_on,omitempty"`
	Number           string                     `json:"number,omitempty"`
	PaymentReference string                     `json:"payment_reference,omitempty"`
	ReferenceNumber  string                     `json:"reference_number,omitempty"`
	Channel          string                     `json:"channel,omitempty"`
	ValueDate        string                     `json:"value_date,omitempty"`
	Amount           string                     `json:"amount,omitempty"`
	Currency         string                     `json:"currency,omitempty"`
	Allocated        *bool                      `json:"allocated,omitempty"`
	Allocations      []PaymentReceiptAllocation `json:"allocations,omitempty"`
	DocumentSHA256   string                     `json:"document_sha256,omitempty"`
}

// PaymentReceiptSigningInput asks the shared credential signer to sign one
// payment receipt. IssuanceKey keeps the credential serial stable.
type PaymentReceiptSigningInput struct {
	IssuedAt         time.Time
	IssuanceKey      string
	Number           string
	PaymentReference string
	ReferenceNumber  string
	Channel          string
	ValueDate        string
	Amount           string
	Currency         string
	Allocated        bool
	Allocations      []PaymentReceiptAllocation
	Digest           string
}

// SignedPaymentReceipt is one signed payment receipt credential.
type SignedPaymentReceipt struct {
	Serial     string
	Credential string
}

// PaymentReceiptDocument is the signed receipt subject decoded by verification.
type PaymentReceiptDocument struct {
	Number           string
	PaymentReference string
	ReferenceNumber  string
	Channel          string
	ValueDate        string
	Amount           string
	Currency         string
	Allocated        bool
	Allocations      []PaymentReceiptAllocation
	Digest           string
}

// PaymentReceiptSigner is Payments' port to the shared credential signer.
type PaymentReceiptSigner interface {
	SignPaymentReceipt(PaymentReceiptSigningInput) (SignedPaymentReceipt, error)
	VerifyPaymentReceipt(compact string) (PaymentReceiptDocument, bool)
}

// PaymentReceiptTaxpayers resolves the taxpayer reference owning a
// registration named on a payment order so receipt notices can reach them.
type PaymentReceiptTaxpayers interface {
	TaxpayerReference(ctx context.Context, registration string) (string, error)
}

// PaymentReceiptDocumentInput is the stored receipt handed to the PDF renderer.
type PaymentReceiptDocumentInput struct {
	Number          string
	Serial          string
	Credential      string
	VerificationURL string
}

// PaymentReceiptRenderer renders one stored payment receipt as a PDF.
type PaymentReceiptRenderer interface {
	PaymentReceiptPDF(PaymentReceiptDocumentInput) ([]byte, error)
}

type storedPaymentReceipt struct {
	Number           string
	Payment          string
	ReferenceNumber  string
	Channel          string
	ValueOn          string
	AmountMinor      int64
	Currency         string
	FractionalDigits int
	Allocated        bool
	AllocationsJSON  []byte
	Serial           string
	Credential       string
	Digest           string
	IssuedAt         time.Time
}

const paymentReceiptColumns = `number, payment, reference_number, channel, value_on::text,
	amount_minor, currency, fractional_digits, allocated, allocations, serial,
	credential, digest, issued_at`

func scanPaymentReceipt(scanner rowScanner) (storedPaymentReceipt, error) {
	var row storedPaymentReceipt
	err := scanner.Scan(&row.Number, &row.Payment, &row.ReferenceNumber, &row.Channel,
		&row.ValueOn, &row.AmountMinor, &row.Currency, &row.FractionalDigits, &row.Allocated,
		&row.AllocationsJSON, &row.Serial, &row.Credential, &row.Digest, &row.IssuedAt)
	row.IssuedAt = row.IssuedAt.UTC()
	return row, err
}

type paymentReceiptQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

type paymentReceiptRowsQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func receiptCopyReason(pack *countrypack.Pack, raw string) (string, *api.FieldError) {
	reason := strings.TrimSpace(raw)
	if reason == "" {
		return "", &api.FieldError{
			Pointer: paymentReceiptCopyReasonPointer,
			Reason:  paymentReceiptCopyReasonRequired,
			Detail:  paymentReceiptCopyRequiredDetail,
		}
	}
	if !pack.HasReceiptCopyReason(reason) {
		return "", &api.FieldError{
			Pointer: paymentReceiptCopyReasonPointer,
			Reason:  paymentReceiptCopyReasonUnknown,
			Detail:  paymentReceiptCopyUnknownDetail,
		}
	}
	return reason, nil
}

func loadPaymentReceiptCopies(ctx context.Context, db paymentReceiptRowsQuerier, receipt string,
) ([]PaymentReceiptCopyView, error) {
	rows, err := db.Query(ctx, `SELECT `+paymentReceiptCopyColumns+` FROM `+
		paymentReceiptCopyTable+` WHERE receipt = $1 ORDER BY copy_number`, receipt)
	if err != nil {
		return nil, fmt.Errorf("load payment receipt copies %s: %w", receipt, err)
	}
	defer rows.Close()
	copies := make([]PaymentReceiptCopyView, 0)
	for rows.Next() {
		var view PaymentReceiptCopyView
		if err := rows.Scan(&view.ReceiptNumber, &view.CopyNumber, &view.Reason,
			&view.Actor, &view.IssuedAt); err != nil {
			return nil, fmt.Errorf("scan payment receipt copy %s: %w", receipt, err)
		}
		view.Copy = true
		view.IssuedAt = view.IssuedAt.UTC()
		copies = append(copies, view)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate payment receipt copies %s: %w", receipt, err)
	}
	return copies, nil
}

func lockAndNextReceiptCopyNumber(ctx context.Context, tx pgx.Tx, receipt string) (int, error) {
	if _, err := tx.Exec(ctx,
		`SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`,
		"payments.receipt_copy|"+receipt); err != nil {
		return 0, fmt.Errorf("lock payment receipt copies %s: %w", receipt, err)
	}
	var next int
	if err := tx.QueryRow(ctx, `SELECT COALESCE(MAX(copy_number), 0) + 1 FROM `+
		paymentReceiptCopyTable+` WHERE receipt = $1`, receipt).Scan(&next); err != nil {
		return 0, fmt.Errorf("next payment receipt copy number %s: %w", receipt, err)
	}
	return next, nil
}

func insertPaymentReceiptCopy(ctx context.Context, tx pgx.Tx, view PaymentReceiptCopyView) error {
	_, err := tx.Exec(ctx, `INSERT INTO `+paymentReceiptCopyTable+`
		(receipt, copy_number, reason, actor, issued_at)
		VALUES ($1, $2, $3, $4, $5)`,
		view.ReceiptNumber, view.CopyNumber, view.Reason, view.Actor, view.IssuedAt)
	if err != nil {
		return fmt.Errorf("insert payment receipt copy %s/%d: %w",
			view.ReceiptNumber, view.CopyNumber, err)
	}
	return nil
}

func loadPaymentReceiptByNumber(ctx context.Context, db paymentReceiptQuerier, number string,
) (storedPaymentReceipt, bool, error) {
	row, err := scanPaymentReceipt(db.QueryRow(ctx,
		`SELECT `+paymentReceiptColumns+` FROM `+paymentReceiptTable+` WHERE number = $1`, number))
	if errors.Is(err, pgx.ErrNoRows) {
		return storedPaymentReceipt{}, false, nil
	}
	if err != nil {
		return storedPaymentReceipt{}, false, fmt.Errorf("load payment receipt %s: %w", number, err)
	}
	return row, true, nil
}

func loadPaymentReceiptByPayment(ctx context.Context, db paymentReceiptQuerier, payment string,
) (storedPaymentReceipt, bool, error) {
	row, err := scanPaymentReceipt(db.QueryRow(ctx,
		`SELECT `+paymentReceiptColumns+` FROM `+paymentReceiptTable+` WHERE payment = $1`, payment))
	if errors.Is(err, pgx.ErrNoRows) {
		return storedPaymentReceipt{}, false, nil
	}
	if err != nil {
		return storedPaymentReceipt{}, false, fmt.Errorf("load payment receipt for %s: %w", payment, err)
	}
	return row, true, nil
}

type paymentReceiptCanonical struct {
	Number           string                     `json:"number"`
	PaymentReference string                     `json:"payment_reference"`
	ReferenceNumber  string                     `json:"reference_number"`
	Channel          string                     `json:"channel"`
	ValueDate        string                     `json:"value_date"`
	Amount           string                     `json:"amount"`
	Currency         string                     `json:"currency"`
	Allocated        bool                       `json:"allocated"`
	Allocations      []PaymentReceiptAllocation `json:"allocations"`
}

func paymentReceiptDigest(document PaymentReceiptDocument) string {
	allocations := document.Allocations
	if allocations == nil {
		allocations = []PaymentReceiptAllocation{}
	}
	data, err := json.Marshal(paymentReceiptCanonical{
		Number: document.Number, PaymentReference: document.PaymentReference,
		ReferenceNumber: document.ReferenceNumber, Channel: document.Channel,
		ValueDate: document.ValueDate, Amount: document.Amount,
		Currency: document.Currency, Allocated: document.Allocated,
		Allocations: allocations,
	})
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (r storedPaymentReceipt) document() (PaymentReceiptDocument, error) {
	money, err := domain.NewMoney(r.Currency, r.FractionalDigits, r.AmountMinor)
	if err != nil {
		return PaymentReceiptDocument{}, err
	}
	allocations, err := decodeReceiptAllocations(r.AllocationsJSON)
	if err != nil {
		return PaymentReceiptDocument{}, err
	}
	return PaymentReceiptDocument{
		Number: r.Number, PaymentReference: r.Payment, ReferenceNumber: r.ReferenceNumber,
		Channel: r.Channel, ValueDate: r.ValueOn, Amount: money.String(),
		Currency: r.Currency, Allocated: r.Allocated, Allocations: allocations,
		Digest: r.Digest,
	}, nil
}

func decodeReceiptAllocations(raw []byte) ([]PaymentReceiptAllocation, error) {
	allocations := make([]PaymentReceiptAllocation, 0)
	if len(raw) == 0 {
		return allocations, nil
	}
	if err := json.Unmarshal(raw, &allocations); err != nil {
		return nil, fmt.Errorf("decode payment receipt allocations: %w", err)
	}
	if allocations == nil {
		allocations = []PaymentReceiptAllocation{}
	}
	return allocations, nil
}

func paymentPartsAnswered(outcomes []storedPaymentPartOutcome) bool {
	if len(outcomes) == 0 {
		return false
	}
	for _, outcome := range outcomes {
		if outcome.State == PaymentPartStatePending {
			return false
		}
	}
	return true
}

func receiptAllocationsFor(row storedPayment) ([]PaymentReceiptAllocation, bool, error) {
	allocations := make([]PaymentReceiptAllocation, 0)
	allocated := false
	for _, outcome := range row.Outcomes {
		if outcome.AccountReference != "" ||
			outcome.State == PaymentPartStateAllocated || outcome.State == PaymentPartStateCleared {
			allocated = true
		}
		for _, item := range outcome.Allocations {
			money, err := domain.NewMoney(row.Currency, row.FractionalDigits, item.AmountMinor)
			if err != nil {
				return nil, false, err
			}
			allocations = append(allocations, PaymentReceiptAllocation{
				LiabilityReference: item.LiabilityReference, Component: item.Component,
				Amount: money.String(),
			})
		}
	}
	if len(allocations) > 0 {
		allocated = true
	}
	return allocations, allocated, nil
}

func nextPaymentReceiptNumber(ctx context.Context, tx pgx.Tx) (string, error) {
	var sequence int64
	if err := tx.QueryRow(ctx, `SELECT nextval('payments.receipt_number_seq')`).Scan(&sequence); err != nil {
		return "", fmt.Errorf("next payment receipt number: %w", err)
	}
	return fmt.Sprintf(paymentReceiptNumberPattern, paymentReceiptPrefix, sequence), nil
}

type paymentReceiptIssuer struct {
	pack      *countrypack.Pack
	signer    PaymentReceiptSigner
	taxpayers PaymentReceiptTaxpayers
}

func (i paymentReceiptIssuer) issueTx(ctx context.Context, tx pgx.Tx,
	paymentReference string, at time.Time,
) (bool, error) {
	row, found, err := lockPaymentByReference(ctx, tx, paymentReference)
	if err != nil || !found {
		return false, err
	}
	_, issued, err := i.issueForRowTx(ctx, tx, row, at)
	return issued, err
}

func (i paymentReceiptIssuer) issueForRowTx(ctx context.Context, tx pgx.Tx,
	row storedPayment, at time.Time,
) (storedPaymentReceipt, bool, error) {
	existing, has, err := loadPaymentReceiptByPayment(ctx, tx, row.Reference)
	if err != nil || has {
		return existing, has, err
	}
	if !paymentPartsAnswered(row.Outcomes) {
		return storedPaymentReceipt{}, false, nil
	}
	if i.pack == nil || i.signer == nil {
		return storedPaymentReceipt{}, false, domain.ErrUnavailable
	}
	number, err := nextPaymentReceiptNumber(ctx, tx)
	if err != nil {
		return storedPaymentReceipt{}, false, err
	}
	inserted, err := i.insertReceiptTx(ctx, tx, row, number, at)
	if err != nil {
		return storedPaymentReceipt{}, false, err
	}
	return inserted, true, nil
}

func (i paymentReceiptIssuer) insertReceiptTx(ctx context.Context, tx pgx.Tx,
	row storedPayment, number string, at time.Time,
) (storedPaymentReceipt, error) {
	allocations, allocated, err := receiptAllocationsFor(row)
	if err != nil {
		return storedPaymentReceipt{}, err
	}
	money, err := domain.NewMoney(row.Currency, row.FractionalDigits, row.AmountMinor)
	if err != nil {
		return storedPaymentReceipt{}, err
	}
	document := PaymentReceiptDocument{
		Number: number, PaymentReference: row.Reference, ReferenceNumber: row.PaymentReference,
		Channel: row.Channel, ValueDate: row.ValueOn, Amount: money.String(),
		Currency: row.Currency, Allocated: allocated, Allocations: allocations,
	}
	digest := paymentReceiptDigest(document)
	document.Digest = digest
	signed, err := i.signer.SignPaymentReceipt(PaymentReceiptSigningInput{
		IssuedAt: at.UTC(), IssuanceKey: row.Reference, Number: document.Number,
		PaymentReference: document.PaymentReference, ReferenceNumber: document.ReferenceNumber,
		Channel: document.Channel, ValueDate: document.ValueDate, Amount: document.Amount,
		Currency: document.Currency, Allocated: document.Allocated,
		Allocations: document.Allocations, Digest: digest,
	})
	if err != nil {
		return storedPaymentReceipt{}, fmt.Errorf("sign payment receipt %s: %w", number, err)
	}
	rawAllocations, err := json.Marshal(allocations)
	if err != nil {
		return storedPaymentReceipt{}, fmt.Errorf("encode payment receipt allocations: %w", err)
	}
	stored := storedPaymentReceipt{
		Number: number, Payment: row.Reference, ReferenceNumber: row.PaymentReference,
		Channel: row.Channel, ValueOn: row.ValueOn, AmountMinor: row.AmountMinor,
		Currency: row.Currency, FractionalDigits: row.FractionalDigits,
		Allocated: allocated, AllocationsJSON: rawAllocations, Serial: signed.Serial,
		Credential: signed.Credential, Digest: digest, IssuedAt: at.UTC(),
	}
	_, err = tx.Exec(ctx, `INSERT INTO `+paymentReceiptTable+`
		(number, payment, reference_number, channel, value_on, amount_minor, currency,
		 fractional_digits, allocated, allocations, serial, credential, digest, issued_at)
		VALUES ($1, $2, $3, $4, $5::date, $6, $7, $8, $9, $10::jsonb, $11, $12, $13, $14)`,
		stored.Number, stored.Payment, stored.ReferenceNumber, stored.Channel, stored.ValueOn,
		stored.AmountMinor, stored.Currency, stored.FractionalDigits, stored.Allocated,
		string(rawAllocations), stored.Serial, stored.Credential, stored.Digest, stored.IssuedAt)
	if err != nil {
		return storedPaymentReceipt{}, fmt.Errorf("insert payment receipt %s: %w", number, err)
	}
	if err := i.publishReceipted(ctx, tx, row, document, at.UTC()); err != nil {
		return storedPaymentReceipt{}, err
	}
	return stored, nil
}

func (i paymentReceiptIssuer) publishReceipted(ctx context.Context, tx pgx.Tx,
	row storedPayment, document PaymentReceiptDocument, at time.Time,
) error {
	order, hasOrder, err := loadPaymentReceiptOrder(ctx, tx, row.PaymentReference)
	if err != nil {
		return err
	}
	registration, account := receiptOwnerReferences(row, order, hasOrder)
	recipientCipher := ""
	if len(row.PayerNumberCipher) > 0 {
		recipientCipher = base64.StdEncoding.EncodeToString(row.PayerNumberCipher)
	}
	if registration == "" && recipientCipher == "" {
		return nil
	}
	taxpayer, known := "", true
	if registration != "" {
		taxpayer, known = i.receiptTaxpayer(ctx, registration)
	}
	if !known && recipientCipher == "" {
		return nil
	}
	if !known {
		registration, account = "", ""
	}
	payload := PaymentReceipted{
		SchemaID: SchemaPaymentReceipted, SchemaVersion: 1,
		ReceiptReference: document.Number, PaymentReference: document.ReferenceNumber,
		TaxpayerReference:     taxpayer,
		RegistrationReference: registration, AccountReference: account,
		Amount: document.Amount, Currency: document.Currency, ValueDate: document.ValueDate,
		VerificationURL: paymentReceiptVerificationLink(i.pack, document.Number),
		RecipientCipher: recipientCipher,
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encode payment receipted payload: %w", err)
	}
	return appendPaymentEvent(ctx, tx, Event{
		ID: "payment-receipted:" + document.Number, Type: PaymentReceiptedType,
		Subject: document.Number, Time: at, Data: data,
	}, 0)
}

func (i paymentReceiptIssuer) receiptTaxpayer(ctx context.Context,
	registration string,
) (string, bool) {
	if i.taxpayers == nil {
		return "", true
	}
	taxpayer, err := i.taxpayers.TaxpayerReference(ctx, registration)
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(taxpayer), true
}

func loadPaymentReceiptOrder(ctx context.Context, tx pgx.Tx,
	reference string,
) (storedPaymentOrder, bool, error) {
	reference = strings.TrimSpace(reference)
	if reference == "" {
		return storedPaymentOrder{}, false, nil
	}
	return loadPaymentOrderByReference(ctx, tx, reference)
}

func receiptOwnerReferences(row storedPayment, order storedPaymentOrder,
	hasOrder bool,
) (string, string) {
	registration, account := "", ""
	if hasOrder {
		registration, account = order.RegistrationReference, order.AccountReference
	}
	if account == "" {
		for _, outcome := range row.Outcomes {
			if outcome.AccountReference != "" {
				account = outcome.AccountReference
				break
			}
		}
	}
	return registration, account
}

// PaymentReceiptDeps are the dependencies for the receipt service.
type PaymentReceiptDeps struct {
	Store     *Store
	Pack      *countrypack.Pack
	Clock     clock.Clock
	Writer    *audit.Writer
	Signer    PaymentReceiptSigner
	Renderer  PaymentReceiptRenderer
	Taxpayers PaymentReceiptTaxpayers
}

// PaymentReceiptService reads issued receipts and serves public verification.
type PaymentReceiptService struct {
	store     *Store
	pack      *countrypack.Pack
	clock     clock.Clock
	writer    *audit.Writer
	signer    PaymentReceiptSigner
	renderer  PaymentReceiptRenderer
	taxpayers PaymentReceiptTaxpayers
	window    publiclimit.Window
}

// NewPaymentReceiptService builds the receipt read and verification service.
func NewPaymentReceiptService(deps PaymentReceiptDeps) *PaymentReceiptService {
	writer := deps.Writer
	if writer == nil && deps.Clock != nil {
		writer = audit.NewWriter(deps.Clock)
	}
	return &PaymentReceiptService{
		store: deps.Store, pack: deps.Pack, clock: deps.Clock, writer: writer,
		signer: deps.Signer, renderer: deps.Renderer, taxpayers: deps.Taxpayers,
	}
}

func (s *PaymentReceiptService) available() error {
	if s == nil || s.store == nil || s.pack == nil || s.clock == nil || s.signer == nil || s.writer == nil {
		return domain.ErrUnavailable
	}
	return nil
}

// Read returns the issued receipt for a receipt number or payment reference.
func (s *PaymentReceiptService) Read(ctx context.Context, actor auth.Principal,
	requestID, identifier string,
) (PaymentReceiptView, error) {
	_, view, err := s.readReceipt(ctx, actor, requestID, identifier)
	return view, err
}

// Document renders the stored receipt as a PDF document.
func (s *PaymentReceiptService) Document(ctx context.Context, actor auth.Principal,
	requestID, identifier string,
) ([]byte, PaymentReceiptView, error) {
	row, view, err := s.readReceipt(ctx, actor, requestID, identifier)
	if err != nil {
		return nil, PaymentReceiptView{}, err
	}
	if s.renderer == nil {
		return nil, PaymentReceiptView{}, errors.New("payment receipt document renderer unavailable")
	}
	link := paymentReceiptVerificationLink(s.pack, row.Number)
	pdf, err := s.renderer.PaymentReceiptPDF(PaymentReceiptDocumentInput{
		Number: row.Number, Serial: row.Serial, Credential: row.Credential,
		VerificationURL: link,
	})
	if err != nil {
		return nil, PaymentReceiptView{}, fmt.Errorf("render payment receipt %s: %w", row.Number, err)
	}
	return pdf, view, nil
}

// IssueCopy records a numbered copy of an issued receipt with a pack reason.
// The original receipt row is never changed.
func (s *PaymentReceiptService) IssueCopy(ctx context.Context, actor auth.Principal,
	requestID, identifier string, req PaymentReceiptCopyRequest,
) (PaymentReceiptCopyView, error) {
	if err := s.available(); err != nil {
		return PaymentReceiptCopyView{}, err
	}
	if actor.ID == "" || !actor.HasRole(auth.Role(RolePaymentsOfficer)) {
		return PaymentReceiptCopyView{}, domain.NewForbidden(domain.ReasonRoleMissing,
			paymentRolesPointer, paymentReceiptCopyRoleRequiredDetail)
	}
	reason, issue := receiptCopyReason(s.pack, req.Reason)
	if issue != nil {
		return PaymentReceiptCopyView{}, newFieldValidationError(*issue)
	}
	identifier = strings.TrimSpace(identifier)
	if identifier == "" {
		return PaymentReceiptCopyView{}, domain.ErrNotFound
	}
	var view PaymentReceiptCopyView
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		row, err := s.resolveReceipt(ctx, tx, identifier)
		if err != nil {
			return err
		}
		number, err := lockAndNextReceiptCopyNumber(ctx, tx, row.Number)
		if err != nil {
			return err
		}
		view = PaymentReceiptCopyView{
			ReceiptNumber: row.Number, Copy: true, CopyNumber: number,
			Reason: reason, Actor: actor.ID.String(), IssuedAt: s.clock.Now().UTC(),
		}
		if err := insertPaymentReceiptCopy(ctx, tx, view); err != nil {
			return err
		}
		return WriteHistory(ctx, tx, s.writer, HistoryChange{
			Record: audit.HistoryRecord{
				Target: row.Number, TargetKind: paymentReceiptTargetKind,
				Action: paymentReceiptCopyAction,
				Actor:  actor.ID, Office: string(actor.Office),
				ChangedFields:        []string{paymentReceiptCopyField},
				Reason:               reason,
				Purpose:              paymentReceiptCopyPurpose,
				BasisReference:       s.pack.Edition,
				Channel:              channelForPaymentActor(actor),
				CorrelationReference: requestID,
			},
			After: view,
		})
	})
	if err != nil {
		return PaymentReceiptCopyView{}, err
	}
	return view, nil
}

func paymentReceiptVerificationLink(pack *countrypack.Pack, number string) string {
	path := strings.Replace(paymentReceiptVerificationURL, "{receipt}", url.PathEscape(number), 1)
	return pack.Credential.PublicOrigin() + path
}

func (s *PaymentReceiptService) readReceipt(ctx context.Context, actor auth.Principal,
	requestID, identifier string,
) (storedPaymentReceipt, PaymentReceiptView, error) {
	if err := s.available(); err != nil {
		return storedPaymentReceipt{}, PaymentReceiptView{}, err
	}
	if !hasPaymentStaffRole(actor) {
		return storedPaymentReceipt{}, PaymentReceiptView{},
			domain.NewForbidden(domain.ReasonRoleMissing, paymentRolesPointer, paymentRoleRequiredDetail)
	}
	identifier = strings.TrimSpace(identifier)
	if identifier == "" {
		return storedPaymentReceipt{}, PaymentReceiptView{}, domain.ErrNotFound
	}
	var row storedPaymentReceipt
	var view PaymentReceiptView
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		loaded, err := s.resolveReceipt(ctx, tx, identifier)
		if err != nil {
			return err
		}
		row = loaded
		view, err = s.viewFor(ctx, tx, loaded)
		if err != nil {
			return err
		}
		return s.writer.RecordRead(ctx, tx, audit.Event{
			Actor: actor.ID, Office: string(actor.Office),
			Channel: channelForPaymentActor(actor), Purpose: audit.PurposeReadDetail,
			Correlation: requestID, Target: loaded.Number, TargetKind: paymentReceiptTargetKind,
		})
	})
	if err != nil {
		return storedPaymentReceipt{}, PaymentReceiptView{}, err
	}
	return row, view, nil
}

func (s *PaymentReceiptService) resolveReceipt(ctx context.Context, tx pgx.Tx,
	identifier string,
) (storedPaymentReceipt, error) {
	row, found, err := loadPaymentReceiptByNumber(ctx, tx, identifier)
	if err != nil || found {
		return row, err
	}
	payment, payFound, err := lockPaymentByReference(ctx, tx, identifier)
	if err != nil {
		return storedPaymentReceipt{}, err
	}
	if !payFound {
		return storedPaymentReceipt{}, domain.ErrNotFound
	}
	issued, ok, err := paymentReceiptIssuer{
		pack: s.pack, signer: s.signer, taxpayers: s.taxpayers,
	}.issueForRowTx(ctx, tx, payment, s.clock.Now().UTC())
	if err != nil {
		return storedPaymentReceipt{}, err
	}
	if !ok {
		return storedPaymentReceipt{}, domain.NewConflict(domain.ReasonReceiptNotReady,
			paymentReceiptNotReadyPointer, paymentReceiptNotReadyDetail)
	}
	return issued, nil
}
func (s *PaymentReceiptService) viewFor(ctx context.Context, tx pgx.Tx,
	row storedPaymentReceipt,
) (PaymentReceiptView, error) {
	document, err := row.document()
	if err != nil {
		return PaymentReceiptView{}, err
	}
	state, reversedOn, err := loadPaymentReceiptState(ctx, tx, row.Payment)
	if err != nil {
		return PaymentReceiptView{}, err
	}
	copies, err := loadPaymentReceiptCopies(ctx, tx, row.Number)
	if err != nil {
		return PaymentReceiptView{}, err
	}
	return PaymentReceiptView{
		Number: row.Number, PaymentReference: row.Payment,
		ReferenceNumber: row.ReferenceNumber, Channel: row.Channel,
		ValueDate: row.ValueOn, Amount: document.Amount, Currency: row.Currency,
		Allocated: row.Allocated, Allocations: document.Allocations,
		State: state, ReversedOn: reversedOn, Serial: row.Serial,
		DocumentSHA256: row.Digest, IssuedAt: row.IssuedAt.UTC(),
		Credential: row.Credential, Copies: copies,
	}, nil
}

func loadPaymentReceiptState(ctx context.Context, db paymentReceiptQuerier,
	payment string,
) (string, string, error) {
	var state, reversedOn string
	err := db.QueryRow(ctx, `SELECT state, COALESCE(to_char(reversed_on, 'YYYY-MM-DD'), '')
		FROM payments.payment WHERE reference = $1`, payment).Scan(&state, &reversedOn)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", domain.ErrNotFound
	}
	if err != nil {
		return "", "", fmt.Errorf("load payment state for receipt: %w", err)
	}
	return state, reversedOn, nil
}

// Verify checks one receipt proof and its current payment state for the named
// client under the pack's public lookup limits.
func (s *PaymentReceiptService) Verify(ctx context.Context, client, identifier string,
	digests []string,
) (PaymentReceiptVerification, time.Duration, error) {
	if err := s.available(); err != nil {
		return PaymentReceiptVerification{}, 0, err
	}
	now := s.clock.Now().UTC()
	if retry := s.window.Admit(client, now, s.pack.PublicLookup); retry > 0 {
		return PaymentReceiptVerification{}, retry, nil
	}
	row, found, err := s.loadVerifiableReceipt(ctx, strings.TrimSpace(identifier))
	if err != nil {
		return PaymentReceiptVerification{}, 0, err
	}
	if !found {
		return PaymentReceiptVerification{}, 0, domain.ErrNotFound
	}
	state, reversedOn, err := loadPaymentReceiptState(ctx, s.store, row.Payment)
	if err != nil {
		return PaymentReceiptVerification{}, 0, err
	}
	result := s.verifyStoredReceipt(row, state, reversedOn, digests)
	return result, 0, nil
}

func (s *PaymentReceiptService) loadVerifiableReceipt(ctx context.Context, identifier string,
) (storedPaymentReceipt, bool, error) {
	if identifier == "" {
		return storedPaymentReceipt{}, false, nil
	}
	row, found, err := loadPaymentReceiptByNumber(ctx, s.store, identifier)
	if err != nil || found {
		return row, found, err
	}
	return loadPaymentReceiptByPayment(ctx, s.store, identifier)
}

func (s *PaymentReceiptService) verifyStoredReceipt(row storedPaymentReceipt, state,
	reversedOn string, digests []string,
) PaymentReceiptVerification {
	document, ok := s.signer.VerifyPaymentReceipt(row.Credential)
	if !ok {
		return PaymentReceiptVerification{}
	}
	facts, err := row.document()
	if err != nil || !sameReceiptDocument(document, facts) {
		return PaymentReceiptVerification{}
	}
	recomputed := paymentReceiptDigest(facts)
	if recomputed != row.Digest || document.Digest != row.Digest {
		return PaymentReceiptVerification{}
	}
	if len(digests) > 0 && (len(digests) != 1 || digests[0] != row.Digest) {
		return PaymentReceiptVerification{}
	}
	return verifiedReceiptView(row, facts, state, reversedOn)
}

func sameReceiptDocument(left, right PaymentReceiptDocument) bool {
	if left.Number != right.Number || left.PaymentReference != right.PaymentReference ||
		left.ReferenceNumber != right.ReferenceNumber || left.Channel != right.Channel ||
		left.ValueDate != right.ValueDate || left.Amount != right.Amount ||
		left.Currency != right.Currency || left.Allocated != right.Allocated ||
		len(left.Allocations) != len(right.Allocations) {
		return false
	}
	for i := range left.Allocations {
		if left.Allocations[i] != right.Allocations[i] {
			return false
		}
	}
	return true
}

func verifiedReceiptView(row storedPaymentReceipt, facts PaymentReceiptDocument,
	state, reversedOn string,
) PaymentReceiptVerification {
	allocated := facts.Allocated
	status := "valid"
	if state == PaymentStateReversed {
		status = PaymentStateReversed
	}
	return PaymentReceiptVerification{
		Valid: true, SignatureValid: true, Status: status, State: state,
		ReversedOn: reversedOn, Number: facts.Number, PaymentReference: facts.PaymentReference,
		ReferenceNumber: facts.ReferenceNumber, Channel: facts.Channel,
		ValueDate: facts.ValueDate, Amount: facts.Amount, Currency: facts.Currency,
		Allocated: &allocated, Allocations: facts.Allocations, DocumentSHA256: row.Digest,
	}
}
