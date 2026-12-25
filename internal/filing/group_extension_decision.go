package filing

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type groupMovedMember struct {
	record obligationRecord
	effect extensionEffect
}

type groupDecisionMember struct {
	tin, obligation, eligibility string
}

func decodeGroupExtensionPayload(req Request) (GroupExtensionPayload, error) {
	var payload GroupExtensionPayload
	if err := json.Unmarshal(req.Payload, &payload); err != nil {
		return GroupExtensionPayload{}, fmt.Errorf(
			"decode group extension payload for %s: %w", req.Reference, err)
	}
	return payload, nil
}

func checkGroupDecisionScope(actor auth.Principal, req Request) error {
	office := string(actor.Office)
	if office == "" || !actor.OfficeScoped(actor.Office) ||
		!RequestDecidableBy(req.Office, req.Office, office, true) {
		return domain.NewForbidden(domain.ReasonOfficeScope, groupExtensionPointerOffice,
			"the request is outside the caller's office scope")
	}
	return nil
}

func loadGroupDecisionMembers(ctx context.Context, tx pgx.Tx,
	requestRef string,
) ([]groupDecisionMember, error) {
	rows, err := tx.Query(ctx,
		`SELECT tin, obligation, eligibility
		 FROM group_extension_member WHERE request = $1 ORDER BY id`, requestRef)
	if err != nil {
		return nil, fmt.Errorf("load group extension members for %s: %w", requestRef, err)
	}
	defer rows.Close()
	var members []groupDecisionMember
	for rows.Next() {
		var member groupDecisionMember
		if err := rows.Scan(&member.tin, &member.obligation, &member.eligibility); err != nil {
			return nil, fmt.Errorf("scan group extension member for %s: %w", requestRef, err)
		}
		members = append(members, member)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate group extension members for %s: %w", requestRef, err)
	}
	return members, nil
}

func (s *RequestService) applyGroupExtensionApproval(ctx context.Context, tx pgx.Tx,
	d decisionContext, payload GroupExtensionPayload,
) ([]groupMovedMember, error) {
	if _, err := parseStatutoryDay(payload.NewDueDate); err != nil {
		return nil, fmt.Errorf("invalid proposed due date for %s: %w", d.req.Reference, err)
	}
	members, err := loadGroupDecisionMembers(ctx, tx, d.req.Reference)
	if err != nil {
		return nil, err
	}
	moved := make([]groupMovedMember, 0, len(members))
	for _, member := range members {
		if member.eligibility != GroupEligibilityEligible {
			continue
		}
		movedMember, apply, err := s.applyGroupMember(ctx, tx, d, member, payload.NewDueDate)
		if err != nil {
			return nil, err
		}
		if apply {
			moved = append(moved, movedMember)
		}
	}
	return moved, nil
}

func (s *RequestService) applyGroupMember(ctx context.Context, tx pgx.Tx,
	d decisionContext, member groupDecisionMember, newDue string,
) (groupMovedMember, bool, error) {
	record, found, err := loadObligationForRequest(ctx, tx, member.obligation)
	if err != nil {
		return groupMovedMember{}, false, err
	}
	if !found {
		return groupMovedMember{}, false, s.skipGroupMember(ctx, tx, d.req.Reference,
			member.tin, GroupReasonNoObligation)
	}
	if reason := s.groupMemberIneligibleReason(d.actor, record); reason != "" {
		return groupMovedMember{}, false, s.skipGroupMember(ctx, tx, d.req.Reference,
			member.tin, reason)
	}
	memberDecision := d
	memberDecision.record = record
	effect, err := applyExtensionApproval(ctx, tx, memberDecision, ExtensionPayload{
		CurrentDueDate:  record.EffectiveDueDate,
		ProposedDueDate: newDue,
	})
	if err != nil {
		return groupMovedMember{}, false, err
	}
	return groupMovedMember{record: record, effect: effect}, true, nil
}

func (s *RequestService) groupMemberIneligibleReason(actor auth.Principal,
	record obligationRecord,
) string {
	if !StaffScopeAllows(actor, Assignment{
		Office: record.Office, Segment: record.Segment,
	}, s.pack) {
		return GroupReasonOutsideScope
	}
	if record.State == obligationStateFiled || record.FiledReturn != "" {
		return GroupReasonAlreadyFiled
	}
	if record.State == obligationStateCancelled || record.State == obligationStateWaived {
		return GroupReasonCancelled
	}
	if groupExtensionUsedForRecord(record) >= s.pack.Filing.Extensions.MaxPerObligation {
		return GroupReasonExtensionLimit
	}
	return ""
}

func groupExtensionUsedForRecord(record obligationRecord) int {
	if record.ExtensionsUsed == 0 && record.ExtendedDueDate != "" {
		return 1
	}
	return record.ExtensionsUsed
}

func (s *RequestService) skipGroupMember(ctx context.Context, tx pgx.Tx,
	requestRef, tin, reason string,
) error {
	tag, err := tx.Exec(ctx,
		`UPDATE group_extension_member
		 SET eligibility = $3, reason = $4, new_due_date = ''
		 WHERE request = $1 AND tin = $2`,
		requestRef, tin, GroupEligibilityIneligible, reason)
	if err != nil {
		return fmt.Errorf("record skipped group member %s for %s: %w", tin, requestRef, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("record skipped group member %s for %s: member row not found",
			tin, requestRef)
	}
	return nil
}

func (s *RequestService) publishGroupExtensionApproved(ctx context.Context, tx pgx.Tx,
	d decisionContext, moved []groupMovedMember, reason string,
) error {
	for _, member := range moved {
		memberDecision := d
		memberDecision.record = member.record
		if err := publishExtensionDecision(ctx, tx, memberDecision, decisionEvent{
			decision: RequestStateApproved, reason: reason,
			previous: member.effect.previousDue, next: member.effect.newDue,
		}); err != nil {
			return err
		}
	}
	return nil
}

func (s *RequestService) publishGroupExtensionDecision(ctx context.Context, tx pgx.Tx,
	d decisionContext, ev decisionEvent,
) error {
	rows, err := tx.Query(ctx,
		`SELECT tin, obligation FROM group_extension_member
		 WHERE request = $1 AND eligibility = $2 ORDER BY id`,
		d.req.Reference, GroupEligibilityEligible)
	if err != nil {
		return fmt.Errorf("load group extension decision members for %s: %w", d.req.Reference, err)
	}
	var members []groupDecisionMember
	for rows.Next() {
		var member groupDecisionMember
		if err := rows.Scan(&member.tin, &member.obligation); err != nil {
			rows.Close()
			return fmt.Errorf("scan group extension decision member for %s: %w", d.req.Reference, err)
		}
		members = append(members, member)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("iterate group extension decision members for %s: %w", d.req.Reference, err)
	}
	rows.Close()
	for _, member := range members {
		if member.obligation == "" {
			continue
		}
		record, found, err := loadObligationForRequest(ctx, tx, member.obligation)
		if err != nil {
			return err
		}
		if !found {
			continue
		}
		memberDecision := d
		memberDecision.record = record
		if err := publishExtensionDecision(ctx, tx, memberDecision, ev); err != nil {
			return err
		}
	}
	return nil
}
