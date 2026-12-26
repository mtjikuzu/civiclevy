package accounting

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	assessmentKind = "assessment"
	liabilityOpen  = "open"
)

// PostAssessment is the transaction callback for HandoffIntake.Apply. Only
// intake supplies the validated request. The journal belongs to that same tx.
func (s *Service) PostAssessment(ctx context.Context, tx pgx.Tx, r LiabilityHandoffRequested) (int64, error) {
	post := assessmentPosting{service: s, tx: tx, request: r}
	err := s.DispatchMovement(ctx, MovementInstruction{Kind: assessmentKind, Source: handoffSource, assessment: &post})
	return post.journalID, err
}

type assessmentPosting struct {
	service   *Service
	tx        pgx.Tx
	request   LiabilityHandoffRequested
	journalID int64
}

// AssessmentHandler posts Filing's nonnegative assessments as one journal.
func AssessmentHandler(pack *countrypack.Pack, c clock.Clock) MovementHandler {
	return MovementHandler{Kind: assessmentKind, Handle: func(ctx context.Context, in MovementInstruction) error {
		post := in.assessment
		if post == nil {
			return domain.ErrMalformedPayload
		}
		p := journalPoster{service: post.service, pack: pack, clock: c}
		j, err := p.postAssessment(ctx, post.tx, post.request)
		post.journalID = j.ID
		return err
	}}
}

func (p journalPoster) postAssessment(ctx context.Context, tx pgx.Tx, r LiabilityHandoffRequested) (postedJournal, error) {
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
	if l.settlement != settlement && settlement == liabilityOpen {
		return postedJournal{}, domain.NewConflict(domain.ReasonInvalidState, "/settlement", "A positive assessment requires an open liability.")
	}
	for i := range entries {
		entries[i].Parts[0].Debit = postingTarget{AccountID: account.ID, LiabilityID: l.id}
	}
	req := journalRequest{Actor: handoffSource, Correlation: r.HandoffReference, Entries: entries}
	if l.created {
		req.NewLiabilities = []initialDueDate{{l.id, r.DueDate, r.StatutoryDueDate, r.Cause}}
	}
	j, err := p.postJournal(ctx, tx, req)
	if err != nil {
		return postedJournal{}, err
	}
	if err := l.recordAssessment(ctx, tx, r, j, entries); err != nil {
		return postedJournal{}, err
	}
	if l.created {
		writer := audit.NewWriter(clock.NewFixedClock(j.RecordedAt))
		err = writer.WriteLocalHistory(ctx, tx, audit.HistoryRecord{
			Target: l.reference, TargetKind: "liability", TargetRevision: 1, NextState: settlement,
			Action: "liability_assessed", Actor: handoffSource, Channel: audit.ChannelService,
			CorrelationReference: r.HandoffReference, BasisReference: j.Reference, Outcome: audit.OutcomeSuccess,
		})
	}
	return j, err
}

// These facts also determine the business replay identity. Two deliveries of
// the same entry must agree on the evidence used to calculate late charges.
type assessmentFacts struct {
	StatutoryDueDate      string
	FiledOn, FirstFiledOn string
	FiledAt               time.Time
	Lateness              LiabilityHandoffLateness
}

// The initial settlement follows the amounts that generate receivable lines.
// Filing's nil flag is evidence for penalties, not a posting instruction.
func assessmentEntries(pack *countrypack.Pack, r LiabilityHandoffRequested) ([]postingEntry, string, error) {
	facts := &assessmentFacts{StatutoryDueDate: r.StatutoryDueDate, FiledOn: r.FiledOn, FirstFiledOn: r.FirstFiledOn,
		FiledAt: r.FiledAt.UTC(), Lateness: r.Lateness}
	entries := make([]postingEntry, len(r.Entries))
	settlement := "void"
	for i, e := range r.Entries {
		if e.Kind != "post" {
			return nil, "", ErrKindUnknown
		}
		amount, err := pack.Money(e.Amount)
		if err != nil {
			return nil, "", err
		}
		if amount.MinorUnits() > 0 {
			settlement = liabilityOpen
		}
		entries[i] = postingEntry{
			MovementInstruction: MovementInstruction{Kind: assessmentKind, Source: handoffSource},
			BusinessReference:   e.BusinessReference, EffectiveOn: r.DueDate, Reason: r.Cause, Assessment: facts,
			Parts: []postingPart{{Amount: amount, TaxType: r.TaxType, Component: "TAXLB"}},
		}
	}
	return entries, settlement, nil
}
