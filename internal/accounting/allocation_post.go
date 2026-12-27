package accounting

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting/allocation"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	allocationKind  = "allocation"
	creditAllocated = "credit_allocated" // Local liability history only.
)

type allocationPosting struct {
	poster            journalPoster
	tx                pgx.Tx
	journal           postedJournal
	day, effective    string
	grant             postingPart
	rules             []string
	liabilityID       int64
	businessReference string
}

// AllocationHandler spends only a new grant in its originating journal.
func AllocationHandler() MovementHandler {
	return MovementHandler{Kind: allocationKind, Handle: func(ctx context.Context, in MovementInstruction) error {
		if in.allocation == nil {
			return domain.ErrMalformedPayload
		}
		return in.allocation.post(ctx)
	}}
}

type creditGrant struct {
	part      postingPart
	effective string
}

func creditGrants(resolved *resolvedJournal) ([]creditGrant, error) {
	var order []int64
	grants := make(map[int64]creditGrant)
	for _, entry := range resolved.entries {
		for _, part := range entry.Parts {
			if part.Credit.CreditID == 0 {
				continue
			}
			if grant, ok := grants[part.Credit.CreditID]; ok {
				total, err := grant.part.Amount.Add(part.Amount)
				if err != nil {
					return nil, err
				}
				grant.part.Amount = total
				grants[part.Credit.CreditID] = grant
				continue
			}
			grants[part.Credit.CreditID] = creditGrant{part: part, effective: entry.EffectiveOn}
			order = append(order, part.Credit.CreditID)
		}
	}
	result := make([]creditGrant, len(order))
	for i, id := range order {
		result[i] = grants[id]
	}
	return result, nil
}

// The source entries have passed replay checks and taken the account lock.
// Append derived entries before hashing the journal. Keep EntryIDs aligned
// with the source instruction, including on a business-reference replay.
func (p journalPoster) allocateCredits(ctx context.Context, tx pgx.Tx, j postedJournal, resolved *resolvedJournal) error {
	grants, err := creditGrants(resolved)
	if err != nil {
		return err
	}
	for _, grant := range grants {
		post := allocationPosting{poster: p, tx: tx, journal: j, day: resolved.day, effective: grant.effective, grant: grant.part}
		err := p.service.DispatchMovement(ctx, MovementInstruction{Kind: allocationKind, Source: accountingSource, allocation: &post})
		if err != nil {
			return err
		}
		resolved.rules = append(resolved.rules, post.rules...)
	}
	return nil
}

// applyAdvances spends advance credits earmarked for the assessment's period
// against that liability, oldest credit first.
func (p journalPoster) applyAdvances(ctx context.Context, tx pgx.Tx, j postedJournal, resolved *resolvedJournal, a advanceApplication) error {
	credits, err := advanceCredits(ctx, tx, p.pack, a)
	if err != nil {
		return err
	}
	for _, credit := range credits {
		post := allocationPosting{
			poster: p, tx: tx, journal: j, day: resolved.day, effective: credit.effectiveOn,
			grant: postingPart{Amount: credit.available, TaxType: a.taxType,
				Credit: postingTarget{AccountID: a.accountID, CreditID: credit.id}},
			liabilityID: a.liabilityID,
		}
		err := p.service.DispatchMovement(ctx, MovementInstruction{Kind: allocationKind, Source: accountingSource, allocation: &post})
		if err != nil {
			return err
		}
		resolved.rules = append(resolved.rules, post.rules...)
	}
	return nil
}

func (a *allocationPosting) openTargetComponents(ctx context.Context) ([]allocation.Component, map[string]int64, error) {
	open, ids, err := a.openComponents(ctx)
	if err != nil || a.grant.TargetPeriod == nil {
		return open, ids, err
	}
	filtered := make([]allocation.Component, 0, len(open))
	for _, c := range open {
		if c.PeriodStart == a.grant.TargetPeriod.PeriodStart && c.PeriodEnd == a.grant.TargetPeriod.PeriodEnd {
			filtered = append(filtered, c)
		}
	}
	return filtered, ids, nil
}

func (a *allocationPosting) post(ctx context.Context) error {
	open, ids, err := a.openTargetComponents(ctx)
	if err != nil || len(open) == 0 {
		return err
	}
	result, err := a.allocate(open)
	if err != nil || len(result.Allocations) == 0 {
		return err
	}
	reference := a.businessReference
	if reference == "" {
		reference = fmt.Sprintf("allocation/CR-%d/%d", a.grant.Credit.CreditID, a.journal.ID)
	}
	entry := postingEntry{
		MovementInstruction: MovementInstruction{Kind: allocationKind, Source: accountingSource},
		BusinessReference:   reference, EffectiveOn: a.effective,
	}
	for _, item := range result.Allocations {
		entry.Parts = append(entry.Parts, postingPart{
			Amount: item.Amount, TaxType: a.grant.TaxType, Component: item.Component,
			Debit: a.grant.Credit, Credit: postingTarget{AccountID: a.grant.Credit.AccountID, LiabilityID: ids[item.LiabilityReference]},
		})
	}
	id, err := a.appendEntry(ctx, entry)
	if err != nil {
		return err
	}
	if err := a.recogniseInterest(ctx, entry); err != nil {
		return err
	}
	if err := a.record(ctx, id, entry.Parts); err != nil {
		return err
	}
	return settleCredit(ctx, a.tx, a.journal, id, entry.BusinessReference, creditAllocated)
}

func (a *allocationPosting) allocate(open []allocation.Component) (allocation.Result, error) {
	switch {
	case a.grant.Plan != "":
		return allocation.Allocate(open, a.grant.Amount, a.poster.planAllocationOrder())
	case a.grant.Earmark != nil:
		return allocation.AllocateEarmarked(open, a.grant.Amount, a.poster.allocationOrder(), *a.grant.Earmark)
	}
	return allocation.Allocate(open, a.grant.Amount, a.poster.allocationOrder())
}

func settleCredit(ctx context.Context, tx pgx.Tx, journal postedJournal, id int64, reference, action string) error {
	return settleCreditSide(ctx, tx, journal, id, reference, action, "")
}

// A side limits the recomputation to the liabilities that the entry credits or debits.
func settleCreditSide(ctx context.Context, tx pgx.Tx, journal postedJournal, id int64, reference, action, side string) error {
	changes, err := updateSettlementsOnSide(ctx, tx, id, side)
	if err != nil {
		return err
	}
	writer := audit.NewWriter(clock.NewFixedClock(journal.RecordedAt))
	for _, change := range changes {
		err := writer.WriteLocalHistory(ctx, tx, audit.HistoryRecord{
			Target: change.reference, TargetKind: liabilityTargetKind, TargetRevision: change.revision, PreviousRevision: change.revision - 1,
			PreviousState: change.previous, NextState: change.next, Action: action,
			Actor: accountingSource, Channel: audit.ChannelService, Outcome: audit.OutcomeSuccess,
			CorrelationReference: reference, BasisReference: journal.Reference,
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func (a *allocationPosting) appendEntry(ctx context.Context, entry postingEntry) (int64, error) {
	id, rules, err := a.poster.appendEntry(ctx, a.tx, a.journal.ID, a.day, entry)
	a.rules = rules
	return id, err
}

func (p journalPoster) allocationOrder() allocation.Policy {
	policy := p.pack.Accounting.Allocation
	order := allocation.Policy{ComponentOrder: policy.ComponentOrder}
	for _, tier := range policy.Tiers {
		order.Tiers = append(order.Tiers, allocation.Tier(tier))
	}
	return order
}
