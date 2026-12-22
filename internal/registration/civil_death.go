package registration

import (
	"context"
	"encoding/json"
	"io/fs"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// WithCivilDeaths configures the trusted local civil registry inbox. HTTP
// callers can select a notification but cannot supply its contents.
func WithCivilDeaths(files fs.FS) Option { return func(s *Service) { s.civilDeaths = files } }

type civilDeath struct {
	Authenticated bool               `json:"authenticated"`
	Subject       string             `json:"subject"`
	Confirmation  GroundConfirmation `json:"confirmation"`
}

func (civilDeath) LogValue() slog.Value { return slog.StringValue("[redacted]") }

var civilHandle = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

func (s *Service) civilNotification(handle, today string) (civilDeath, bool) {
	if s.civilDeaths == nil || !civilHandle.MatchString(handle) || s.pack.Identity.EIDReference != "hmac-sha256" {
		return civilDeath{}, false
	}
	raw, err := fs.ReadFile(s.civilDeaths, handle+".json")
	var event civilDeath
	if err != nil || json.Unmarshal(raw, &event) != nil || !event.Authenticated {
		return civilDeath{}, false
	}
	c := event.Confirmation
	for _, v := range []string{event.Subject, c.Issuer, c.ExternalReference} {
		if strings.TrimSpace(v) == "" || strings.ContainsRune(v, 0) {
			return civilDeath{}, false
		}
	}
	_, dateErr := time.Parse(isoDateLayout, c.EventDate)
	_, confirmErr := time.Parse(isoDateLayout, c.ConfirmedOn)
	return event, dateErr == nil && confirmErr == nil && c.EventDate <= c.ConfirmedOn && c.ConfirmedOn <= today
}

func (s *Service) processCivilDeath(ctx context.Context, actor auth.Principal, requestID, handle string) error {
	var denied error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		err := s.applyCivilDeath(ctx, tx, actor, requestID, handle)
		if err != nil {
			return s.handleExecuteRefusal(ctx, tx, actor, requestID, purposeTaxpayerStatus, err, &denied)
		}
		return nil
	})
	if err != nil {
		return err
	}
	return denied
}

func (s *Service) applyCivilDeath(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID, handle string) error {
	if actor.ID == "" || !actor.HasRole(auth.RoleMaker) || !s.validStaffOffice(actor) {
		return refuse(refusalTargetTaxpayerStatus, "", domain.ErrForbidden)
	}
	now := s.clock.Now().UTC()
	today := now.Format(isoDateLayout)
	event, ok := s.civilNotification(handle, today)
	if !ok {
		return refuse(refusalTargetTaxpayerStatus, "", validationError(issueList{{Pointer: "/notification", Reason: "unverified", Detail: "an authenticated civil notification is required"}}))
	}
	m, err := matchCivilDeath(ctx, tx, s.protectedKey.EIDIndex(event.Subject))
	if err != nil {
		return err
	}
	if err := s.recordRead(ctx, tx, actor, auditReadInput{
		office: string(actor.Office), requestID: requestID, purpose: audit.PurposeReadHistory,
		targetKind: refusalTargetTaxpayerStatus, target: refusalTargetTaxpayerStatus, reason: "civil_death_match",
	}); err != nil {
		return err
	}
	if m.office != string(actor.Office) {
		return nil
	}
	return s.openCivilEstate(ctx, tx, m, event.Confirmation, taxpayerStatusProposalInput{actor: actor, requestID: requestID, tin: m.tin, now: now, today: today})
}

func (s *Service) openCivilEstate(ctx context.Context, tx pgx.Tx, m civilMatch, c GroundConfirmation, in taxpayerStatusProposalInput) error {
	received, err := civilDeathReceived(ctx, tx, c.ExternalReference)
	if err != nil || received {
		return err
	}
	proposed, ground := TaxpayerStatusDeceased, GroundDeath
	in.req = TaxpayerStatusProposalRequest{
		Revision: &m.revision, ProposedState: &proposed, Reason: &ground,
		SupportingReference: &c.ExternalReference, EventDate: &c.EventDate,
		Verification: &DeregistrationVerificationRequest{Ground: &ground},
	}
	in.civilConfirmation = &c
	r, err := s.proposeTaxpayerStatusCore(ctx, tx, in)
	if err != nil {
		return err
	}
	if err := saveEstate(ctx, tx, r.Reference, c, in.now); err != nil {
		return err
	}
	return receivePenaltyStop(ctx, tx, r)
}

// Keep the authenticated confirmation available for independent review,
// including after a restart or removal of the original inbox file.
func (s *Service) verifyCaseGround(ctx context.Context, tx pgx.Tx, eval groundContext, ground string) (GroundVerificationResult, error) {
	c := eval.civilConfirmation
	if ground != GroundDeath {
		return s.groundVerification.VerifyGround(ctx, groundAdapterQuery(eval.Data, eval.StatusReq, ground))
	}
	if c == nil {
		var err error
		c, err = loadCivilConfirmation(ctx, tx, eval.StatusReq.Reference)
		if err != nil {
			return GroundVerificationResult{}, err
		}
	}
	if c != nil {
		return GroundVerificationResult{Status: GroundConfirmationConfirmed, Confirmation: c}, nil
	}
	return s.groundVerification.VerifyGround(ctx, groundAdapterQuery(eval.Data, eval.StatusReq, ground))
}
