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
	kind := credential.KindFilingReceipt
	if input.Kind == filing.ReceiptKindFactOfFiling {
		kind = credential.KindFactOfFilingReceipt
	}
	signed, err := s.signer.SignReceipt(credential.ReceiptInput{
		FiledAt:     input.FiledAt,
		IssuanceKey: input.IssuanceKey,
		Kind:        kind,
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
