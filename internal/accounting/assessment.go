package accounting

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	assessmentKind         = "assessment"
	assessmentReversalKind = "assessment_reversal"
	liabilityVoid          = "void"
	liabilityOpen          = "open"
	liabilityPartSettled   = "part_settled"
	liabilitySettled       = "settled"
)

var (
	errReversalAlreadyApplied  = errors.New("reversal_already_applied")
	errReversalTargetNotPosted = errors.New("reversal_target_not_posted")
)

func (p postingPart) assessmentMinor() int64 {
	if p.CreditAssessment {
		return -p.Amount.MinorUnits()
	}
	return p.Amount.MinorUnits()
}

// PostAssessment is the transaction callback for HandoffIntake.Apply. Only
// intake supplies the validated request. The journal belongs to that same tx.
func (s *Service) PostAssessment(ctx context.Context, tx pgx.Tx, r LiabilityHandoffRequested) (int64, error) {
	return s.postHandoff(ctx, tx, r, "")
}

func (s *Service) postHandoff(ctx context.Context, tx pgx.Tx, r LiabilityHandoffRequested, importedReference string) (int64, error) {
	post := assessmentPosting{service: s, tx: tx, request: r, importedReference: importedReference}
	if len(r.Entries) == 0 {
		return 0, domain.ErrMalformedPayload
	}
	err := s.DispatchMovement(ctx, MovementInstruction{Kind: r.Entries[0].movementKind(), Source: handoffSource, assessment: &post})
	return post.journalID, err
}

type assessmentPosting struct {
	service           *Service
	tx                pgx.Tx
	request           LiabilityHandoffRequested
	importedReference string
	journalID         int64
}

func (e LiabilityHandoffEntry) movementKind() string {
	switch e.Kind {
	case "post":
		return assessmentKind
	case "reverse":
		return assessmentReversalKind
	default:
		return ""
	}
}

// AssessmentHandler posts Filing's assessments as one journal.
func AssessmentHandler(pack *countrypack.Pack, c clock.Clock) MovementHandler {
	return MovementHandler{Kind: assessmentKind, Handle: func(ctx context.Context, in MovementInstruction) error {
		post := in.assessment
		if post == nil {
			return domain.ErrMalformedPayload
		}
		p := journalPoster{service: post.service, pack: pack, clock: c}
		j, err := p.postAssessment(ctx, post.tx, post.request, post.importedReference)
		post.journalID = j.ID
		return err
	}}
}

// AssessmentHandlers registers the same journal writer for both kinds so a
// handoff can start with either a post or a reversal.
func AssessmentHandlers(pack *countrypack.Pack, c clock.Clock) []MovementHandler {
	post := AssessmentHandler(pack, c)
	return []MovementHandler{post, {Kind: assessmentReversalKind, Handle: post.Handle}}
}

func (p journalPoster) postAssessment(ctx context.Context, tx pgx.Tx, r LiabilityHandoffRequested,
	importedReference string,
) (postedJournal, error) {
	entries, settlement, err := assessmentEntries(p.pack, r)
	if err != nil {
		return postedJournal{}, err
	}
	key := AccountKey{Registration: r.RegistrationReference, TaxType: r.TaxType, Currency: p.pack.Currency}
	account, err := FindOrOpenAccount(ctx, tx, p.pack, key, r.TaxpayerReference)
	if err != nil {
		return postedJournal{}, err
	}
	l, err := findOrCreateLiability(ctx, tx, account.ID, r, settlement)
	if err != nil {
		return postedJournal{}, err
	}
	if err := l.targetAssessments(ctx, tx, account.ID, r, entries); err != nil {
		return postedJournal{}, err
	}
	hasReversal := false
	for _, e := range r.Entries {
		if e.Kind == "reverse" {
			hasReversal = true
			break
		}
	}
	req := journalRequest{Actor: handoffSource, Correlation: r.HandoffReference, Entries: entries,
		AssessmentLiability: &l, AllocateCredits: true, ReleaseAllocations: hasReversal,
		AdvanceApplication: &advanceApplication{accountID: account.ID, liabilityID: l.id,
			taxType: r.TaxType, periodStart: r.PeriodStart, periodEnd: r.PeriodEnd},
		JournalReference: importedReference, Silent: importedReference != ""}
	if l.created {
		req.NewLiabilities = []initialDueDate{{l.id, r.DueDate, r.StatutoryDueDate, r.Cause}}
	} else if settlement == liabilityOpen && !hasReversal {
		req.RequireOpenLiability = l.id
	}
	j, err := p.postJournal(ctx, tx, req)
	if err != nil {
		return postedJournal{}, assessmentPostingError(err)
	}
	if err := l.recordAssessment(ctx, tx, r, j, entries); err != nil {
		return postedJournal{}, err
	}
	if err := p.postLateFilingPenalty(ctx, tx, l, r); err != nil {
		return postedJournal{}, err
	}
	return j, nil
}

// Only the completed journal determines settlement. Allocation states are
// managed separately from these assessment transitions.
func (l assessedLiability) transition(assessed, open int64) (next, action string) {
	switch {
	case assessed <= 0 && open <= 0:
		if l.settlement == liabilityVoid {
			return l.settlement, ""
		}
		return liabilityVoid, "liability_voided"
	case assessed > 0 && open <= 0:
		if l.settlement == liabilitySettled {
			return l.settlement, ""
		}
		return liabilitySettled, "liability_settled"
	case assessed > open:
		if l.settlement == liabilityPartSettled {
			return l.settlement, ""
		}
		return liabilityPartSettled, "liability_part_settled"
	default:
		if l.settlement == liabilityOpen {
			return l.settlement, ""
		}
		return liabilityOpen, "liability_reopened"
	}
}

func (l assessedLiability) settle(ctx context.Context, tx pgx.Tx, correlation string, j postedJournal) error {
	previous, action := "", "liability_assessed"
	if !l.created {
		assessed, open, err := l.readSettlement(ctx, tx)
		if err != nil {
			return err
		}
		previous = l.settlement
		l.settlement, action = l.transition(assessed, open)
		if action == "" {
			return nil
		}
		if err := l.updateSettlement(ctx, tx, previous); err != nil {
			return err
		}
		l.revision++
	}
	writer := audit.NewWriter(clock.NewFixedClock(j.RecordedAt))
	return writer.WriteLocalHistory(ctx, tx, audit.HistoryRecord{
		Target: l.reference, TargetKind: liabilityTargetKind, TargetRevision: l.revision, PreviousRevision: l.revision - 1,
		PreviousState: previous, NextState: l.settlement,
		Action: action, Actor: handoffSource, Channel: audit.ChannelService,
		CorrelationReference: correlation, BasisReference: j.Reference, Outcome: audit.OutcomeSuccess,
	})
}

func (l assessedLiability) targetAssessments(ctx context.Context, tx pgx.Tx, accountID int64, r LiabilityHandoffRequested, entries []postingEntry) error {
	for i, entry := range entries {
		part := &entries[i].Parts[0]
		if entry.Kind == assessmentReversalKind {
			if err := l.reverseAssessment(ctx, tx, accountID, r.Entries[i].Reverses, &entries[i]); err != nil {
				return err
			}
			continue
		}
		if !part.CreditAssessment {
			part.Debit = postingTarget{AccountID: accountID, LiabilityID: l.id}
			continue
		}
		id, err := l.assessmentCredit(ctx, tx, accountID, r, entry.BusinessReference)
		if err != nil {
			return err
		}
		part.Credit = postingTarget{AccountID: accountID, CreditID: id}
	}
	return nil
}

// These facts also determine the business replay identity. Two deliveries of
// the same entry must agree on late charge evidence and refund verification.
type assessmentFacts struct {
	StatutoryDueDate      string
	FiledOn, FirstFiledOn string
	FiledAt               time.Time
	Lateness              LiabilityHandoffLateness
	RefundVerifyHold      bool `json:",omitempty"`
}

// The initial settlement follows the amounts that generate receivable lines.
// Filing's nil flag is evidence for penalties, not a posting instruction.
func assessmentEntries(pack *countrypack.Pack, r LiabilityHandoffRequested) ([]postingEntry, string, error) {
	facts := &assessmentFacts{StatutoryDueDate: r.StatutoryDueDate, FiledOn: r.FiledOn, FirstFiledOn: r.FirstFiledOn,
		FiledAt: r.FiledAt.UTC(), Lateness: r.Lateness, RefundVerifyHold: r.RefundVerifyHold}
	entries := make([]postingEntry, len(r.Entries))
	settlement := liabilityVoid
	for i, e := range r.Entries {
		magnitude, negative := strings.CutPrefix(e.Amount, "-")
		amount, err := pack.Money(magnitude)
		if err != nil {
			return nil, "", err
		}
		kind := e.movementKind()
		if kind == assessmentKind && !negative && amount.MinorUnits() > 0 {
			settlement = liabilityOpen
		}
		entries[i] = postingEntry{
			MovementInstruction: MovementInstruction{Kind: kind, Source: handoffSource},
			BusinessReference:   e.BusinessReference, EffectiveOn: r.DueDate, Reason: r.Cause, Assessment: facts,
			Parts: []postingPart{{Amount: amount, TaxType: r.TaxType, Component: "TAXLB", CreditAssessment: negative && amount.MinorUnits() > 0}},
		}
	}
	return entries, settlement, nil
}
