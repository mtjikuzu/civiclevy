package filing

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Receipt kinds stored in filing_receipt.
const (
	ReceiptKindElectronic   = "electronic"
	ReceiptKindFactOfFiling = "fact_of_filing"

	receiptIssuanceKeyPrefix = "filing_receipt"
	receiptCredentialPrefix  = "cred-"
)

// ReceiptSigningInput is the signed receipt subject Filing asks the shared
// signer to seal. The signer owns the credential types, serial prefix and key.
type ReceiptSigningInput struct {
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

// SignedReceipt is one signed filing receipt returned by the shared signer.
type SignedReceipt struct {
	Serial     string
	Credential string
}

// ReceiptSigner is Filing's port to the shared credential signer. Wiring
// adapts internal/credential to it so Filing never imports another module.
type ReceiptSigner interface {
	SignReceipt(ReceiptSigningInput) (SignedReceipt, error)
}

// ReturnReceiptView is the served shape of one signed filing receipt.
type ReturnReceiptView struct {
	Reference           string     `json:"reference"`
	Return              string     `json:"return"`
	Version             int        `json:"version"`
	Kind                string     `json:"kind"`
	Serial              string     `json:"serial"`
	Digest              string     `json:"digest"`
	FiledAt             time.Time  `json:"filed_at"`
	FiledOn             string     `json:"filed_on"`
	IssuedAt            time.Time  `json:"issued_at"`
	CredentialReference string     `json:"credential_reference"`
	Credential          string     `json:"credential"`
	PrintCount          int        `json:"print_count"`
	RevokedAt           *time.Time `json:"revoked_at,omitempty"`
}

// ReceiptDocumentInput is the stored receipt row handed to the document
// renderer. The document is built only from these facts.
type ReceiptDocumentInput struct {
	Reference       string
	Kind            string
	Serial          string
	Credential      string
	VerificationURL string
}

// ReceiptDocumentRenderer renders one stored filing receipt as a PDF through
// the existing document path. Wiring adapts internal/credential to it.
type ReceiptDocumentRenderer interface {
	ReceiptPDF(ReceiptDocumentInput) ([]byte, error)
}

// GetReceipt returns the receipt issued for one accepted version. The owner
// and in-scope staff may read it; another principal receives 404.
func (s *ReturnService) GetReceipt(ctx context.Context, actor auth.Principal,
	ref string, version int,
) (ReturnReceiptView, error) {
	if err := s.authorizeReceiptRead(ctx, actor, ref); err != nil {
		return ReturnReceiptView{}, err
	}
	return loadReturnReceipt(ctx, s.store, ref, version)
}

// GetReceiptDocument renders the stored receipt as a PDF document. Access and
// view-state checks match GetReceipt; nothing comes from current return,
// obligation or registration data.
func (s *ReturnService) GetReceiptDocument(ctx context.Context, actor auth.Principal,
	ref string, version int,
) ([]byte, error) {
	if err := s.authorizeReceiptRead(ctx, actor, ref); err != nil {
		return nil, err
	}
	if s.receiptDocumentRenderer == nil {
		return nil, errors.New("filing receipt document renderer unavailable")
	}
	input, err := loadStoredReceiptDocument(ctx, s.store, ref, version)
	if err != nil {
		return nil, err
	}
	input.VerificationURL = s.receiptVerificationURL(input.Reference)
	pdf, err := s.receiptDocumentRenderer.ReceiptPDF(input)
	if err != nil {
		return nil, fmt.Errorf("render receipt document %s/v%d: %w", ref, version, err)
	}
	return pdf, nil
}

func (s *ReturnService) authorizeReceiptRead(ctx context.Context, actor auth.Principal,
	ref string,
) error {
	if err := s.requireAvailable(); err != nil {
		return err
	}
	record, err := loadReturnAccessRecord(ctx, s.store, ref)
	if err != nil {
		return err
	}
	if err := s.access(s.store).authorizeReturnRead(ctx, actor, record); err != nil {
		return err
	}
	if record.viewState == ViewBootstrapping {
		return registrationViewNotReady()
	}
	return nil
}

func (s *ReturnService) receiptVerificationURL(reference string) string {
	path := strings.Replace(ReceiptVerificationPath, "{reference}", url.PathEscape(reference), 1)
	return s.pack.Credential.PublicOrigin() + path
}

func loadStoredReceiptDocument(ctx context.Context, q ViewQueryer, ref string,
	version int,
) (ReceiptDocumentInput, error) {
	var input ReceiptDocumentInput
	err := q.QueryRow(ctx,
		`SELECT reference, kind, serial, credential
		 FROM filing_receipt
		 WHERE "return" = $1 AND version_no = $2`, ref, version).
		Scan(&input.Reference, &input.Kind, &input.Serial, &input.Credential)
	if errors.Is(err, pgx.ErrNoRows) {
		return ReceiptDocumentInput{}, domain.ErrNotFound
	}
	if err != nil {
		return ReceiptDocumentInput{}, fmt.Errorf("load stored receipt %s/v%d: %w", ref, version, err)
	}
	return input, nil
}

func loadReturnReceipt(ctx context.Context, q returnVersionQueryer, ref string,
	version int,
) (ReturnReceiptView, error) {
	var view ReturnReceiptView
	var revoked *time.Time
	err := q.QueryRow(ctx,
		`SELECT rc.reference, rc."return", rc.version_no, rc.kind, rc.serial, rc.digest,
		        v.filed_at, v.filed_on, rc.issued_at, rc.credential_reference,
		        rc.credential, rc.print_count, rc.revoked_at
		 FROM filing_receipt rc
		 JOIN return_version v
		   ON v."return" = rc."return" AND v.version_no = rc.version_no
		 WHERE rc."return" = $1 AND rc.version_no = $2`, ref, version).
		Scan(&view.Reference, &view.Return, &view.Version, &view.Kind, &view.Serial,
			&view.Digest, &view.FiledAt, &view.FiledOn, &view.IssuedAt,
			&view.CredentialReference, &view.Credential, &view.PrintCount, &revoked)
	if errors.Is(err, pgx.ErrNoRows) {
		return ReturnReceiptView{}, domain.ErrNotFound
	}
	if err != nil {
		return ReturnReceiptView{}, fmt.Errorf("load receipt %s/v%d: %w", ref, version, err)
	}
	view.FiledAt = view.FiledAt.UTC()
	view.IssuedAt = view.IssuedAt.UTC()
	if revoked != nil {
		utc := revoked.UTC()
		view.RevokedAt = &utc
	}
	return view, nil
}

func (s *ReturnService) issueReceipt(ctx context.Context, tx pgx.Tx,
	record returnSubmissionRecord, versionNo int, digest string,
	now time.Time, day string,
) (ReturnReceiptView, error) {
	if s.receiptSigner == nil {
		return ReturnReceiptView{}, errors.New("filing receipt signer unavailable")
	}
	signed, err := s.receiptSigner.SignReceipt(ReceiptSigningInput{
		FiledAt: now.UTC(),
		IssuanceKey: fmt.Sprintf("%s:%s:%d", receiptIssuanceKeyPrefix,
			record.taxReturn.Reference, versionNo),
		Kind:        ReceiptKindElectronic,
		Taxpayer:    record.taxpayerReference,
		ReturnType:  record.taxReturn.ReturnType,
		PeriodStart: record.obligation.PeriodStart,
		PeriodEnd:   record.obligation.PeriodEnd,
		Version:     versionNo,
		Digest:      digest,
		FiledOn:     day,
	})
	if err != nil {
		return ReturnReceiptView{}, fmt.Errorf("sign receipt for %s/v%d: %w",
			record.taxReturn.Reference, versionNo, err)
	}
	if signed.Serial == "" || signed.Credential == "" {
		return ReturnReceiptView{}, fmt.Errorf("sign receipt for %s/v%d: empty signature",
			record.taxReturn.Reference, versionNo)
	}
	credentialReference := receiptCredentialPrefix + signed.Serial
	var reference string
	var issuedAt time.Time
	var printCount int
	var revoked *time.Time
	err = tx.QueryRow(ctx,
		`INSERT INTO filing_receipt
		 ("return", version_no, kind, serial, digest, issued_at, credential_reference, credential)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		 RETURNING reference, issued_at, print_count, revoked_at`,
		record.taxReturn.Reference, versionNo, ReceiptKindElectronic,
		signed.Serial, digest, now.UTC(), credentialReference, signed.Credential).
		Scan(&reference, &issuedAt, &printCount, &revoked)
	if err != nil {
		return ReturnReceiptView{}, fmt.Errorf("insert receipt for %s/v%d: %w",
			record.taxReturn.Reference, versionNo, err)
	}
	view := ReturnReceiptView{
		Reference: reference, Return: record.taxReturn.Reference, Version: versionNo,
		Kind: ReceiptKindElectronic, Serial: signed.Serial, Digest: digest,
		FiledAt: now.UTC(), FiledOn: day, IssuedAt: issuedAt.UTC(),
		CredentialReference: credentialReference, Credential: signed.Credential,
		PrintCount: printCount,
	}
	if revoked != nil {
		utc := revoked.UTC()
		view.RevokedAt = &utc
	}
	return view, nil
}
