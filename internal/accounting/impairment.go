package accounting

import (
	"context"
	"errors"
	"math/big"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	impairmentKind         = "impairment"
	impairmentReversalKind = "impairment_reversal"
)

// agedArrears is one period's positive collectable balance and how many days
// past its oldest due date it is at the month-end day.
type agedArrears struct {
	AgeDays int
	Minor   int64
}

type impairmentPosting struct {
	poster      journalPoster
	tx          pgx.Tx
	entry       postingEntry
	correlation string
}

// ImpairmentHandlers post the month-end allowance change on the general ledger.
func ImpairmentHandlers() []MovementHandler {
	handle := func(ctx context.Context, in MovementInstruction) error {
		if in.impairment == nil {
			return domain.ErrMalformedPayload
		}
		return in.impairment.post(ctx)
	}
	return []MovementHandler{
		{Kind: impairmentKind, Handle: handle},
		{Kind: impairmentReversalKind, Handle: handle},
	}
}

func (p *impairmentPosting) post(ctx context.Context) error {
	if p.tx == nil {
		return domain.ErrMalformedPayload
	}
	_, err := p.poster.postJournal(ctx, p.tx, journalRequest{
		Actor: accountingSource, Correlation: p.correlation, Entries: []postingEntry{p.entry},
	})
	return err
}

func impairmentService(pack *countrypack.Pack) (*Service, error) {
	hasRule := func(kind string) bool {
		for _, rule := range pack.Accounting.PostingRules {
			if rule.Kind == kind {
				return true
			}
		}
		return false
	}
	return NewService(hasRule, ImpairmentHandlers()...)
}

func impairmentBandIndex(bands []countrypack.ImpairmentBand, ageDays int) (int, error) {
	if len(bands) == 0 {
		return 0, countrypack.ErrMissingPolicy
	}
	index := 0
	for i, band := range bands {
		if ageDays >= band.FromDays {
			index = i
		}
	}
	return index, nil
}

func impairmentAgeDays(asOf, dated string) (int, error) {
	if dated == "" {
		return 0, nil
	}
	end, err := time.Parse(time.DateOnly, asOf)
	if err != nil {
		return 0, err
	}
	start, err := time.Parse(time.DateOnly, dated)
	if err != nil {
		return 0, err
	}
	if !start.Before(end) {
		return 0, nil
	}
	return int(end.Sub(start) / (24 * time.Hour)), nil
}

// impairmentAllowanceMinor applies each band's exact rate and rounds the
// total once by the pack's rounding policy.
func impairmentAllowanceMinor(pack *countrypack.Pack, bandMinor []int64) (int64, error) {
	bands := pack.Accounting.Impairment.AgeBands
	if len(bands) == 0 || len(bands) != len(bandMinor) {
		return 0, countrypack.ErrMissingPolicy
	}
	total := new(big.Rat)
	for i, minor := range bandMinor {
		if minor < 0 {
			return 0, errors.New("negative arrears")
		}
		if minor == 0 {
			continue
		}
		rate, ok := new(big.Rat).SetString(bands[i].Rate.String())
		if !ok {
			return 0, countrypack.ErrMissingPolicy
		}
		total.Add(total, new(big.Rat).Mul(rate, new(big.Rat).SetInt64(minor)))
	}
	zero, err := domain.NewMoney(pack.Currency, pack.FractionalDigits, 0)
	if err != nil {
		return 0, err
	}
	rounded, err := zero.RoundMinorUnits(total, pack.Rounding)
	if err != nil {
		return 0, err
	}
	return rounded.MinorUnits(), nil
}
