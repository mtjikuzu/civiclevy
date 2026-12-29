package accounting

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// ErrBusinessReferenceConflict refuses a movement that cannot replay its original journal.
var ErrBusinessReferenceConflict = errors.New("business_reference_conflict")

// Field names and order define the stored digest. Hash the instruction, before
// resolving dated chart rules. Delivery metadata and recording time can change
// on retry. Part order determines line order, including the debit/credit sides.
type entryContent struct {
	EffectiveOn     string
	ReversesEntryID *int64
	Reason          string
	RevenueCode     string `json:",omitempty"`
	Currency        string
	Scale           int
	Parts           []partContent
	Assessment      *assessmentFacts `json:",omitempty"`
}

type partContent struct {
	Minor                           int64
	TaxType, Component, BankAccount string
	AgencyCode                      string `json:",omitempty"`
	DebitComponent                  string `json:",omitempty"`
	Debit, Credit                   postingTarget
	FXLoss                          bool `json:",omitempty"`
}

func (p journalPoster) postingDigests(entries []postingEntry) ([]string, error) {
	zero, err := domain.NewMoney(p.pack.Currency, p.pack.FractionalDigits, 0)
	if err != nil {
		return nil, err
	}
	digests := make([]string, len(entries))
	for i, entry := range entries {
		content := entryContent{
			EffectiveOn: entry.EffectiveOn, ReversesEntryID: entry.ReversesEntryID, Reason: entry.Reason,
			RevenueCode: entry.RevenueCode, Currency: p.pack.Currency, Scale: p.pack.FractionalDigits,
			Assessment: entry.Assessment,
		}
		for _, part := range entry.Parts {
			sign, err := part.Amount.Compare(zero)
			if err != nil {
				return nil, ErrCurrencyNotLedgerCurrency
			}
			if sign < 0 {
				return nil, errors.New("negative posting amount")
			}
			content.Parts = append(content.Parts, partContent{
				Minor: part.Amount.MinorUnits(), TaxType: part.TaxType, Component: part.Component,
				AgencyCode: part.AgencyCode, DebitComponent: part.DebitComponent,
				BankAccount: part.BankAccount, Debit: part.Debit, Credit: part.Credit, FXLoss: part.FXLoss,
			})
		}
		data, err := json.Marshal(content)
		if err != nil {
			return nil, err
		}
		digests[i] = fmt.Sprintf("%x", sha256.Sum256(data))
	}
	return digests, nil
}
