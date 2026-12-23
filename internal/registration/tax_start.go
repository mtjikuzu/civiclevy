package registration

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

func (s *Service) authorizeLaterRequest(in taxTypesRequestInput, info partyRecord) error {
	if in.req.BackdateEvidence == "" {
		return s.authorizeTypeRequest(in.actor, info)
	}
	if !in.actor.HasAnyRole(auth.RoleSupervisor, auth.RoleCommissioner) || string(in.actor.ID) == info.Owner {
		return domain.ErrForbidden
	}
	if !s.assignmentMatches(in.actor, info.Office, info.segment) {
		return domain.ErrNotFound
	}
	return nil
}

// A staff exception is bound to one historical request. The registration
// still requires a checker independent of the authorising contributor.
func (s *Service) verifyBackdate(ctx context.Context, tx pgx.Tx, in taxTypesRequestInput, info partyRecord, channel string) (int, error) {
	req := in.req
	if req.BackdateEvidence == "" {
		return 0, nil
	}
	if channel != channelStaff || req.Compulsory != nil || req.Selections == nil || len(*req.Selections) != 1 {
		return 0, domain.ErrForbidden
	}
	choice := (*req.Selections)[0]
	if choice.RequestedStart == "" || choice.RequestedStart >= in.today {
		return 0, domain.ErrForbidden
	}
	app, found, err := loadApplication(ctx, tx, info.Application, false)
	if err != nil {
		return 0, err
	}
	if !found {
		return 0, domain.NewConflict(domain.ReasonInvalidState, "/application", "application is not available")
	}
	if err := s.checkAttachments(ctx, tx, app, []string{req.BackdateEvidence}, nil); err != nil {
		return 0, err
	}
	return app.Revision, nil
}

func recordBackdate(ctx context.Context, tx pgx.Tx, reg TypeRegistration, application string, revision int, evidence string) error {
	_, err := tx.Exec(ctx, `INSERT INTO type_backdate_authority
 (registration,approver,approved_at,application,revision,evidence,evidence_version)
 VALUES ($1,$2,$3,$4,$5,$6,(SELECT version FROM application_evidence
 WHERE application=$4 AND revision=$5 AND reference=$6 AND review_state<>'superseded'))`, reg.Reference, reg.Requester, reg.RequestedAt, application, revision, evidence)
	return err
}

func (s *Service) sendActivationStart(ctx context.Context, tx pgx.Tx, in typeActivationCommitInput) error {
	reg := in.reg
	tax, _ := s.pack.TaxDefinition(reg.Type)
	if !reg.mandatory && tax.Eligibility != countrypack.TaxTypeIncome && reg.Compulsory == nil {
		return nil
	}
	taxpayer, found, err := loadTaxpayerByReference(ctx, tx, reg.Taxpayer)
	if err != nil {
		return err
	}
	if !found {
		return domain.NewConflict(domain.ReasonTaxpayerNotActive, "/taxpayer", "taxpayer is not available")
	}
	source := tax.IncomeStart
	if reg.mandatory {
		source = "mandatory_onboarding"
	}
	if reg.Compulsory != nil {
		source = reg.Compulsory.Source
	}
	cadence := reg.Frequency
	if cadence == "" {
		cadence = countrypack.FrequencyNonRegular
	}
	return s.sendFilingStart(ctx, tx, outbox.FilingRegistrationStartNotice{
		FilingCadence: cadence,
		Mandatory:     reg.mandatory, OrdinaryIncome: reg.Compulsory == nil && !reg.mandatory, Application: reg.SourceApplication, Registration: reg.Reference, Taxpayer: reg.Taxpayer, TaxType: reg.Type,
		EffectiveDate: in.day, Source: source, TIN: taxpayer.TIN, Actor: string(in.actor), Office: officeOr(in.office, fallbackOffice),
		RequestID: in.requestID, Time: in.now,
	})
}

func (s *Service) sendFilingStart(ctx context.Context, tx pgx.Tx, n outbox.FilingRegistrationStartNotice) error {
	if tax, _ := s.pack.TaxDefinition(n.TaxType); tax.Eligibility == countrypack.TaxTypeIncome {
		yearEnd, err := s.filingYearEnd(ctx, tx, n.Taxpayer)
		if err != nil {
			return err
		}
		period, err := transitionalPeriod(yearEnd, yearEnd, n.EffectiveDate)
		if err != nil {
			return err
		}
		n.FiscalYearStart = period.Start
	}
	_, err := outbox.AppendFilingRegistrationStart(ctx, tx, n)
	return err
}

func (s *Service) filingYearEnd(ctx context.Context, tx pgx.Tx, taxpayer string) (string, error) {
	var party string
	var revision int
	if err := tx.QueryRow(ctx, `SELECT p.reference,p.revision FROM party p JOIN taxpayer t ON t.party=p.reference WHERE t.reference=$1`, taxpayer).Scan(&party, &revision); err != nil {
		return "", err
	}
	profile, found, err := loadPartyProfile(ctx, tx, party, revision)
	if err != nil {
		return "", err
	}
	if !found {
		return "", domain.NewConflict(domain.ReasonInvalidState, "/profile", "party profile revision is not available")
	}
	if end := stringValue(profile.FinancialYearEnd); end != "" {
		return end, nil
	}
	return s.pack.Taxes.FiscalYearEnd, nil
}
