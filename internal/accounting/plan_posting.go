package accounting

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

// planPosting is one plan activation's single journal: capital moves from the
// covered receivables to the instalment liabilities and the scheduled
// interest is held as deferred until an instalment is paid.
type planPosting struct {
	poster      journalPoster
	tx          pgx.Tx
	eventID     string
	request     planRequest
	account     planAccount
	credits     []planCredit
	instalments []planLiability
	journal     postedJournal
	day         string
}

type planLiability struct {
	id        int64
	reference string
}

func (p *planPosting) references() []string {
	references := make([]string, len(p.instalments))
	for i, l := range p.instalments {
		references[i] = l.reference
	}
	return references
}

func (p *planPosting) post(ctx context.Context) error {
	at := p.poster.clock.Now()
	day, err := p.poster.pack.LocalDay(at)
	if err != nil {
		return err
	}
	p.day = day
	if err := p.openInstalments(ctx); err != nil {
		return err
	}
	capital, err := p.capitalEntry()
	if err != nil {
		return err
	}
	entries := []postingEntry{capital}
	interest, err := p.interestEntry()
	if err != nil {
		return err
	}
	if len(interest.Parts) > 0 {
		entries = append(entries, interest)
	}
	dates := make([]initialDueDate, len(p.instalments))
	for i, l := range p.instalments {
		due := p.request.Instalments[i].DueOn
		dates[i] = initialDueDate{liabilityID: l.id, dueOn: due, statutoryDueOn: due, cause: planActivated}
	}
	p.journal, err = p.poster.postJournal(ctx, p.tx, journalRequest{Actor: paymentcontract.Source, Correlation: p.eventID,
		Entries: entries, NewLiabilities: dates})
	return err
}

// An instalment covers its due day. Its plan reference and due day identify it.
func (p *planPosting) openInstalments(ctx context.Context) error {
	for _, item := range p.request.Instalments {
		var l planLiability
		err := p.tx.QueryRow(ctx, `INSERT INTO liability (account_id,origin,origin_reference,period_start,period_end,settlement)
			VALUES ($1,'plan',$2,$3::text::date,$3::text::date+1,'open') RETURNING id,liability_reference`,
			p.account.id, p.request.Reference, item.DueOn).Scan(&l.id, &l.reference)
		if err != nil {
			return err
		}
		p.instalments = append(p.instalments, l)
	}
	return nil
}

func (p *planPosting) entry(kind string, parts []postingPart) postingEntry {
	return postingEntry{MovementInstruction: MovementInstruction{Kind: kind, Source: paymentcontract.Source},
		BusinessReference: p.request.Reference, EffectiveOn: p.day, Parts: parts}
}

// Pair the covered slices with the instalments in order, splitting either
// side where its amount runs out first.
func (p *planPosting) capitalEntry() (postingEntry, error) {
	var parts []postingPart
	next := 0
	left := p.request.Instalments[0].Capital
	for _, credit := range p.credits {
		remaining := credit.minor
		for remaining > 0 {
			take := min(remaining, left)
			amount, err := packMoney(p.poster.pack, take)
			if err != nil {
				return postingEntry{}, err
			}
			parts = append(parts, postingPart{Amount: amount, TaxType: p.account.taxType,
				Component: credit.component, DebitComponent: planCapitalComponent,
				Debit:  postingTarget{AccountID: p.account.id, LiabilityID: p.instalments[next].id},
				Credit: postingTarget{AccountID: p.account.id, LiabilityID: credit.liabilityID}})
			remaining -= take
			left -= take
			if left == 0 && next+1 < len(p.instalments) {
				next++
				left = p.request.Instalments[next].Capital
			}
		}
	}
	return p.entry(planCapitalKind, parts), nil
}

// Scheduled interest is not revenue yet, so it is debited as plan interest
// against the deferred plan interest account, which no taxpayer owns.
func (p *planPosting) interestEntry() (postingEntry, error) {
	var parts []postingPart
	for i, item := range p.request.Instalments {
		if item.Interest == 0 {
			continue
		}
		amount, err := packMoney(p.poster.pack, item.Interest)
		if err != nil {
			return postingEntry{}, err
		}
		parts = append(parts, postingPart{Amount: amount, TaxType: p.account.taxType, Component: planInterestComponent,
			Debit: postingTarget{AccountID: p.account.id, LiabilityID: p.instalments[i].id}})
	}
	return p.entry(planInterestKind, parts), nil
}
