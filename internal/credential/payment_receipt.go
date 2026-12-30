package credential

import (
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// KindPaymentReceipt is the pack-configured credential kind for a payment
// receipt issued to a payer once the ledger answers every payment part.
const (
	KindPaymentReceipt         = "payment_receipt"
	paymentReceiptIssuePrefix  = "payment receipt issuance: "
	paymentReceiptVerifyPrefix = "payment receipt verification: "
)

// PaymentReceiptDocument is the signed verifiable receipt issued for a
// payment. The digest binds the receipt facts stored beside the credential.
type PaymentReceiptDocument struct {
	Context           []string              `json:"@context"`
	ID                string                `json:"id"`
	Type              []string              `json:"type"`
	Issuer            string                `json:"issuer"`
	ValidFrom         string                `json:"validFrom"`
	CredentialSubject PaymentReceiptSubject `json:"credentialSubject"`
}

// PaymentReceiptSubject carries the payment facts bound by a receipt
// signature.
type PaymentReceiptSubject struct {
	Number           string                     `json:"number"`
	PaymentReference string                     `json:"payment_reference"`
	ReferenceNumber  string                     `json:"reference_number"`
	Channel          string                     `json:"channel"`
	ValueDate        string                     `json:"value_date"`
	Amount           string                     `json:"amount"`
	Currency         string                     `json:"currency"`
	Allocated        bool                       `json:"allocated"`
	Allocations      []PaymentReceiptAllocation `json:"allocations"`
	Digest           string                     `json:"digest"`
	IssuedAt         string                     `json:"issued_at"`
}

// PaymentReceiptAllocation is one liability component the ledger cleared.
type PaymentReceiptAllocation struct {
	LiabilityReference string `json:"liability_reference"`
	Component          string `json:"component"`
	Amount             string `json:"amount"`
}

// PaymentReceiptInput describes one payment receipt to sign. IssuanceKey
// selects the stable serial, as it does for other signed credentials.
type PaymentReceiptInput struct {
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

// SignedPaymentReceipt is one signed payment receipt and its compact JOSE
// form.
type SignedPaymentReceipt struct {
	Serial   string                 `json:"serial"`
	Compact  string                 `json:"credential"`
	Document PaymentReceiptDocument `json:"document"`
}

// SignPaymentReceipt builds and signs one payment receipt with the shared
// Ed25519 signer key and compact JOSE proof. The serial is stable for the
// issuance key.
func (s *Signer) SignPaymentReceipt(input PaymentReceiptInput) (SignedPaymentReceipt, error) {
	normalized, err := s.validatePaymentReceiptInput(input)
	if err != nil {
		return SignedPaymentReceipt{}, err
	}
	serial := s.serialFor(KindPaymentReceipt, normalized.IssuanceKey)
	issuedAt := normalized.IssuedAt.In(time.UTC).Format(time.RFC3339Nano)
	document := PaymentReceiptDocument{
		Context:   slices.Clone(s.contexts),
		ID:        "urn:civiclevy:credential:" + serial,
		Type:      slices.Clone(s.paymentReceiptTypes),
		Issuer:    s.issuer,
		ValidFrom: issuedAt,
		CredentialSubject: PaymentReceiptSubject{
			Number:           normalized.Number,
			PaymentReference: normalized.PaymentReference,
			ReferenceNumber:  normalized.ReferenceNumber,
			Channel:          normalized.Channel,
			ValueDate:        normalized.ValueDate,
			Amount:           normalized.Amount,
			Currency:         normalized.Currency,
			Allocated:        normalized.Allocated,
			Allocations:      slices.Clone(normalized.Allocations),
			Digest:           normalized.Digest,
			IssuedAt:         issuedAt,
		},
	}
	compact, err := s.signDocument(document)
	if err != nil {
		return SignedPaymentReceipt{}, err
	}
	return SignedPaymentReceipt{Serial: serial, Compact: compact, Document: document}, nil
}

func (s *Signer) validatePaymentReceiptInput(input PaymentReceiptInput) (PaymentReceiptInput, error) {
	if s == nil || len(s.privateKey) != ed25519.PrivateKeySize {
		return PaymentReceiptInput{}, errors.New(paymentReceiptIssuePrefix + "signer unavailable")
	}
	input.IssuanceKey = strings.TrimSpace(input.IssuanceKey)
	input.Number = strings.TrimSpace(input.Number)
	input.PaymentReference = strings.TrimSpace(input.PaymentReference)
	input.ReferenceNumber = strings.TrimSpace(input.ReferenceNumber)
	input.Channel = strings.TrimSpace(input.Channel)
	input.ValueDate = strings.TrimSpace(input.ValueDate)
	input.Amount = strings.TrimSpace(input.Amount)
	input.Currency = strings.TrimSpace(input.Currency)
	input.Digest = strings.TrimSpace(input.Digest)
	if input.IssuanceKey == "" || input.Number == "" || input.PaymentReference == "" ||
		input.Channel == "" || input.ValueDate == "" || input.Amount == "" ||
		input.Currency == "" || input.IssuedAt.IsZero() || !validReceiptDigest(input.Digest) {
		return PaymentReceiptInput{}, errors.New(paymentReceiptIssuePrefix + "required field missing")
	}
	if _, err := time.Parse(time.DateOnly, input.ValueDate); err != nil {
		return PaymentReceiptInput{}, errors.New(paymentReceiptIssuePrefix + "invalid value date")
	}
	allocations, err := normalizePaymentReceiptAllocations(input.Allocations, input.Allocated)
	if err != nil {
		return PaymentReceiptInput{}, err
	}
	input.Allocations = allocations
	return input, nil
}

func normalizePaymentReceiptAllocations(items []PaymentReceiptAllocation, allocated bool,
) ([]PaymentReceiptAllocation, error) {
	out := make([]PaymentReceiptAllocation, 0, len(items))
	for _, item := range items {
		item.LiabilityReference = strings.TrimSpace(item.LiabilityReference)
		item.Component = strings.TrimSpace(item.Component)
		item.Amount = strings.TrimSpace(item.Amount)
		if item.LiabilityReference == "" || item.Component == "" || item.Amount == "" {
			return nil, errors.New(paymentReceiptIssuePrefix + "incomplete allocation")
		}
		out = append(out, item)
	}
	if !allocated && len(out) > 0 {
		return nil, errors.New(paymentReceiptIssuePrefix + "unallocated receipt names allocations")
	}
	return out, nil
}

// VerifyPaymentReceipt verifies a compact JOSE payment receipt offline with
// pub and returns its decoded document.
func VerifyPaymentReceipt(compact string, pub ed25519.PublicKey) (PaymentReceiptDocument, error) {
	if len(pub) != ed25519.PublicKeySize {
		return PaymentReceiptDocument{}, errors.New(paymentReceiptVerifyPrefix + "verification key unavailable")
	}
	parts := strings.Split(compact, ".")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return PaymentReceiptDocument{}, errors.New(paymentReceiptVerifyPrefix + "malformed compact receipt")
	}
	payloadBytes, err := verifyCompactParts(parts, pub)
	if err != nil {
		return PaymentReceiptDocument{}, err
	}
	var document PaymentReceiptDocument
	if err := json.Unmarshal(payloadBytes, &document); err != nil {
		return PaymentReceiptDocument{}, errors.New(paymentReceiptVerifyPrefix + "invalid payload")
	}
	if err := validatePaymentReceiptDocument(document); err != nil {
		return PaymentReceiptDocument{}, err
	}
	return document, nil
}

// VerifyPaymentReceipt accepts only a payment receipt proof from this issuer,
// pack type and contexts.
func (s *Signer) VerifyPaymentReceipt(compact string) (PaymentReceiptDocument, bool) {
	if s == nil || len(s.publicKey) != ed25519.PublicKeySize {
		return PaymentReceiptDocument{}, false
	}
	document, err := VerifyPaymentReceipt(compact, s.publicKey)
	if err != nil || document.Issuer != s.issuer ||
		!slices.Equal(document.Type, s.paymentReceiptTypes) ||
		!slices.Equal(document.Context, s.contexts) {
		return PaymentReceiptDocument{}, false
	}
	return document, true
}

func validatePaymentReceiptDocument(document PaymentReceiptDocument) error {
	if !validPaymentReceiptEnvelope(document) {
		return errors.New(paymentReceiptVerifyPrefix + "incomplete receipt")
	}
	if _, err := time.Parse(time.RFC3339Nano, document.ValidFrom); err != nil {
		return errors.New(paymentReceiptVerifyPrefix + "invalid validFrom")
	}
	subject := document.CredentialSubject
	if subject.Number == "" || subject.PaymentReference == "" || subject.Channel == "" ||
		subject.ValueDate == "" || subject.Amount == "" || subject.Currency == "" ||
		subject.IssuedAt == "" || !validReceiptDigest(subject.Digest) {
		return errors.New(paymentReceiptVerifyPrefix + "incomplete receipt subject")
	}
	if _, err := time.Parse(time.RFC3339Nano, subject.IssuedAt); err != nil {
		return errors.New(paymentReceiptVerifyPrefix + "invalid issued_at")
	}
	if _, err := time.Parse(time.DateOnly, subject.ValueDate); err != nil {
		return errors.New(paymentReceiptVerifyPrefix + "invalid value_date")
	}
	if _, err := normalizePaymentReceiptAllocations(subject.Allocations, subject.Allocated); err != nil {
		return fmt.Errorf(paymentReceiptVerifyPrefix+"%w", err)
	}
	return nil
}

func validPaymentReceiptEnvelope(document PaymentReceiptDocument) bool {
	return len(document.Context) > 0 && document.ID != "" && document.Issuer != "" &&
		len(document.Type) > 0 && slices.Contains(document.Type, "VerifiableCredential")
}

func validReceiptDigest(digest string) bool {
	decoded, err := hex.DecodeString(digest)
	return err == nil && len(decoded) == 32 && digest == strings.ToLower(digest)
}
