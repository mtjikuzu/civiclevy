package registration

import (
	"context"
	"crypto/rand"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/credential"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const refundPurpose = "refund_certificate"

type refundProposal struct {
	Period      string   `json:"period"`
	Revision    *int     `json:"revision"`
	From        string   `json:"valid_from"`
	Until       string   `json:"valid_until"`
	Signatories []string `json:"signatories"`
	Previous    string   `json:"previous_serial,omitempty"`
}

type refundCertificate struct {
	refundProposal
	Reference  string `json:"reference"`
	Serial     string `json:"serial,omitempty"`
	Credential string `json:"credential,omitempty"`
	maker      domain.PrincipalID
}

type refundCommand struct {
	actor                   auth.Principal
	requestID, ref, request string
	proposal                refundProposal
}

func (p refundProposal) validate(a accreditationSnapshot, today string) error {
	issues := issueList{}
	rev := parseRevisionValue(p.Revision, &issues)
	if !validDay(p.From) || p.From < a.ValidStart {
		issues.add("/valid_from", reasonInvalidValue, "Start must fall within accreditation.")
	}
	if !validDay(p.Until) || p.Until < p.From || p.Until < today || p.Until >= a.ValidEnd {
		issues.add("/valid_until", reasonInvalidValue, "End must cover the start, be current or future and precede accreditation expiry.")
	}
	if !uniqueSignatories(p.Signatories) {
		issues.add("/signatories", reasonInvalidValue, "Supply distinct, non-empty authorised signatories.")
	}
	if len(issues) > 0 {
		return validationError(issues)
	}
	if rev != a.Revision {
		return domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, "accreditation revision does not match")
	}
	return nil
}

func uniqueSignatories(names []string) bool {
	seen := make(map[string]bool)
	for i, name := range names {
		names[i] = strings.TrimSpace(name)
		key := strings.ToLower(names[i])
		if key == "" || seen[key] {
			return false
		}
		seen[key] = true
	}
	return len(seen) > 0
}

func (s *Service) changeRefund(ctx context.Context, c refundCommand) (refundCertificate, error) {
	ctx = api.WithRequestID(auth.WithPrincipal(ctx, c.actor), c.requestID)
	var out refundCertificate
	var outcome error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		err := pgx.BeginFunc(ctx, tx, func(inner pgx.Tx) error {
			var err error
			out, err = s.changeRefundTx(ctx, inner, c)
			return err
		})
		if !isRefusal(err) {
			return err
		}
		return s.handleExecuteRefusal(ctx, tx, c.actor, c.requestID, refundPurpose, refuse(c.ref, refusalOffice(c.actor), err), &outcome)
	})
	if err != nil {
		return refundCertificate{}, err
	}
	return out, outcome
}

func (s *Service) prepareRefund(ctx context.Context, tx pgx.Tx, c refundCommand, a accreditationSnapshot) (refundCertificate, error) {
	if c.request == "" {
		return refundCertificate{refundProposal: c.proposal, Reference: "refund-" + strings.ToLower(rand.Text()), maker: c.actor.ID}, s.authorizeTypeStatusMaker(c.actor, partyRecord{Office: a.office})
	}
	r, err := pendingRefund(ctx, tx, a.Reference, c.request)
	if err != nil {
		return r, err
	}
	if err = s.authorizeChecker(c.actor, Application{Office: a.office}, []domain.PrincipalID{r.maker}); err != nil {
		return r, err
	}
	issues := issueList{}
	rev := parseRevisionValue(c.proposal.Revision, &issues)
	if len(issues) > 0 {
		return r, validationError(issues)
	}
	if rev != a.Revision {
		return r, domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, "accreditation revision does not match")
	}
	return r, nil
}

func (s *Service) refundCeiling(a accreditationSnapshot, r *refundCertificate, today string) (string, error) {
	policy, ok := s.pack.FindAccreditation(a.Subtype)
	if !ok || len(policy.RefundCeilings) == 0 || a.State != accreditationStateActive || today < a.ValidStart || today >= a.ValidEnd {
		return "", domain.NewConflict(domain.ReasonRefundStateRefused, "/accreditation", "refund certificate is not available for this accreditation state")
	}
	if r.Period == "" {
		r.Period = countrypack.RefundQuarterly
	}
	ceiling, ok := policy.RefundCeilings[r.Period]
	if !ok {
		issues := issueList{}
		issues.add("/period", reasonInvalidValue, "Choose a quarterly or annual ceiling.")
		return "", validationError(issues)
	}
	if err := r.validate(a, today); err != nil {
		return "", err
	}
	return ceiling, nil
}

func (s *Service) changeRefundTx(ctx context.Context, tx pgx.Tx, c refundCommand) (refundCertificate, error) {
	a, err := lockAccreditation(ctx, tx, c.ref)
	if err != nil {
		return refundCertificate{}, err
	}
	r, err := s.prepareRefund(ctx, tx, c, a)
	if err != nil {
		return r, err
	}
	now := s.clock.Now().UTC()
	today := now.Format(time.DateOnly)
	ceiling, err := s.refundCeiling(a, &r, today)
	if err != nil {
		return r, err
	}
	// The accreditation lock serializes approvals. A pending renewal must
	// still name the same predecessor when the checker approves it.
	previous, err := currentRefund(ctx, tx, a.Reference)
	if err != nil {
		return r, err
	}
	if previous != r.Previous {
		return r, domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, "refund certificate predecessor changed")
	}
	action := "refund_certificate_proposed"
	if c.request == "" {
		err = insertRefund(ctx, tx, a.Reference, r, now)
	} else {
		action = "refund_certificate_approved"
		err = s.issueRefundTx(ctx, tx, a, &r, c.actor.ID, ceiling, now)
	}
	if err != nil {
		return r, err
	}
	return r, s.writeHistory(ctx, tx, historyInput{
		target: a.party, revision: a.Revision, action: action, actor: c.actor.ID, office: a.office,
		purpose: refundPurpose, channel: channelForActor(c.actor), requestID: c.requestID, reason: refundPurpose,
		metadata: map[string]any{
			"accreditation": a.Reference, "request": r.Reference, "serial": r.Serial,
			"previous_serial": r.Previous, "maker": r.maker, fieldPackVersion: s.pack.Edition,
			"period": r.Period, "ceiling": ceiling,
		},
	})
}

func (s *Service) issueRefundTx(ctx context.Context, tx pgx.Tx, a accreditationSnapshot, r *refundCertificate, checker domain.PrincipalID, ceiling string, now time.Time) error {
	t, found, err := loadTaxpayerByParty(ctx, tx, a.party)
	if err != nil {
		return err
	}
	if !found || isTerminalTaxpayerStatus(t.Status) {
		return domain.NewConflict(domain.ReasonRefundStateRefused, "/taxpayer", "refund cannot be issued for an inactive taxpayer")
	}
	signer, err := credential.NewSigner(s.pack)
	if err != nil {
		return err
	}
	if r.Previous != "" {
		if err = revokeRefund(ctx, tx, a.Reference, now.Format(time.DateOnly), now); err != nil {
			return err
		}
	}
	end, err := time.Parse(time.DateOnly, r.Until)
	if err != nil {
		return err
	}
	record, err := signAndStore(ctx, tx, signer, credential.IssueInput{
		Kind: credential.KindRefund, IssuanceKey: r.Reference, Taxpayer: t.Reference, TIN: t.TIN,
		TaxType: "vat", RegistrationReference: a.Reference, EffectiveDate: r.From, ValidUntil: &end,
		IssuedAt: now, Refund: &credential.RefundTerms{Period: r.Period, Signatories: r.Signatories, Ceiling: ceiling},
	}, now)
	if err != nil {
		return err
	}
	r.Serial, r.Credential = record.Serial, record.Credential
	return approveRefund(ctx, tx, *r, checker, record.Reference, now)
}

func (s *Service) refundStatus(ctx context.Context, actor auth.Principal, requestID, serial string) (string, error) {
	var state string
	var outcome error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		in := auditReadInput{office: refusalOffice(actor), requestID: requestID, purpose: refundPurpose, targetKind: refundPurpose, target: serial, reason: "refund_validation"}
		if actor.ID == "" || !actor.HasAnyRole(auth.RoleService) {
			outcome = domain.ErrForbidden
		} else {
			state, outcome = refundState(ctx, tx, serial, s.clock.Now().UTC().Format(time.DateOnly))
		}
		if outcome == nil {
			return s.recordRead(ctx, tx, actor, in)
		}
		if !isRefusal(outcome) {
			return outcome
		}
		in.reason = refusalReason(outcome)
		return s.recordReadDenied(ctx, tx, actor, in)
	})
	if err != nil {
		return "", err
	}
	return state, outcome
}
