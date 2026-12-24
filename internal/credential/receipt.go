package credential

import (
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Receipt kinds signed for Filing. The pack configures each family's
// credential types and serial prefix.
const (
	KindFactOfFilingReceipt = "fact_of_filing_receipt"
	KindFilingReceipt       = "filing_receipt"
)

// ReceiptDocument is the signed verifiable receipt issued for a filing.
type ReceiptDocument struct {
	Context           []string       `json:"@context"`
	ID                string         `json:"id"`
	Type              []string       `json:"type"`
	Issuer            string         `json:"issuer"`
	ValidFrom         string         `json:"validFrom"`
	CredentialSubject ReceiptSubject `json:"credentialSubject"`
}

// ReceiptSubject carries the filing facts bound by a receipt signature.
type ReceiptSubject struct {
	Taxpayer    string `json:"taxpayer_reference"`
	ReturnType  string `json:"return_type"`
	PeriodStart string `json:"period_start"`
	PeriodEnd   string `json:"period_end"`
	Version     int    `json:"version"`
	Digest      string `json:"digest"`
	FiledAt     string `json:"filed_at"`
	FiledOn     string `json:"filed_on"`
}

// ReceiptInput describes one filing receipt to sign. IssuanceKey selects the
// stable serial, as it does for other signed credentials.
type ReceiptInput struct {
	FiledAt     time.Time
	IssuanceKey string
	Kind        string
	Taxpayer    string
	ReturnType  string
	PeriodStart string
	PeriodEnd   string
	Version     int
	Digest      string
	FiledOn     string
}

// SignedReceipt is one signed filing receipt and its compact JOSE form.
type SignedReceipt struct {
	Serial   string          `json:"serial"`
	Compact  string          `json:"credential"`
	Document ReceiptDocument `json:"document"`
}

// SignReceipt builds and signs one filing receipt with the shared Ed25519
// signer key and compact JOSE proof. The serial is stable for the issuance key.
func (s *Signer) SignReceipt(input ReceiptInput) (SignedReceipt, error) {
	normalized, err := s.validateReceiptInput(input)
	if err != nil {
		return SignedReceipt{}, err
	}
	types := s.filingReceiptTypes
	if normalized.Kind == KindFactOfFilingReceipt {
		types = s.factOfFilingReceiptTypes
	}
	serial := s.serialFor(normalized.Kind, normalized.IssuanceKey)
	filedAt := normalized.FiledAt.In(time.UTC).Format(time.RFC3339Nano)
	document := ReceiptDocument{
		Context:   slices.Clone(s.contexts),
		ID:        "urn:civiclevy:credential:" + serial,
		Type:      slices.Clone(types),
		Issuer:    s.issuer,
		ValidFrom: filedAt,
		CredentialSubject: ReceiptSubject{
			Taxpayer:    normalized.Taxpayer,
			ReturnType:  normalized.ReturnType,
			PeriodStart: normalized.PeriodStart,
			PeriodEnd:   normalized.PeriodEnd,
			Version:     normalized.Version,
			Digest:      normalized.Digest,
			FiledAt:     filedAt,
			FiledOn:     normalized.FiledOn,
		},
	}
	compact, err := s.signDocument(document)
	if err != nil {
		return SignedReceipt{}, err
	}
	return SignedReceipt{Serial: serial, Compact: compact, Document: document}, nil
}

func (s *Signer) validateReceiptInput(input ReceiptInput) (ReceiptInput, error) {
	if s == nil || len(s.privateKey) != ed25519.PrivateKeySize {
		return ReceiptInput{}, fmt.Errorf("receipt issuance: signer unavailable")
	}
	input.IssuanceKey = strings.TrimSpace(input.IssuanceKey)
	input.Kind = strings.TrimSpace(input.Kind)
	input.Taxpayer = strings.TrimSpace(input.Taxpayer)
	input.ReturnType = strings.TrimSpace(input.ReturnType)
	input.PeriodStart = strings.TrimSpace(input.PeriodStart)
	input.PeriodEnd = strings.TrimSpace(input.PeriodEnd)
	input.Digest = strings.TrimSpace(input.Digest)
	input.FiledOn = strings.TrimSpace(input.FiledOn)
	if input.IssuanceKey == "" || input.Taxpayer == "" || input.ReturnType == "" ||
		input.PeriodStart == "" || input.PeriodEnd == "" || input.Version < 1 ||
		input.Digest == "" || input.FiledAt.IsZero() || input.FiledOn == "" {
		return ReceiptInput{}, fmt.Errorf("receipt issuance: required field missing")
	}
	if input.Kind != KindFilingReceipt && input.Kind != KindFactOfFilingReceipt {
		return ReceiptInput{}, fmt.Errorf("receipt issuance: unsupported kind %q", input.Kind)
	}
	if err := validateReceiptDates(input.PeriodStart, input.PeriodEnd, input.FiledOn); err != nil {
		return ReceiptInput{}, fmt.Errorf("receipt issuance: %w", err)
	}
	return input, nil
}

func validateReceiptDates(periodStart, periodEnd, filedOn string) error {
	start, err := time.Parse(time.DateOnly, periodStart)
	if err != nil {
		return errors.New("invalid period start")
	}
	end, err := time.Parse(time.DateOnly, periodEnd)
	if err != nil {
		return errors.New("invalid period end")
	}
	if !start.Before(end) {
		return errors.New("period end must follow start")
	}
	if _, err := time.Parse(time.DateOnly, filedOn); err != nil {
		return errors.New("invalid filing day")
	}
	return nil
}

// VerifyReceipt verifies a compact JOSE filing receipt offline with pub and
// returns its decoded document.
func VerifyReceipt(compact string, pub ed25519.PublicKey) (ReceiptDocument, error) {
	if len(pub) != ed25519.PublicKeySize {
		return ReceiptDocument{}, fmt.Errorf("receipt verification: verification key unavailable")
	}
	parts := strings.Split(compact, ".")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return ReceiptDocument{}, fmt.Errorf("receipt verification: malformed compact receipt")
	}
	payloadBytes, err := verifyCompactParts(parts, pub)
	if err != nil {
		return ReceiptDocument{}, err
	}
	var document ReceiptDocument
	if err := json.Unmarshal(payloadBytes, &document); err != nil {
		return ReceiptDocument{}, fmt.Errorf("receipt verification: invalid payload")
	}
	if err := validateReceiptDocument(document); err != nil {
		return ReceiptDocument{}, err
	}
	return document, nil
}

func validateReceiptDocument(document ReceiptDocument) error {
	if !validReceiptEnvelope(document) {
		return errors.New("receipt verification: incomplete receipt")
	}
	if _, err := time.Parse(time.RFC3339Nano, document.ValidFrom); err != nil {
		return errors.New("receipt verification: invalid validFrom")
	}
	return validateReceiptSubject(document.CredentialSubject)
}

func validReceiptEnvelope(document ReceiptDocument) bool {
	return len(document.Context) > 0 && document.ID != "" && document.Issuer != "" &&
		len(document.Type) > 0 && slices.Contains(document.Type, "VerifiableCredential")
}

func validateReceiptSubject(subject ReceiptSubject) error {
	if subject.Taxpayer == "" || subject.ReturnType == "" || subject.PeriodStart == "" ||
		subject.PeriodEnd == "" || subject.Version < 1 || subject.Digest == "" ||
		subject.FiledAt == "" || subject.FiledOn == "" {
		return errors.New("receipt verification: incomplete receipt subject")
	}
	if _, err := time.Parse(time.RFC3339Nano, subject.FiledAt); err != nil {
		return errors.New("receipt verification: invalid filed_at")
	}
	if err := validateReceiptDates(subject.PeriodStart, subject.PeriodEnd, subject.FiledOn); err != nil {
		return fmt.Errorf("receipt verification: %w", err)
	}
	return nil
}
