package registration

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type secondaryCommand struct {
	actor                               auth.Principal
	requestID, tin, reference, decision string
	proposal                            secondaryProposal
	revision                            int
}

func (s *Service) changeSecondary(ctx context.Context, cmd secondaryCommand) (secondaryChangeRecord, error) {
	var out secondaryChangeRecord
	var denied error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		out, err = s.changeSecondaryTx(ctx, tx, cmd)
		if err != nil {
			return s.handleExecuteRefusal(ctx, tx, cmd.actor, cmd.requestID, secondaryPurpose, err, &denied)
		}
		return nil
	})
	if err != nil {
		return secondaryChangeRecord{}, err
	}
	return out, denied
}

func (s *Service) changeSecondaryTx(ctx context.Context, tx pgx.Tx, cmd secondaryCommand) (secondaryChangeRecord, error) {
	var c secondaryChangeRecord
	actor := cmd.actor
	role := auth.RoleMaker
	if cmd.reference != "" {
		role = auth.RoleChecker
	}
	if actor.ID == "" || !actor.HasRole(role) || !s.validStaffOffice(actor) {
		return c, refuse(secondaryPurpose, "", domain.ErrForbidden)
	}
	party, taxpayer, found, err := queryPartyByTIN(ctx, tx, s.pack.TINRule().SearchTIN(cmd.tin), true)
	if err != nil {
		return c, err
	}
	if !found || !s.assignmentMatches(actor, party.Office, party.segment) {
		return c, refuse(secondaryPurpose, "", domain.ErrNotFound)
	}
	if taxpayer.Status != TaxpayerStatusActive {
		return c, refuse(party.Reference, party.Office, domain.NewConflict(domain.ReasonTaxpayerNotActive, "/taxpayer", "taxpayer is not active"))
	}
	event := historyInput{actor: actor.ID, office: party.Office, purpose: secondaryPurpose, channel: channelForActor(actor), requestID: cmd.requestID}
	if cmd.reference == "" {
		return s.proposeSecondary(ctx, tx, taxpayer, cmd.proposal, event)
	}
	return s.reviewSecondary(ctx, tx, cmd, party, taxpayer, event)
}

func (s *Service) proposeSecondary(ctx context.Context, tx pgx.Tx, t TaxpayerSummary, p secondaryProposal, event historyInput) (secondaryChangeRecord, error) {
	var c secondaryChangeRecord
	if err := p.validate(s.pack); err != nil {
		return c, refuse(t.Party, event.office, err)
	}
	ok, err := canChangeSecondary(ctx, tx, t.Reference, p)
	if err != nil {
		return c, err
	}
	if !ok {
		return c, refuse(t.Party, event.office, domain.NewConflict(domain.ReasonSecondaryIdentifierConflict, pointerSecondaryIdentifier, "secondary identifier cannot be changed in its current state"))
	}
	c = secondaryChangeRecord{secondaryProposal: p, Reference: "idchange-" + strings.ToLower(rand.Text()), Revision: 1, Decision: secondaryPending, Maker: event.actor, PackVersion: s.pack.Edition}
	if err := insertSecondaryChange(ctx, tx, t.Reference, c); err != nil {
		return c, err
	}
	event.target, event.revision, event.reason = c.Reference, c.Revision, c.Reason
	event.action, event.next = "identifier_proposed", c.Decision
	return c, s.writeHistory(ctx, tx, event)
}

func (s *Service) reviewSecondary(ctx context.Context, tx pgx.Tx, cmd secondaryCommand, party partyRecord, t TaxpayerSummary, event historyInput) (secondaryChangeRecord, error) {
	c, err := pendingSecondaryChange(ctx, tx, t.Reference, cmd.reference)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, refuse(t.Party, event.office, domain.ErrNotFound)
	}
	if err != nil {
		return c, err
	}
	contributors, err := loadContributors(ctx, tx, party.Application)
	if err != nil {
		return c, err
	}
	if err := auth.CheckSeparation(cmd.actor.ID, append(contributors, c.Maker)); err != nil {
		return c, refuse(t.Party, event.office, err)
	}
	if c.Revision != cmd.revision {
		return c, refuse(t.Party, event.office, ErrStaleRevision)
	}
	event.reason = c.Reason
	if cmd.decision == secondaryApproved {
		if err := s.applySecondary(ctx, tx, t, c, event); err != nil {
			return c, err
		}
	}
	c.Decision = cmd.decision
	if err := decideSecondaryChange(ctx, tx, c, cmd.actor.ID); err != nil {
		return c, err
	}
	c.Revision++
	event.target, event.revision = c.Reference, c.Revision
	event.action, event.previous, event.next = "identifier_"+c.Decision, secondaryPending, c.Decision
	return c, s.writeHistory(ctx, tx, event)
}

func (s *Service) applySecondary(ctx context.Context, tx pgx.Tx, t TaxpayerSummary, c secondaryChangeRecord, event historyInput) error {
	if c.PackVersion != s.pack.Edition || c.validate(s.pack) != nil {
		return refuse(t.Party, event.office, domain.NewConflict(domain.ReasonSecondaryIdentifierConflict, pointerSecondaryIdentifier, "secondary identifier proposal is no longer valid"))
	}

	err := s.persistSecondary(ctx, tx, t.Reference, c.secondaryKey, c.State, event)
	if err == nil && c.Kind == EnquiryRecipientCustoms {
		return s.publishCustomsParty(ctx, tx, t.Reference)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return refuse(t.Party, event.office, domain.NewConflict(domain.ReasonSecondaryIdentifierConflict, pointerSecondaryIdentifier, "secondary identifier changed concurrently"))
	}
	return err
}

func (s *Service) persistSecondary(ctx context.Context, tx pgx.Tx, taxpayer string, key secondaryKey, state string, event historyInput) error {
	e := secondaryEntry{secondaryKey: key, Reference: "identifier-" + strings.ToLower(rand.Text()), State: state, CreatedAt: s.clock.Now().UTC(), PackVersion: s.pack.Edition}
	if err := saveSecondary(ctx, tx, taxpayer, &e); err != nil {
		return err
	}
	event.target, event.revision, event.next = e.Reference, e.Revision, state
	event.previous = secondaryTransitions[state]
	event.action, event.changed = "identifier_"+state, []string{fieldState}
	event.metadata = map[string]any{"kind": key.Kind, "pack_version": e.PackVersion}
	return s.writeHistory(ctx, tx, event)
}

func (s *Service) issueAccountReference(ctx context.Context, tx pgx.Tx, in typeActivationCommitInput) error {
	for kind, rule := range s.pack.SecondaryIdentifiers {
		if rule.ActivationType != in.reg.Type {
			continue
		}
		serial, err := nextSecondarySerial(ctx, tx, in.reg.Taxpayer, kind)
		if err != nil || serial == 0 {
			return err
		}
		key := secondaryKey{Kind: kind, Value: fmt.Sprintf("%0*d", rule.Format.Segments[0].Length, serial)}
		if !rule.Format.Matches(key.Value) {
			return domain.NewConflict(domain.ReasonAccountSequenceExhausted, pointerSecondaryIdentifier, "account reference sequence exhausted")
		}
		event := historyInput{actor: in.actor, office: in.office, channel: in.channel, requestID: in.requestID, purpose: secondaryPurpose, reason: in.event.Action}
		return s.persistSecondary(ctx, tx, in.reg.Taxpayer, key, secondaryActive, event)
	}
	return nil
}

type secondaryResult struct {
	Party       string                  `json:"party"`
	TIN         string                  `json:"tin"`
	DisplayTIN  string                  `json:"display_tin"`
	Pending     []secondaryChangeRecord `json:"pending,omitempty"`
	Identifiers []secondaryEntry        `json:"identifiers,omitempty"`
}

func (s *Service) readSecondary(ctx context.Context, actor auth.Principal, requestID, tin string, key *secondaryKey) (secondaryResult, error) {
	var result secondaryResult
	var denied error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		input := auditReadInput{office: refusalOffice(actor), requestID: requestID, purpose: audit.PurposeReadDetail, targetKind: secondaryPurpose}
		var err error
		result, err = s.secondaryDetails(ctx, tx, actor, tin, key)
		if err != nil {
			if !errors.Is(err, domain.ErrForbidden) && !errors.Is(err, domain.ErrNotFound) && refusalReason(err) != refusalReasonValidationFailed {
				return err
			}
			denied = err
			input.reason = refusalReason(err)
			return s.recordReadDenied(ctx, tx, actor, input)
		}
		input.target, input.reason = result.Party, secondaryPurpose
		return s.recordRead(ctx, tx, actor, input)
	})
	if err != nil {
		return secondaryResult{}, err
	}
	return result, denied
}

func (s *Service) secondaryDetails(ctx context.Context, tx pgx.Tx, actor auth.Principal, tin string, key *secondaryKey) (secondaryResult, error) {
	var out secondaryResult
	if actor.ID == "" || !actor.HasAnyRole(auth.RoleMaker, auth.RoleChecker, auth.RoleAuditor) || !s.validStaffOffice(actor) {
		return out, domain.ErrForbidden
	}
	if key != nil {
		if err := key.normalize(s.pack); err != nil {
			return out, err
		}
		holder, err := secondaryHolder(ctx, tx, *key)
		if err != nil {
			return out, err
		}
		tin = holder
	}
	party, t, found, err := loadPartyByTIN(ctx, tx, s.pack.TINRule().SearchTIN(tin))
	if err != nil {
		return out, err
	}
	if !found || !s.assignmentMatches(actor, party.Office, party.segment) {
		return out, domain.ErrNotFound
	}
	out = secondaryResult{Party: t.Party, TIN: t.TIN, DisplayTIN: s.pack.TINRule().Display(t.TIN)}
	if key == nil {
		out.Identifiers, err = secondaryHistory(ctx, tx, t.Reference)
		if err == nil {
			out.Pending, err = listPendingSecondary(ctx, tx, t.Reference)
		}
	}
	return out, err
}
