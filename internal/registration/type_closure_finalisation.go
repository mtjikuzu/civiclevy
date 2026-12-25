package registration

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/credential"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// typeClosureArchiveMetadata builds the history metadata carried by a single
// type closure: the effective closure date and read-only retention window.
func (s *Service) typeClosureArchiveMetadata(effectiveDate string, data typeActionContext) (int, string, map[string]any) {
	years, until, metadata := s.terminalDeregistrationMetadata(effectiveDate)
	metadata["registration"] = data.reg.Reference
	metadata["tax_type"] = data.reg.Type
	return years, until, metadata
}

// archiveTypeRegistrationOnClosure moves only the selected account into its
// read-only retained archive and records the closure effective date in the
// same write, so the state and retention metadata commit atomically.
type typeClosureArchiveInput struct {
	reg            TypeRegistration
	statusReq      TypeStatusRequest
	effectiveDate  string
	reason         string
	retentionYears int
	retentionUntil string
	now            time.Time
}

func archiveTypeRegistrationOnClosure(ctx context.Context, db store.DBTX, in typeClosureArchiveInput) (bool, error) {
	reg, statusReq, effectiveDate := in.reg, in.statusReq, in.effectiveDate
	reason, retentionYears, retentionUntil, now := in.reason, in.retentionYears, in.retentionUntil, in.now
	end, err := parseDay(effectiveDate)
	if err != nil {
		return false, err
	}
	var retentionDay any
	if retentionUntil != "" {
		parsed, parseErr := parseDay(retentionUntil)
		if parseErr != nil {
			return false, parseErr
		}
		retentionDay = parsed
	}
	tag, err := db.Exec(ctx,
		`UPDATE type_registration
		 SET state = 'closed', effective_end = $4, archived_at = $5,
		     terminal_event_date = $4, closure_reason = $6, closure_evidence = $7,
		     closure_request = $8, retention_years = $9, retention_until = $10,
		     updated_at = $5
		 WHERE reference = $1 AND revision = $2 AND state = $3`,
		reg.Reference, reg.Revision, reg.State, end, now.UTC(), reason,
		statusReq.SupportingReference, statusReq.Reference, retentionYears, retentionDay,
	)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// applyTypeClosureApproval commits the single-type closure and its account
// scoped terminal effects atomically.
func (s *Service) applyTypeClosureApproval(ctx context.Context, tx pgx.Tx, action typeClosureActionInput,
	event Event, reason, effectiveDate string) (TypeRegistration, error) {
	actor, requestID, data, statusReq, now := action.actor, action.requestID, action.data, action.statusReq, action.now
	years, until, metadata := s.typeClosureArchiveMetadata(effectiveDate, data)
	changed := append(append([]string{}, event.ChangedFields...),
		"archived_at", "terminal_event_date", "retention_years", "retention_until", "read_only")
	updated, err := archiveTypeRegistrationOnClosure(ctx, tx, typeClosureArchiveInput{
		reg: data.reg, statusReq: statusReq, effectiveDate: effectiveDate, reason: reason,
		retentionYears: years, retentionUntil: until, now: now,
	})
	if err != nil {
		return TypeRegistration{}, err
	}
	if !updated {
		return TypeRegistration{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, "type closure archive changed concurrently"))
	}
	decisionUpdated, err := updateTypeStatusRequestDecision(ctx, tx, statusReq.Reference,
		TypeStatusRequestApproved, string(actor.ID), reason, now)
	if err != nil {
		return TypeRegistration{}, err
	}
	if !decisionUpdated {
		return TypeRegistration{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, detailTypeStatusRequestDecided))
	}
	if err := s.writeHistoryMetadata(ctx, tx, historyInput{target: data.reg.Reference, revision: data.reg.Revision, action: event.Action, actor: actor.ID, office: data.partyInfo.Office, previous: event.PreviousState, next: event.NextState, changed: changed, reason: reason, purpose: taxTypeRegistrationPurpose, channel: channelStaff, requestID: requestID, metadata: metadata, registrationReference: data.reg.Reference, taxpayerReference: data.reg.Taxpayer, effectiveDate: effectiveDate}); err != nil {
		return TypeRegistration{}, err
	}
	if err := s.recordTypeDecision(ctx, tx, typeDecisionInput{reg: data.reg, office: data.partyInfo.Office, action: DecisionClosed, actor: actor.ID, reason: reason, now: now}); err != nil {
		return TypeRegistration{}, err
	}
	if err := s.applyTypeClosureTerminalEffects(ctx, tx, action, reason, effectiveDate); err != nil {
		return TypeRegistration{}, err
	}
	if err := releaseReservationByHolder(ctx, tx, statusReq.Reference); err != nil {
		return TypeRegistration{}, err
	}
	data.reg.State = event.NextState
	data.reg.EffectiveEnd = effectiveDate
	data.reg.Archived = true
	data.reg.ArchivedAt = now.In(time.UTC).Format("2006-01-02T15:04:05Z")
	data.reg.TerminalEventDate = effectiveDate
	data.reg.RetentionYears = years
	data.reg.RetentionUntil = until
	data.reg.ReadOnly = true
	data.reg.UpdatedAt = now
	return data.reg, nil
}

// applyTypeClosureTerminalEffects invalidates only the closed account's
// credentials and queues exactly one notice and one certificate request.
func (s *Service) applyTypeClosureTerminalEffects(ctx context.Context, tx pgx.Tx, action typeClosureActionInput,
	reason, effectiveDate string) error {
	actor, requestID, data, statusReq, now := action.actor, action.requestID, action.data, action.statusReq, action.now
	ctx = api.WithRequestID(auth.WithPrincipal(ctx, actor), requestID)
	if _, err := credential.InvalidateForTaxTypeTx(ctx, tx, data.taxpayer.Reference,
		data.reg.Type, effectiveDate, now); err != nil {
		return err
	}
	recipient := strings.TrimSpace(data.partyInfo.Owner)
	if recipient == "" {
		recipient = strings.TrimSpace(data.taxpayer.Reference)
	}
	notice := outbox.DeregistrationNotice{
		CaseReference: statusReq.Reference,
		Taxpayer:      data.taxpayer.Reference,
		Owner:         data.partyInfo.Owner,
		Recipient:     recipient,
		Kind:          outbox.ActionDeregistrationNotice,
		Registration:  data.reg.Reference,
		TaxType:       data.reg.Type,
		EffectiveDate: effectiveDate,
		Reason:        reason,
		Actor:         string(actor.ID),
		Office:        officeOr(data.partyInfo.Office, fallbackOffice),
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
