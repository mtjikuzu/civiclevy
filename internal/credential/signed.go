package credential

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// Document is the W3C Verifiable Credential 2.0 payload carried in
// the JOSE payload of a signed registry credential.
type Document struct {
	CredentialStatus  *StatusEntry `json:"credentialStatus,omitempty"`
	Context           []string     `json:"@context"`
	ID                string       `json:"id"`
	Type              []string     `json:"type"`
	Issuer            string       `json:"issuer"`
	ValidUntil        string       `json:"validUntil,omitempty"`
	ValidFrom         string       `json:"validFrom"`
	CredentialSubject Subject      `json:"credentialSubject"`
}

// KindRefund identifies a VAT refund certificate.
const KindRefund = "vat_refund"

// RefundTerms binds the authorised signatories and pack ceiling to the proof.
type RefundTerms struct {
	Period      string   `json:"period"`
	Signatories []string `json:"signatories"`
	Ceiling     string   `json:"ceiling"`
}

// Subject identifies the taxpayer and registration the credential
// asserts. EffectiveDate is inside the signed payload so changing it fails
// offline verification.
type Subject struct {
	Refund                *RefundTerms `json:"refund,omitempty"`
	PhysicalAddress       string       `json:"physical_address,omitempty"`
	Reason                string       `json:"reason,omitempty"`
	ID                    string       `json:"id"`
	TIN                   string       `json:"tin"`
	TaxType               string       `json:"tax_type,omitempty"`
	RegistrationReference string       `json:"registration_reference"`
	EffectiveDate         string       `json:"effective_date"`
	Status                string       `json:"status"`
}

// IssueInput describes one credential issuance. IssuanceKey selects the stable
// serial and makes repeated deliveries converge.
type IssueInput struct {
	Refund *RefundTerms
	// A replacement inherits the original validity, including an open end.
	Replacement           bool
	ValidUntil            *time.Time
	PhysicalAddress       string
	StatusIndex           *int64
	Reason                string
	IssuanceKey           string
	Kind                  string
	Taxpayer              string
	TIN                   string
	TaxType               string
	RegistrationReference string
	EffectiveDate         string
	IssuedAt              time.Time
}

// SignedCredential is one signed W3C Verifiable Credential 2.0 payload and its
// compact JOSE representation.
type SignedCredential struct {
	Serial   string   `json:"serial"`
	Compact  string   `json:"credential"`
	Document Document `json:"document"`
}

// Signer signs registry credentials with Ed25519 JOSE using pack-configured
// issuer, contexts, credential types, serial prefixes and local keys.
type Signer struct {
	refundTypes               []string
	refundPrefix              string
	tinRule                   countrypack.TINRule
	validity                  map[string]countrypack.CredentialValidity
	verificationBase          string
	statusURL                 string
	closureTypes              []string
	closurePrefix             string
	noticeTypes               []string
	noticePrefix              string
	factOfFilingReceiptTypes  []string
	factOfFilingReceiptPrefix string
	filingReceiptTypes        []string
	filingReceiptPrefix       string
	paymentReceiptTypes       []string
	paymentReceiptPrefix      string
	issuer                    string
	contexts                  []string
	regTypes                  []string
	taxTypes                  []string
	regPrefix                 string
	taxPrefix                 string
	keyID                     string
	pack                      *countrypack.Pack
	privateKey                ed25519.PrivateKey
	publicKey                 ed25519.PublicKey
	marshal                   func(any) ([]byte, error)
}

// NewSigner builds a signer from the validated country pack credential policy.
func NewSigner(pack *countrypack.Pack) (*Signer, error) {
	if pack == nil {
		return nil, fmt.Errorf("credential signer: country pack unavailable")
	}
	policy := pack.Credential
	if !completeCredentialPolicy(policy) {
		return nil, fmt.Errorf("credential signer: incomplete pack credential policy")
	}
	seed, err := decodeKey(policy.SigningSeed, ed25519.SeedSize)
	if err != nil {
		return nil, fmt.Errorf("credential signer: invalid signing seed")
	}
	pub, err := decodeKey(policy.PublicKey, ed25519.PublicKeySize)
	if err != nil {
		return nil, fmt.Errorf("credential signer: invalid public key")
	}
	privateKey := ed25519.NewKeyFromSeed(seed)
	derived := privateKey.Public().(ed25519.PublicKey)
	if !derived.Equal(ed25519.PublicKey(pub)) {
		return nil, fmt.Errorf("credential signer: public key does not match signing seed")
	}
	return &Signer{
		refundTypes: slices.Clone(policy.RefundTypes), refundPrefix: policy.RefundSerialPrefix,
		tinRule:      pack.TINRule(),
		closureTypes: slices.Clone(policy.DeregistrationTypes), closurePrefix: policy.DeregistrationSerialPrefix,
		validity:                  policy.Validity,
		verificationBase:          policy.VerificationBaseURL(),
		statusURL:                 policy.StatusListURL,
		noticeTypes:               append([]string(nil), policy.NoticeTypes...),
		noticePrefix:              policy.NoticeSerialPrefix,
		factOfFilingReceiptTypes:  slices.Clone(policy.FactOfFilingReceiptTypes),
		factOfFilingReceiptPrefix: policy.FactOfFilingReceiptSerialPrefix,
		filingReceiptTypes:        slices.Clone(policy.FilingReceiptTypes),
		filingReceiptPrefix:       policy.FilingReceiptSerialPrefix,
		paymentReceiptTypes:       slices.Clone(policy.PaymentReceiptTypes),
		paymentReceiptPrefix:      policy.PaymentReceiptSerialPrefix,
		issuer:                    policy.Issuer, contexts: append([]string(nil), policy.Contexts...),
		regTypes:  append([]string(nil), policy.RegistrationTypes...),
		taxTypes:  append([]string(nil), policy.TaxTypeTypes...),
		regPrefix: policy.RegistrationSerialPrefix, taxPrefix: policy.TaxTypeSerialPrefix,
		keyID: policy.KeyID, pack: pack, privateKey: privateKey, publicKey: derived,
		marshal: json.Marshal,
	}, nil
}

func completeCredentialPolicy(policy countrypack.CredentialPolicy) bool {
	return strings.TrimSpace(policy.Issuer) != "" && len(policy.Contexts) > 0 &&
		len(policy.RegistrationTypes) > 0 && len(policy.TaxTypeTypes) > 0 &&
		policy.RegistrationSerialPrefix != "" && policy.TaxTypeSerialPrefix != "" &&
		len(policy.FactOfFilingReceiptTypes) > 0 && len(policy.FilingReceiptTypes) > 0 &&
		len(policy.PaymentReceiptTypes) > 0 &&
		policy.FactOfFilingReceiptSerialPrefix != "" && policy.FilingReceiptSerialPrefix != "" &&
		policy.PaymentReceiptSerialPrefix != "" && strings.TrimSpace(policy.KeyID) != ""
}

func decodeKey(encoded string, size int) ([]byte, error) {
	decoded, err := hex.DecodeString(strings.TrimSpace(encoded))
	if err != nil || len(decoded) != size {
		return nil, fmt.Errorf("invalid key")
	}
	return decoded, nil
}

// PublicKey returns the local Ed25519 verification key for offline checks.
func (s *Signer) PublicKey() ed25519.PublicKey {
	if s == nil {
		return nil
	}
	return append(ed25519.PublicKey(nil), s.publicKey...)
}

// KeyID returns the verification key identifier recorded in JOSE headers.
func (s *Signer) KeyID() string {
	if s == nil {
		return ""
	}
	return s.keyID
}

func (s *Signer) serialFor(kind, issuanceKey string) string {
	prefix := s.regPrefix
	switch kind {
	case KindTaxType:
		prefix = s.taxPrefix
	case KindNotice:
		prefix = s.noticePrefix
	case KindDeregistration:
		prefix = s.closurePrefix
	case KindRefund:
		prefix = s.refundPrefix
	case KindFilingReceipt:
		prefix = s.filingReceiptPrefix
	case KindFactOfFilingReceipt:
		prefix = s.factOfFilingReceiptPrefix
	case KindPaymentReceipt:
		prefix = s.paymentReceiptPrefix
	}
	sum := sha256.Sum256([]byte("credential|" + kind + "|" + issuanceKey))
	return prefix + "-" + strings.ToUpper(hex.EncodeToString(sum[:8]))
}

func (s *Signer) validateInput(input IssueInput) (IssueInput, error) {
	if s == nil || len(s.privateKey) != ed25519.PrivateKeySize {
		return IssueInput{}, fmt.Errorf("credential signer unavailable")
	}
	input.IssuanceKey = strings.TrimSpace(input.IssuanceKey)
	input.Kind = strings.TrimSpace(input.Kind)
	input.Taxpayer = strings.TrimSpace(input.Taxpayer)
	input.TIN = strings.TrimSpace(input.TIN)
	input.TaxType = strings.TrimSpace(input.TaxType)
	input.RegistrationReference = strings.TrimSpace(input.RegistrationReference)
	input.EffectiveDate = strings.TrimSpace(input.EffectiveDate)
	if input.IssuanceKey == "" || input.Taxpayer == "" || input.TIN == "" ||
		input.RegistrationReference == "" || input.EffectiveDate == "" || input.IssuedAt.IsZero() {
		return IssueInput{}, fmt.Errorf("credential issuance: required field missing")
	}
	if err := input.validateKind(); err != nil {
		return IssueInput{}, err
	}
	if _, err := time.Parse("2006-01-02", input.EffectiveDate); err != nil {
		return IssueInput{}, fmt.Errorf("credential issuance: invalid effective date %q", input.EffectiveDate)
	}
	return input, nil
}

func (input IssueInput) validateKind() error {
	switch input.Kind {
	case KindRegistration, KindNotice, KindDeregistration:
	case KindRefund:
		if input.Refund == nil || (input.Refund.Period != countrypack.RefundQuarterly && input.Refund.Period != countrypack.RefundAnnual) || len(input.Refund.Signatories) == 0 || input.Refund.Ceiling == "" || input.ValidUntil == nil {
			return errors.New("missing refund terms")
		}
	case KindTaxType:
		if input.TaxType == "" {
			return errors.New("credential issuance: tax type required")
		}
	default:
		return fmt.Errorf("credential issuance: unsupported kind %q", input.Kind)
	}
	return nil
}

func (s *Signer) validUntil(in IssueInput) string {
	if !in.Replacement && in.Kind != KindRefund {
		days := s.validity[in.Kind].Days
		if days == 0 {
			return ""
		}
		return localDayPlus(s.pack, in.IssuedAt, days-1) + "T23:59:59Z"
	}
	if in.ValidUntil == nil {
		return ""
	}
	return in.ValidUntil.In(time.UTC).Format(time.DateOnly) + "T23:59:59Z"
}

const subjectDeregistered = "deregistered"

// Sign builds and signs one W3C Verifiable Credential 2.0 with an Ed25519 JOSE
// proof. The serial is stable for the issuance key.
func (s *Signer) Sign(input IssueInput) (SignedCredential, error) {
	normalized, err := s.validateInput(input)
	if err != nil {
		return SignedCredential{}, err
	}
	serial := s.serialFor(normalized.Kind, normalized.IssuanceKey)
	types := s.regTypes
	switch normalized.Kind {
	case KindTaxType:
		types = s.taxTypes
	case KindNotice:
		types = s.noticeTypes
	case KindDeregistration:
		types = s.closureTypes
	case KindRefund:
		types = s.refundTypes
	}
	document := Document{
		Context:    append([]string(nil), s.contexts...),
		ID:         "urn:civiclevy:credential:" + serial,
		Type:       append([]string(nil), types...),
		Issuer:     s.issuer,
		ValidUntil: s.validUntil(normalized),
		ValidFrom:  normalized.IssuedAt.In(time.UTC).Format(time.RFC3339),
		CredentialSubject: Subject{
			ID:                    normalized.Taxpayer,
			PhysicalAddress:       normalized.PhysicalAddress,
			TIN:                   normalized.TIN,
			TaxType:               normalized.TaxType,
			RegistrationReference: normalized.RegistrationReference,
			EffectiveDate:         normalized.EffectiveDate,
			Status:                StatusValid,
		},
	}
	if normalized.Kind == KindRefund {
		document.ValidFrom = normalized.EffectiveDate + "T00:00:00Z"
		document.CredentialSubject.Refund = normalized.Refund
	}
	if normalized.Kind == KindNotice || normalized.Kind == KindDeregistration {
		document.CredentialSubject.Status = subjectDeregistered
		document.CredentialSubject.Reason = normalized.Reason
	}
	if normalized.StatusIndex != nil {
		document.CredentialStatus = s.entry(*normalized.StatusIndex)
	}
	compact, err := s.signDocument(document)
	if err != nil {
		return SignedCredential{}, err
	}
	return SignedCredential{Serial: serial, Compact: compact, Document: document}, nil
}

func (s *Signer) signDocument(document any) (string, error) {
	return s.signCompact("vc+jwt", document)
}

func (s *Signer) signCompact(typ string, document any) (string, error) {
	headerJSON, err := s.marshal(struct {
		Alg string `json:"alg"`
		Typ string `json:"typ"`
		Kid string `json:"kid"`
	}{Alg: "EdDSA", Typ: typ, Kid: s.keyID})
	if err != nil {
		return "", fmt.Errorf("credential issuance: encode header: %w", err)
	}
	payloadJSON, err := s.marshal(document)
	if err != nil {
		return "", fmt.Errorf("credential issuance: encode payload: %w", err)
	}
	signingInput := base64.RawURLEncoding.EncodeToString(headerJSON) + "." +
		base64.RawURLEncoding.EncodeToString(payloadJSON)
	signature := ed25519.Sign(s.privateKey, []byte(signingInput))
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(signature), nil
}

// VerifyCredential verifies a compact JOSE credential offline with pub and
// returns its decoded W3C Verifiable Credential 2.0 document.
func VerifyCredential(compact string, pub ed25519.PublicKey) (Document, error) {
	if len(pub) != ed25519.PublicKeySize {
		return Document{}, fmt.Errorf("credential verification: verification key unavailable")
	}
	parts := strings.Split(compact, ".")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return Document{}, fmt.Errorf("credential verification: malformed compact credential")
	}
	payloadBytes, err := verifyCompactParts(parts, pub)
	if err != nil {
		return Document{}, err
	}
	var document Document
	if err := json.Unmarshal(payloadBytes, &document); err != nil {
		return Document{}, fmt.Errorf("credential verification: invalid payload")
	}
	if err := validateDocument(document); err != nil {
		return Document{}, err
	}
	return document, nil
}

func verifyCompactParts(parts []string, pub ed25519.PublicKey) ([]byte, error) {
	return verifyCompactType(parts, pub, "vc+jwt")
}

func verifyCompactType(parts []string, pub ed25519.PublicKey, typ string) ([]byte, error) {
	headerBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, fmt.Errorf("credential verification: malformed header")
	}
	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, fmt.Errorf("credential verification: malformed payload")
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(signature) != ed25519.SignatureSize {
		return nil, fmt.Errorf("credential verification: malformed signature")
	}
	var header struct {
		Alg string `json:"alg"`
		Typ string `json:"typ"`
		Kid string `json:"kid"`
	}
	if err := json.Unmarshal(headerBytes, &header); err != nil {
		return nil, fmt.Errorf("credential verification: invalid header")
	}
	if header.Alg != "EdDSA" || header.Typ != typ || strings.TrimSpace(header.Kid) == "" {
		return nil, fmt.Errorf("credential verification: unsupported proof header")
	}
	if !ed25519.Verify(pub, []byte(parts[0]+"."+parts[1]), signature) {
		return nil, errors.New("credential verification: signature invalid")
	}
	return payloadBytes, nil
}

func validateDocument(document Document) error {
	if len(document.Context) == 0 || document.ID == "" || document.Issuer == "" ||
		len(document.Type) == 0 || document.CredentialSubject.ID == "" ||
		document.CredentialSubject.TIN == "" || document.CredentialSubject.RegistrationReference == "" || document.CredentialSubject.EffectiveDate == "" {
		return errors.New("credential verification: incomplete credential")
	}
	if !slices.Contains(document.Type, "VerifiableCredential") {
		return errors.New("credential verification: missing VerifiableCredential type")
	}
	if _, err := time.Parse(time.RFC3339, document.ValidFrom); err != nil {
		return errors.New("credential verification: invalid validFrom")
	}
	if document.ValidUntil != "" {
		if _, err := time.Parse(time.RFC3339, document.ValidUntil); err != nil {
			return errors.New("credential verification: invalid validUntil")
		}
	}
	if _, err := time.Parse("2006-01-02", document.CredentialSubject.EffectiveDate); err != nil {
		return errors.New("credential verification: invalid effective date")
	}
	return nil
}

// SignedRecord is one persisted signed credential row.
type SignedRecord struct {
	Serial                string    `json:"serial"`
	Reference             string    `json:"reference"`
	IssuanceKey           string    `json:"issuance_key"`
	Taxpayer              string    `json:"taxpayer"`
	TaxType               string    `json:"tax_type,omitempty"`
	Kind                  string    `json:"kind"`
	RegistrationReference string    `json:"registration_reference"`
	EffectiveDate         string    `json:"effective_date"`
	KeyID                 string    `json:"key_id"`
	Credential            string    `json:"credential"`
	IssuedAt              time.Time `json:"issued_at"`
}

// SignedIssueRequest asks to persist one signed credential. Reference is
// derived from the serial; replaying the same issuance key returns the existing
// record.
type SignedIssueRequest struct {
	IssuanceKey           string
	Taxpayer              string
	TaxType               string
	Kind                  string
	RegistrationReference string
	EffectiveDate         string
	KeyID                 string
	Signed                SignedCredential
	IssuedAt              time.Time
}

const signedCredentialColumns = `reference, issuance_key, taxpayer, tax_type, kind,
	COALESCE(to_char(effective_date, 'YYYY-MM-DD'), ''),
	registration_reference, key_id, credential, issued_at, serial`

func scanSignedRecord(scanner rowScanner) (SignedRecord, error) {
	var r SignedRecord
	err := scanner.Scan(&r.Reference, &r.IssuanceKey, &r.Taxpayer, &r.TaxType, &r.Kind,
		&r.EffectiveDate, &r.RegistrationReference, &r.KeyID, &r.Credential, &r.IssuedAt, &r.Serial)
	return r, err
}

func signedReference(serial string) string {
	return "cred-" + serial
}

// IssueSigned stores one signed credential through db and returns the existing
// record on replay of the same issuance key.
func IssueSigned(ctx context.Context, db store.DBTX, req SignedIssueRequest, now time.Time) (SignedRecord, error) {
	if db == nil {
		return SignedRecord{}, fmt.Errorf("issue signed credential: database unavailable")
	}
	return issueAtomic(ctx, db, func(tx pgx.Tx) (SignedRecord, error) { return issueSignedTx(ctx, tx, req, now) })
}

func issueSignedTx(ctx context.Context, db pgx.Tx, req SignedIssueRequest, now time.Time) (SignedRecord, error) {
	req.IssuanceKey = strings.TrimSpace(req.IssuanceKey)
	req.Taxpayer = strings.TrimSpace(req.Taxpayer)
	req.Kind = strings.TrimSpace(req.Kind)
	if req.IssuanceKey == "" || req.Taxpayer == "" || req.Signed.Serial == "" ||
		req.Signed.Compact == "" || req.EffectiveDate == "" || req.RegistrationReference == "" {
		return SignedRecord{}, fmt.Errorf("issue signed credential: required field missing")
	}
	if req.KeyID == "" {
		return SignedRecord{}, fmt.Errorf("issue signed credential: key id missing")
	}
	reference := signedReference(req.Signed.Serial)
	c := Credential{Reference: reference, Taxpayer: req.Taxpayer, Status: statusPending}
	action, err := c.transition(StatusValid)
	if err != nil {
		return SignedRecord{}, err
	}
	var index *string
	if entry := req.Signed.Document.CredentialStatus; entry != nil {
		index = &entry.StatusListIndex
	}
	record, err := scanSignedRecord(db.QueryRow(ctx,
		`INSERT INTO issued_credential
		 (reference, taxpayer, tax_type, kind, serial, status, issued_at, created_at, updated_at,
		  issuance_key, registration_reference, effective_date, key_id, credential, status_index, valid_until)
		 VALUES ($1, $2, $3, $4, $5, 'valid', $6, $7, $7, $8, $9, $10::date, $11, $12, $13::text::bigint, NULLIF($14, '')::date)
		 ON CONFLICT DO NOTHING
		 RETURNING `+signedCredentialColumns,
		reference, req.Taxpayer, req.TaxType, req.Kind, req.Signed.Serial,
		req.IssuedAt.UTC(), now.UTC(), req.IssuanceKey, req.RegistrationReference,
		req.EffectiveDate, req.KeyID, req.Signed.Compact, index, req.Signed.Document.ValidUntil,
	))
	if err == nil {
		if err := c.record(ctx, db, action, StatusValid, now); err != nil {
			return SignedRecord{}, err
		}
		return record, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return SignedRecord{}, fmt.Errorf("insert signed credential: %w", err)
	}
	record, err = scanSignedRecord(db.QueryRow(ctx,
		`SELECT `+signedCredentialColumns+` FROM issued_credential WHERE issuance_key = $1
		 AND reference = $2 AND taxpayer = $3 AND status = 'valid' FOR SHARE`,
		req.IssuanceKey, reference, req.Taxpayer))
	if errors.Is(err, pgx.ErrNoRows) {
		return SignedRecord{}, errTransition
	}
	if err != nil {
		return SignedRecord{}, fmt.Errorf("reload signed credential: %w", err)
	}
	return record, nil
}

// ListSignedByTaxpayer returns signed credentials for taxpayer ordered by serial.
func ListSignedByTaxpayer(ctx context.Context, db store.DBTX, taxpayer string) ([]SignedRecord, error) {
	if db == nil {
		return nil, fmt.Errorf("list signed credentials: database unavailable")
	}
	rows, err := db.Query(ctx,
		`SELECT `+signedCredentialColumns+` FROM issued_credential
		 WHERE taxpayer = $1 AND credential <> '' ORDER BY serial`,
		strings.TrimSpace(taxpayer))
	if err != nil {
		return nil, fmt.Errorf("query signed credentials: %w", err)
	}
	defer rows.Close()
	out := make([]SignedRecord, 0)
	for rows.Next() {
		record, scanErr := scanSignedRecord(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("scan signed credential: %w", scanErr)
		}
		out = append(out, record)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate signed credentials: %w", err)
	}
	return out, nil
}

// SupersedeTx retires the current signed certificates and returns the claims
// to reissue in the same transaction. Reinstatement targets one account.
func SupersedeTx(ctx context.Context, tx pgx.Tx, taxpayer, registration, date string, now time.Time) ([]IssueInput, error) {
	items, err := lockCredentials(ctx, tx, `taxpayer=$1 AND kind IN ('registration','tax_type') AND credential<>''
 AND ($2='' OR (kind='tax_type' AND registration_reference=$2))`, taxpayer, registration)
	if err != nil {
		return nil, err
	}
	if _, err := revoke(ctx, tx, items, date, now); err != nil {
		return nil, err
	}
	refs := make([]string, len(items))
	for i, c := range items {
		refs[i] = c.Reference
	}
	rows, err := tx.Query(ctx, `SELECT c.kind,c.taxpayer,t.tin,c.tax_type,c.registration_reference,
 to_char(c.effective_date,'YYYY-MM-DD'),c.valid_until FROM issued_credential c
 JOIN taxpayer t ON t.reference=c.taxpayer WHERE c.reference=ANY($1) ORDER BY c.reference`, refs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var inputs []IssueInput
	for rows.Next() {
		in := IssueInput{Replacement: true}
		if err := rows.Scan(&in.Kind, &in.Taxpayer, &in.TIN, &in.TaxType, &in.RegistrationReference, &in.EffectiveDate, &in.ValidUntil); err != nil {
			return nil, err
		}
		inputs = append(inputs, in)
	}
	return inputs, rows.Err()
}
