package registration

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/credential"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

// deregistrationRetention returns the configured retention period in years and
// the inclusive retention-until date for closures effective on effectiveDate.
func (s *Service) deregistrationRetention(effectiveDate string) (int, string) {
	years := s.pack.DeregistrationRetentionYears()
	parsed, err := parseDay(effectiveDate)
	if err != nil {
		return years, ""
	}
	return years, parsed.AddDate(years, 0, 0).Format("2006-01-02")
}

// terminalDeregistrationMetadata builds the terminal history metadata carrying
// the closure effective date and read-only retention period.
func (s *Service) terminalDeregistrationMetadata(effectiveDate string) (int, string, map[string]any) {
	years, until := s.deregistrationRetention(effectiveDate)
	return years, until, map[string]any{
		"effective_date":  effectiveDate,
		"retention_years": years,
		"retention_until": until,
		"read_only_until": until,
		"read_only":       true,
	}
}

// terminalApprovalFields prepares the archive retention values, changed fields
// and history metadata for an approved terminal transition.
func (s *Service) terminalApprovalFields(proposed string, event Event, today string) (int, string, []string, map[string]any) {
	if proposed != TaxpayerStatusDeregistered {
		return 0, "", event.ChangedFields, nil
	}
	years, until, metadata := s.terminalDeregistrationMetadata(today)
	changed := append(append([]string{}, event.ChangedFields...),
		"retention_years", "retention_until", "read_only")
	return years, until, changed, metadata
}

// applyDeregistrationTerminalEffects records the terminal deregistration
// artifacts atomically: credential invalidation from the effective date, one
// formal notice and one deregistration certificate. Every write is idempotent
// so a replay cannot duplicate them.
type deregistrationTerminalEffectInput struct {
	actor         auth.Principal
	requestID     string
	dec           parentDecisionContext
	reason        string
	now           time.Time
	effectiveDate string
}

func (s *Service) applyDeregistrationTerminalEffects(ctx context.Context, tx pgx.Tx, in deregistrationTerminalEffectInput) error {
	actor, requestID, dec := in.actor, in.requestID, in.dec
	reason, now, effectiveDate := in.reason, in.now, in.effectiveDate
	d := dec.data
	ctx = api.WithRequestID(auth.WithPrincipal(ctx, actor), requestID)
	if _, err := credential.InvalidateForTaxpayerTx(ctx, tx, d.taxpayer.Reference,
		effectiveDate, now); err != nil {
		return err
	}
	recipient := strings.TrimSpace(d.partyInfo.Owner)
	if recipient == "" {
		recipient = strings.TrimSpace(d.taxpayer.Reference)
	}
	notice := outbox.DeregistrationNotice{
		CaseReference: dec.statusReq.Reference,
		Taxpayer:      d.taxpayer.Reference,
		Owner:         d.partyInfo.Owner,
		Recipient:     recipient,
		Kind:          outbox.ActionDeregistrationNotice,
		EffectiveDate: effectiveDate,
		Reason:        reason,
		Actor:         string(actor.ID),
		Office:        officeOr(d.partyInfo.Office, fallbackOffice),
		RequestID:     requestID,
		Time:          now,
	}
	if _, err := outbox.AppendDeregistrationNotice(ctx, tx, notice); err != nil {
		return err
	}
	certificate := notice
	certificate.Kind = outbox.ActionDeregistrationCertificate
	if _, err := outbox.AppendDeregistrationCertificate(ctx, tx, certificate); err != nil {
		return err
	}
	return nil
}

// deregistrationBlockedError is the conflict returned when the persisted
// clearance is missing, blocked, stale or no longer currently cleared.
func (s *Service) blockDeregistrationClosure(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, requestID string, dec parentDecisionContext,
	blocking []string, now time.Time) error {
	d := dec.data
	scoped, err := s.isTypeClosureCaseTx(ctx, tx, dec.statusReq.Reference)
	if err != nil {
		return err
	}
	if scoped {
		return refuse(d.partyInfo.Reference, d.partyInfo.Office,
			&DeregistrationClearanceBlockedError{
				CaseReference: dec.statusReq.Reference,
				Blocking:      blocking,
			})
	}
	blockedReason := "deregistration clearance blocked: " + strings.Join(blocking, ", ")
	if err := s.writeHistory(ctx, tx, historyInput{target: d.taxpayer.Reference, revision: dec.revision, action: ActionTaxpayerClosureBlocked, actor: actor.ID, office: d.partyInfo.Office, previous: dec.state, next: dec.state, changed: []string{}, reason: blockedReason, purpose: purposeTaxpayerStatus, channel: channelStaff, requestID: requestID}); err != nil {
		return err
	}
	if err := s.recordTaxpayerStatusDecision(ctx, tx, taxpayerStatusDecisionRecord{
		target: d.taxpayer.Reference, revision: dec.revision, action: DecisionClosureBlocked,
		actor: actor.ID, office: d.partyInfo.Office, reason: blockedReason, now: now,
	}); err != nil {
		return err
	}
	return refuse(d.partyInfo.Reference, d.partyInfo.Office,
		&DeregistrationClearanceBlockedError{
			CaseReference: dec.statusReq.Reference,
			Blocking:      blocking,
		})
}

// profileTerminalArchive populates terminal archive details on a TIN lookup:
// status, effective date, retention metadata and the full append-only history.
func (s *Service) profileTerminalArchive(ctx context.Context, tx pgx.Tx,
	taxpayer TaxpayerSummary) (ProfileView, error) {
	archivedAt, terminalEventDate, _, _, _, archived, err :=
		loadTaxpayerArchive(ctx, tx, taxpayer.Reference)
	if err != nil {
		return ProfileView{}, err
	}
	if !archived {
		return ProfileView{}, nil
	}
	retentionYears, retentionUntil, err := loadTaxpayerRetention(ctx, tx, taxpayer.Reference)
	if err != nil {
		return ProfileView{}, err
	}
	history, err := audit.ReadHistory(ctx, tx, taxpayer.Reference)
	if err != nil {
		return ProfileView{}, err
	}
	effectiveDate, err := latestTerminalEffectiveDate(ctx, tx, taxpayer.Reference)
	if err != nil {
		return ProfileView{}, err
	}
	return ProfileView{
		EffectiveDate:     effectiveDate,
		Archived:          archived,
		ArchivedAt:        archivedAt,
		TerminalEventDate: terminalEventDate,
		RetentionYears:    retentionYears,
		RetentionUntil:    retentionUntil,
		ReadOnly:          true,
		History:           history,
	}, nil
}

func latestTerminalEffectiveDate(ctx context.Context, tx pgx.Tx, taxpayerRef string) (string, error) {
	var effective string
	err := tx.QueryRow(ctx,
		`SELECT COALESCE(to_char(effective_date, 'YYYY-MM-DD'), '')
		 FROM taxpayer_status_request
		 WHERE taxpayer = $1 AND effective_date IS NOT NULL
		 ORDER BY decided_at DESC NULLS LAST, created_at DESC, reference DESC
		 LIMIT 1`, taxpayerRef,
	).Scan(&effective)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("load terminal effective date: %w", err)
	}
	return effective, nil
}
