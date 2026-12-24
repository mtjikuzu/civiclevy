package registration

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

func recordCompulsoryApplicationApproval(ctx context.Context, tx pgx.Tx, reference string,
	actor domain.PrincipalID, now time.Time) error {
	tag, err := tx.Exec(ctx,
		`UPDATE party_application
		 SET compulsory_approved_by = $2, compulsory_approved_at = $3, updated_at = $3
		 WHERE reference = $1 AND compulsory = true AND compulsory_approved_by = ''`,
		reference, string(actor), now,
	)
	if err != nil {
		return fmt.Errorf("record compulsory application approval: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return domain.NewConflict(domain.ReasonCompulsoryStateRefused, "/compulsory_registration", "compulsory application approval was already recorded")
	}
	return nil
}

func setTypeRegistrationApproval(ctx context.Context, tx pgx.Tx, reference, actor string,
	approvedAt *time.Time) error {
	tag, err := tx.Exec(ctx,
		`UPDATE type_registration
		 SET approved_by = $2, approved_at = $3
		 WHERE reference = $1 AND compulsory = true AND approved_by = ''
		   AND state IN ('approved', 'active')`,
		reference, actor, approvedAt,
	)
	if err != nil {
		return fmt.Errorf("record compulsory type approval: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return domain.NewConflict(domain.ReasonCompulsoryStateRefused, "/compulsory_registration", "compulsory type approval was already recorded")
	}
	return nil
}

func mergeHistoryMetadata(base, extra map[string]any) map[string]any {
	if len(base) == 0 && len(extra) == 0 {
		return nil
	}
	out := make(map[string]any, len(base)+len(extra))
	for key, value := range base {
		out[key] = value
	}
	for key, value := range extra {
		out[key] = value
	}
	return out
}

func (s *Service) applyCompulsoryTypeApprovalEffects(ctx context.Context, tx pgx.Tx,
	data typeActionContext, actor domain.PrincipalID, requestID, effectiveStart string, now time.Time) error {
	if data.reg.Compulsory == nil {
		return nil
	}
	recipient := data.partyInfo.Owner
	if recipient == "" {
		recipient = data.taxpayer.Reference
	}
	if _, err := outbox.AppendCompulsoryRegistrationNotice(ctx, tx, outbox.CompulsoryRegistrationNotice{
		Request: data.reg.Reference, Registration: data.reg.Reference,
		Taxpayer: data.taxpayer.Reference, Owner: data.partyInfo.Owner,
		Recipient: recipient, TaxType: data.reg.Type, Outcome: data.reg.State,
		EffectiveDate: effectiveStart, Source: data.reg.Compulsory.Source,
		EvidenceReference: data.reg.Compulsory.EvidenceReference, TIN: data.taxpayer.TIN,
		Actor: string(actor), Office: officeOr(data.partyInfo.Office, fallbackOffice),
		RequestID: requestID, Time: now,
	}); err != nil {
		return err
	}

	return nil
}
