package registration

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/outbound"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// queueApprovedFollowUps writes every follow-up request implied by the
// approved amendment into the approval transaction. Replays converge because
// each request has a deterministic key and the table is unique on amendment
// and kind.
func (s *Service) queueApprovedFollowUps(ctx context.Context, tx pgx.Tx, in amendmentActivityInput) error {
	app, target, taxpayer := in.app, in.target, in.taxpayer
	priorProfile, actor, requestID, now := in.priorProfile, in.actor, in.requestID, in.now
	changes, err := diffProfileValues(priorProfile, app.Profile)
	if err != nil {
		return err
	}
	paths := make([]string, len(changes))
	for index := range changes {
		paths[index] = changes[index].FieldPath
	}
	decision := s.pack.EvaluateProfileFollowUps(countrypack.ProfileFollowUpFacts{
		ChangedFields:   paths,
		PreviousYearEnd: stringValue(priorProfile.FinancialYearEnd),
		NewYearEnd:      stringValue(app.Profile.FinancialYearEnd),
		PreviousSector:  stringValue(priorProfile.PrimarySector),
		NewSector:       stringValue(app.Profile.PrimarySector),
	})
	for _, req := range followUpRequests(decision, app.Reference, target.Reference, taxpayer.Reference, now) {
		if err := enqueueFollowUp(ctx, tx, req); err != nil {
			return err
		}
	}
	if decision.YearEndChange {
		registration, err := activeIncomeRegistration(ctx, tx, taxpayer.Reference)
		if err != nil {
			return err
		}
		effectiveDate := in.effectiveDate
		if effectiveDate == "" {
			effectiveDate = resolveEffectiveDate("", now, s.pack)
		}
		if _, err := outbox.AppendYearEndChange(ctx, tx, outbox.YearEndChangeNotice{
			Amendment:             app.Reference,
			Party:                 target.Reference,
			Taxpayer:              taxpayer.Reference,
			RegistrationReference: registration,
			PreviousYearEnd:       decision.PreviousYearEnd,
			NewYearEnd:            decision.NewYearEnd,
			EffectiveDate:         effectiveDate,
			YearEndPeriod:         app.YearEndPeriod,
			TaxpayerRevision:      target.Revision + 1,
			Actor:                 string(actor),
			Office:                officeOr(app.Office, fallbackOffice),
			RequestID:             requestID,
			Time:                  now,
		}); err != nil {
			return err
		}
	}
	return nil
}

func activeIncomeRegistration(ctx context.Context, db store.DBTX, taxpayer string) (string, error) {
	var reference string
	err := db.QueryRow(ctx,
		`SELECT COALESCE((SELECT reference FROM type_registration
		 WHERE taxpayer = $1 AND type = 'income_tax' AND state = 'active'
		 ORDER BY requested_at DESC, reference DESC LIMIT 1), '')`, taxpayer).Scan(&reference)
	if err != nil {
		return "", err
	}
	return reference, nil
}

func followUpRequests(decision countrypack.ProfileFollowUpDecision, amendment, partyRef, taxpayerRef string, now time.Time) []outbound.Request {
	requests := make([]outbound.Request, 0, 3)
	if decision.YearEndChange {
		requests = append(requests, outbound.YearEndChangeRequest(
			amendment, partyRef, taxpayerRef, decision.PreviousYearEnd, decision.NewYearEnd, now))
	}
	if decision.SectorTransfer {
		requests = append(requests, outbound.SectorTransferRequest(
			amendment, partyRef, taxpayerRef, decision.PreviousSector, decision.NewSector, now))
	}
	if decision.CertificateReplacement {
		requests = append(requests, outbound.CertificateReplacementRequest(
			amendment, partyRef, taxpayerRef, decision.CertificateFields, now))
	}
	return requests
}

func enqueueFollowUp(ctx context.Context, tx pgx.Tx, req outbound.Request) error {
	if _, err := outbound.EnqueueTx(ctx, tx, req); err != nil {
		return err
	}
	if req.Kind == outbound.KindCertificateReplacement && req.Taxpayer != "" {
		return outbox.AppendProfileReplacement(ctx, tx, req.Key, req.Taxpayer, req.CreatedAt)
	}
	return nil
}
