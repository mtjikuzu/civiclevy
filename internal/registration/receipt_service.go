package registration

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/credential"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func (s *Service) issueReceipt(ctx context.Context, tx pgx.Tx, app Application, attachments map[string]string, now time.Time) (*credential.Acknowledgement, error) {
	payload, err := json.Marshal(map[string]any{
		"profile": app.Profile, "selections": app.Selections, "evidence": attachments,
		fieldKind: app.Kind, "purpose": app.Purpose, "pass_reason": app.PassReason, "compulsory": app.Compulsory,
	})
	if err != nil {
		return nil, err
	}
	signer, err := credential.NewSigner(s.pack)
	if err != nil {
		return nil, err
	}
	receipt := signer.Acknowledge(app.Reference, app.Revision, now, fmt.Sprintf("%x", sha256.Sum256(payload)))
	// A corrected submission never issues another original.
	inserted, err := saveReceipt(ctx, tx, receipt)
	if err != nil || !inserted {
		return nil, err
	}
	return &receipt, nil
}

const receiptReprinted = "receipt_reprinted"

// ReprintReceipt records each explicit copy without changing the submitted original.
func (s *Service) ReprintReceipt(ctx context.Context, actor auth.Principal, requestID, reference string, revision *int) (credential.Acknowledgement, error) {
	var receipt credential.Acknowledgement
	var denied error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		app, err := s.loadForWrite(ctx, tx, actor, reference)
		if err == nil {
			receipt, err = s.receiptCopy(ctx, tx, app, revision)
		}
		if err != nil {
			return s.handleExecuteRefusal(ctx, tx, actor, requestID, audit.PurposeReadDetail, err, &denied)
		}
		if err := s.recordRead(ctx, tx, actor, auditReadInput{office: app.Office, requestID: requestID, purpose: audit.PurposeReadDetail, targetKind: "application_receipt", target: reference, reason: receiptReprinted}); err != nil {
			return err
		}
		return s.writeHistory(ctx, tx, historyInput{target: reference, revision: receipt.Revision, action: receiptReprinted, actor: actor.ID, office: app.Office, purpose: audit.PurposeReadDetail, channel: channelForActor(actor), requestID: requestID})
	})
	if err != nil {
		return credential.Acknowledgement{}, err
	}
	return receipt, denied
}

func (s *Service) receiptCopy(ctx context.Context, tx pgx.Tx, app Application, revision *int) (credential.Acknowledgement, error) {
	var empty credential.Acknowledgement
	var issues issueList
	expected := parseRevisionValue(revision, &issues)
	if len(issues) > 0 {
		return empty, refuse(app.Reference, app.Office, validationError(issues))
	}
	if expected != app.Revision {
		return empty, refuse(app.Reference, app.Office, ErrStaleRevision)
	}
	original, err := loadReceipt(ctx, tx, app.Reference)
	if errors.Is(err, pgx.ErrNoRows) {
		return empty, refuse(app.Reference, app.Office, domain.ErrNotFound)
	}
	if err != nil {
		return empty, err
	}
	signer, err := credential.NewSigner(s.pack)
	if err != nil {
		return empty, err
	}
	if !original.Verify(signer.PublicKey()) {
		return empty, errors.New("invalid original acknowledgement")
	}
	return signer.Duplicate(original), nil
}
