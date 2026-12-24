package registration

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

type programmeCommand struct {
	actor                auth.Principal
	requestID, reference string
	submit               *programmeSubmission
	review               *programmeReview
	approve              *accreditationDecision
}

func (s *Service) decideProgramme(ctx context.Context, c programmeCommand) (programmeApplication, error) {
	var a programmeApplication
	var outcome error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		err := pgx.BeginFunc(ctx, tx, func(inner pgx.Tx) error {
			var err error
			a, err = s.programmeTx(ctx, inner, c)
			return err
		})
		if !isRefusal(err) {
			return err
		}
		return s.handleExecuteRefusal(ctx, tx, c.actor, c.requestID, programmePurpose, refuse(c.reference, refusalOffice(c.actor), err), &outcome)
	})
	if err != nil {
		return programmeApplication{}, err
	}
	return a, outcome
}

func (s *Service) programmeTx(ctx context.Context, tx pgx.Tx, c programmeCommand) (programmeApplication, error) {
	d, found, err := loadApplication(ctx, tx, c.reference, true)
	if err != nil {
		return programmeApplication{}, err
	}
	if !found || d.Purpose != party.PurposeProgramme {
		return programmeApplication{}, domain.ErrNotFound
	}
	a, err := lockProgramme(ctx, tx, c.reference)
	if err != nil {
		return a, err
	}
	previous := a.State
	if err = s.prepareProgramme(ctx, tx, c, d, &a); err != nil {
		return a, err
	}
	now := s.clock.Now().UTC()
	if a.State == StateSubmitted || a.State == StateApproved {
		if err = s.validateProgramme(ctx, tx, d, &a, now); err != nil {
			return a, err
		}
	}
	if err = saveProgramme(ctx, tx, a, d, now); err != nil {
		return a, err
	}
	return a, s.writeHistory(ctx, tx, historyInput{
		target: a.Reference, previousRevision: a.Revision - 1, revision: a.Revision, action: "programme_" + a.State, actor: c.actor.ID, office: a.office,
		previous: previous, next: a.State, changed: []string{fieldState}, reason: a.Reason, purpose: programmePurpose,
		channel: channelForActor(c.actor), requestID: c.requestID,
		metadata: map[string]any{
			"programme": a.Programme, fieldPackVersion: a.edition,
			"evidence_digests": a.Digests, "checklist": a.Checklist, "evidence_revision": d.Revision,
			"accreditation_reference": a.Accreditation, "approved_on": a.ApprovedOn, "valid_through": a.ValidThrough,
		},
	})
}

func (s *Service) prepareProgramme(ctx context.Context, tx pgx.Tx, c programmeCommand, d Application, a *programmeApplication) error {
	if r := c.submit; r != nil {
		if !c.actor.HasRole(auth.RoleApplicant) || string(c.actor.ID) != d.Owner {
			return domain.ErrForbidden
		}
		if d.State != StateDraft {
			return domain.NewConflict(domain.ReasonProgrammeStateRefused, pointerState, "programme application is not a draft")
		}
		a.Programme, a.Checklist, a.Digests, a.reviewer, a.edition = r.Programme, r.Checklist, nil, "", s.pack.Edition
		return a.transition(StateSubmitted, r.Revision)
	}
	contributors, err := loadContributors(ctx, tx, d.Reference)
	if err != nil {
		return err
	}
	if c.approve != nil {
		contributors = append(contributors, a.reviewer)
	}
	if err = s.authorizeChecker(c.actor, Application{Office: a.office, segment: a.segment}, contributors); err != nil {
		return err
	}
	if d.State != programmeLocked {
		return domain.NewConflict(domain.ReasonProgrammeStateRefused, pointerState, "programme application is not submitted for review")
	}
	if r := c.review; r != nil {
		next, err := r.nextState()
		if err != nil {
			return err
		}
		a.reviewer, a.Reason = c.actor.ID, strings.TrimSpace(r.Reason)
		return a.transition(next, r.Revision)
	}
	a.approver = c.actor.ID
	return a.transition(StateApproved, c.approve.Revision)
}

func (s *Service) validateProgramme(ctx context.Context, tx pgx.Tx, d Application, a *programmeApplication, now time.Time) error {
	policy, ok := s.pack.Programmes[a.Programme]
	if !ok {
		return validationError(issueList{{Pointer: "/programme", Reason: reasonInvalidValue, Detail: "Select a configured programme."}})
	}
	verified, err := s.verifiedAttachments(ctx, tx, d)
	if err != nil {
		return err
	}
	if err = a.checkProofs(policy, verified); err != nil {
		return err
	}
	day := localDay(s.pack, now)
	if err = checkProgrammeConflict(ctx, tx, a.party, a.Programme, "", day, policy.Conflicts); err != nil {
		return err
	}
	if a.State != StateApproved {
		return nil
	}
	// E10j stores the exclusive boundary. The programme decision displays the last covered day.
	dayTime, err := parseDay(day)
	if err != nil {
		return err
	}
	end := dayTime.AddDate(policy.ValidityYears, 0, 0)
	a.Accreditation = accreditationReference()
	a.ApprovedOn = day
	a.ValidThrough = end.AddDate(0, 0, -1).Format(time.DateOnly)
	return insertAccreditationExemption(ctx, tx, accreditationRecord{
		Reference: a.Accreditation, Party: a.party, Taxpayer: a.taxpayer, Subtype: programmePrefix + a.Programme,
		AccreditationNo: a.Reference, ExemptionScope: a.Programme, ValidStart: day, ValidEnd: end.Format(time.DateOnly), State: accreditationStateActive,
	}, now)
}

func (s *Service) programmeQueue(ctx context.Context, actor auth.Principal, requestID string) ([]programmeApplication, error) {
	var out []programmeApplication
	var denied error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		in := auditReadInput{office: refusalOffice(actor), requestID: requestID, purpose: programmePurpose, targetKind: programmePurpose, target: programmePurpose, reason: "programme_queue"}
		var owner, office string
		switch {
		case actor.ID != "" && actor.HasRole(auth.RoleChecker) && s.assignmentMatches(actor, string(actor.Office), ""):
			office = string(actor.Office)
		case actor.ID != "" && actor.HasRole(auth.RoleApplicant):
			owner = string(actor.ID)
		default:
			denied = domain.ErrForbidden
			in.reason = refusalReason(denied)
			return s.recordReadDenied(ctx, tx, actor, in)
		}
		var err error
		out, err = listProgrammes(ctx, tx, owner, office, s.visibleSegments(actor))
		if err != nil {
			return err
		}
		return s.recordRead(ctx, tx, actor, in)
	})
	if err != nil {
		return nil, err
	}
	return out, denied
}
