package registration

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/credential"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// OwnCertificate records each protected download without initiating issuance.
func (s *Service) OwnCertificate(ctx context.Context, actor auth.Principal, requestID string, bundle bool) ([]byte, error) {
	reason := "certificate_reprinted"
	if bundle {
		reason = "certificate_bundle_downloaded"
	}
	var data []byte
	var refusal error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		in := auditReadInput{office: refusalOffice(actor), requestID: requestID, purpose: audit.PurposeReadDetail, targetKind: "registration_certificate", reason: refusalReasonNotFound}
		if actor.ID == "" {
			refusal = domain.ErrForbidden
			in.reason = refusalReasonForbidden
			return s.recordReadDenied(ctx, tx, actor, in)
		}
		party, found, err := loadPartyByOwner(ctx, tx, string(actor.ID))
		if err != nil {
			return err
		}
		if found {
			in.office = party.Office
			in.target, data, err = s.registrationDownload(ctx, tx, party.Reference, bundle)
		}
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if in.target == "" {
			refusal = domain.ErrNotFound
			return s.recordReadDenied(ctx, tx, actor, in)
		}
		in.reason = reason
		if err := s.recordRead(ctx, tx, actor, in); err != nil {
			return err
		}
		return s.writeHistory(ctx, tx, historyInput{target: in.target, action: in.reason, actor: actor.ID, office: in.office, purpose: in.purpose, channel: channelForActor(actor), requestID: requestID})
	})
	if err != nil {
		return nil, err
	}
	return data, refusal
}

func (s *Service) registrationDownload(ctx context.Context, tx pgx.Tx, party string, bundle bool) (string, []byte, error) {
	taxpayer, found, err := loadTaxpayerByParty(ctx, tx, party)
	if err != nil {
		return "", nil, err
	}
	if !found || isTerminalTaxpayerStatus(taxpayer.Status) {
		return "", nil, pgx.ErrNoRows
	}
	signer, err := credential.NewSigner(s.pack)
	if err != nil {
		return "", nil, err
	}
	if bundle {
		return signer.RegistrationBundle(ctx, tx, taxpayer.Reference, s.clock.Now())
	}
	return signer.RegistrationPDF(ctx, tx, taxpayer.Reference, s.clock.Now())
}
