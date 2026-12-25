package wiring

import (
	"errors"

	"github.com/mtjikuzu/civiclevy/internal/credential"
	"github.com/mtjikuzu/civiclevy/internal/filing"
)

// FilingReceiptSigner adapts the shared credential signer to Filing's receipt
// port so Filing never imports internal/credential directly.
func FilingReceiptSigner(signer *credential.Signer) filing.ReceiptSigner {
	return filingReceiptSigner{signer: signer}
}

type filingReceiptSigner struct {
	signer *credential.Signer
}

func (s filingReceiptSigner) SignReceipt(input filing.ReceiptSigningInput) (filing.SignedReceipt, error) {
	if s.signer == nil {
		return filing.SignedReceipt{}, errors.New("filing receipt signer unavailable")
	}
	signed, err := s.signer.SignReceipt(credential.ReceiptInput{
		FiledAt:     input.FiledAt,
		IssuanceKey: input.IssuanceKey,
		Kind:        filingReceiptKind(input.Kind),
		Taxpayer:    input.Taxpayer,
		ReturnType:  input.ReturnType,
		PeriodStart: input.PeriodStart,
		PeriodEnd:   input.PeriodEnd,
		Version:     input.Version,
		Digest:      input.Digest,
		FiledOn:     input.FiledOn,
	})
	if err != nil {
		return filing.SignedReceipt{}, err
	}
	return filing.SignedReceipt{Serial: signed.Serial, Credential: signed.Compact}, nil
}

// FilingReceiptDocumentRenderer adapts the shared credential signer to Filing's
// receipt document port so Filing renders through the existing document path
// without importing internal/credential.
func FilingReceiptDocumentRenderer(signer *credential.Signer) filing.ReceiptDocumentRenderer {
	return filingReceiptDocumentRenderer{signer: signer}
}

type filingReceiptDocumentRenderer struct {
	signer *credential.Signer
}

func (r filingReceiptDocumentRenderer) ReceiptPDF(input filing.ReceiptDocumentInput) ([]byte, error) {
	if r.signer == nil {
		return nil, errors.New("filing receipt document renderer unavailable")
	}
	return r.signer.FilingReceiptPDF(credential.FilingReceiptPDFInput{
		Reference:       input.Reference,
		Kind:            filingReceiptKind(input.Kind),
		Serial:          input.Serial,
		Credential:      input.Credential,
		VerificationURL: input.VerificationURL,
	})
}

func filingReceiptKind(kind string) string {
	if kind == filing.ReceiptKindFactOfFiling {
		return credential.KindFactOfFilingReceipt
	}
	return credential.KindFilingReceipt
}
