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

type documentRequest struct {
	kind, closure, serial string
	bundle                bool
}

func (req documentRequest) auditFields() (string, string) {
	if req.kind == credential.KindRefund {
		return req.kind, "refund_certificate_downloaded"
	}
	if req.kind != "" {
		return req.kind, "closure_document_downloaded"
	}
	reason := "certificate_reprinted"
	if req.bundle {
		reason = "certificate_bundle_downloaded"
	}
	return "registration_certificate", reason
}

// OwnCertificate records each protected download without initiating issuance.
func (s *Service) OwnCertificate(ctx context.Context, actor auth.Principal, requestID string, bundle bool) ([]byte, error) {
	return s.ownDocument(ctx, actor, requestID, documentRequest{bundle: bundle})
}

func (s *Service) ownDocument(ctx context.Context, actor auth.Principal, requestID string, req documentRequest) ([]byte, error) {
	targetKind, reason := req.auditFields()
	var data []byte
	var refusal error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		in := auditReadInput{office: refusalOffice(actor), requestID: requestID, purpose: audit.PurposeReadDetail, targetKind: targetKind, reason: refusalReasonNotFound}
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
			in.target, data, err = s.documentDownload(ctx, tx, party.Reference, req)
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

func (s *Service) documentDownload(ctx context.Context, tx pgx.Tx, party string, req documentRequest) (string, []byte, error) {
	taxpayer, found, err := loadTaxpayerByParty(ctx, tx, party)
	if err != nil {
		return "", nil, err
	}
	if !found || ((req.kind == "" || req.kind == credential.KindRefund) && isTerminalTaxpayerStatus(taxpayer.Status)) {
		return "", nil, pgx.ErrNoRows
	}
	signer, err := credential.NewSigner(s.pack)
	if err != nil {
		return "", nil, err
	}
	if req.kind == credential.KindRefund {
		return signer.RefundPDF(ctx, tx, taxpayer.Reference, req.serial, s.clock.Now())
	}
	if req.kind != "" {
		return signer.ClosurePDF(ctx, tx, taxpayer.Reference, req.closure, req.kind, s.clock.Now())
	}
	if req.bundle {
		return signer.RegistrationBundle(ctx, tx, taxpayer.Reference, s.clock.Now())
	}
	return signer.RegistrationPDF(ctx, tx, taxpayer.Reference, s.clock.Now())
}
