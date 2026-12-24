package filing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	groupExtensionPointerOffice = "/office"
	groupExtensionPointerRoles  = "/roles"
	groupExtensionReasonInvalid = "invalid_tin"
)

type groupMemberRegistration struct {
	registration string
	office       string
	segment      string
}

type groupMemberObligation struct {
	reference       string
	state           string
	filedReturn     string
	effectiveDue    string
	extendedDue     string
	extensionRows   int
	approvedRequest int
}

// CreateGroupExtensionRequest records a group extension proposal and each
// member's eligibility. It never moves an obligation or publishes an event.
func (s *RequestService) CreateGroupExtensionRequest(ctx context.Context, actor auth.Principal,
	in GroupExtensionRequestInput,
) (RequestView, error) {
	if err := requireGroupOfficer(actor); err != nil {
		return RequestView{}, err
	}
	if err := requireGroupOfficerOffice(actor); err != nil {
		return RequestView{}, err
	}
	if err := s.validateGroupExtension(); err != nil {
		return RequestView{}, err
	}
	normalized, err := validateGroupExtensionInput(in, s.pack)
	if err != nil {
		return RequestView{}, err
	}
	now := s.clock.Now().UTC()
	var out RequestView
	err = s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		members, err := s.groupExtensionMembers(ctx, tx, actor, normalized)
		if err != nil {
			return err
		}
		view, err := s.insertGroupExtensionRequest(ctx, tx, actor, normalized, members, now)
		if err != nil {
			return err
		}
		out = view
		return nil
	})
	if err != nil {
		return RequestView{}, err
	}
	return out, nil
}

// ListGroupExtensionMembers returns the recorded proposal eligibility of every
// member of a group extension request.
func (s *RequestService) ListGroupExtensionMembers(ctx context.Context, actor auth.Principal,
	ref string,
) ([]GroupExtensionMemberView, error) {
	if err := requireGroupOfficer(actor); err != nil {
		return nil, err
	}
	if err := requireGroupOfficerOffice(actor); err != nil {
		return nil, err
	}
	if s == nil || s.store == nil {
		return nil, errors.New("filing store unavailable")
	}
	req, found, err := loadRequest(ctx, s.store, ref, false)
	if err != nil {
		return nil, err
	}
	if !found || req.Kind != RequestKindGroupExtension {
		return nil, domain.ErrNotFound
	}
	if !RequestInOfficeScope(req.Office, req.Office, string(actor.Office), true) {
		return nil, domain.NewForbidden(domain.ReasonOfficeScope, groupExtensionPointerOffice,
			"the group extension request is outside the caller's office scope")
	}
	rows, err := s.store.Query(ctx,
		`SELECT tin, obligation, eligibility, reason, previous_due_date, new_due_date
		 FROM group_extension_member WHERE request = $1 ORDER BY id`, ref)
	if err != nil {
		return nil, fmt.Errorf("list group extension members for %s: %w", ref, err)
	}
	defer rows.Close()
	out := make([]GroupExtensionMemberView, 0)
	for rows.Next() {
		var member GroupExtensionMemberView
		if err := rows.Scan(&member.Tin, &member.Obligation, &member.Eligibility,
			&member.Reason, &member.PreviousDueDate, &member.NewDueDate); err != nil {
			return nil, fmt.Errorf("scan group extension member for %s: %w", ref, err)
		}
		out = append(out, member)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate group extension members for %s: %w", ref, err)
	}
	return out, nil
}

func requireGroupOfficer(actor auth.Principal) error {
	if actor.ID == "" || !actor.HasAnyRole(decisionStaffRoles...) {
		return domain.NewForbidden(domain.ReasonRoleMissing, groupExtensionPointerRoles,
			"caller lacks a role that may propose or read group extensions")
	}
	return nil
}

func requireGroupOfficerOffice(actor auth.Principal) error {
	if actor.Office == "" || !actor.OfficeScoped(actor.Office) {
		return domain.NewForbidden(domain.ReasonOfficeScope, groupExtensionPointerOffice,
			"principal has no assigned active office")
	}
	return nil
}

func (s *RequestService) validateGroupExtension() error {
	if s == nil || s.store == nil {
		return errors.New("filing store unavailable")
	}
	if s.pack == nil {
		return errors.New("filing pack unavailable")
	}
	if s.pack.Filing.Extensions.GroupMaxMembers <= 0 {
		return errors.New("filing group extensions are not configured")
	}
	return nil
}

func (s *RequestService) groupExtensionMembers(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, normalized normalizedGroupExtension,
) ([]GroupExtensionMemberRow, error) {
	views, err := loadGroupMemberRegistrations(ctx, tx, normalized.members)
	if err != nil {
		return nil, err
	}
	issues := unknownGroupMemberIssues(normalized.members, views)
	if len(issues) > 0 {
		return nil, &RequestValidationError{Issues: issues}
	}
	obligations, err := loadGroupMemberObligations(ctx, tx, views, normalized)
	if err != nil {
		return nil, err
	}
	rows := make([]GroupExtensionMemberRow, 0, len(normalized.members))
	for _, tin := range normalized.members {
		rows = append(rows, classifyGroupMember(actor, s.pack, tin,
			normalized, views[tin], obligations))
	}
	return rows, nil
}

func loadGroupMemberRegistrations(ctx context.Context, tx pgx.Tx,
	tins []string,
) (map[string][]groupMemberRegistration, error) {
	rows, err := tx.Query(ctx,
		`SELECT tin, registration_reference, office, segment
		 FROM registration_view WHERE tin = ANY($1)
		 ORDER BY tin, registration_reference`, tins)
	if err != nil {
		return nil, fmt.Errorf("load registration views for group members: %w", err)
	}
	defer rows.Close()
	views := make(map[string][]groupMemberRegistration, len(tins))
	for rows.Next() {
		var tin string
		var view groupMemberRegistration
		if err := rows.Scan(&tin, &view.registration, &view.office, &view.segment); err != nil {
			return nil, fmt.Errorf("scan registration view for group member: %w", err)
		}
		views[tin] = append(views[tin], view)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate registration views for group members: %w", err)
	}
	return views, nil
}

func unknownGroupMemberIssues(tins []string,
	views map[string][]groupMemberRegistration,
) []RequestIssue {
	var issues []RequestIssue
	for index, tin := range tins {
		if len(views[tin]) > 0 {
			continue
		}
		issues = append(issues, RequestIssue{
			Pointer: fmt.Sprintf("/members/%d/tin", index),
			Reason:  groupExtensionReasonInvalid,
			Detail:  "member TIN is unknown to Filing",
		})
	}
	return issues
}

func loadGroupMemberObligations(ctx context.Context, tx pgx.Tx,
	views map[string][]groupMemberRegistration, normalized normalizedGroupExtension,
) (map[string]groupMemberObligation, error) {
	var registrations []string
	for _, entries := range views {
		for _, view := range entries {
			registrations = append(registrations, view.registration)
		}
	}
	rows, err := tx.Query(ctx,
		`SELECT o.registration_reference, o.reference, o.state, o.filed_return,
		        o.effective_due_date, o.extended_due_date,
		        (SELECT count(*) FROM obligation_extension oe
		          WHERE oe.obligation = o.reference),
		        (SELECT count(*) FROM request r
		          WHERE r.kind = $4 AND r.subject_kind = $5
		            AND r.subject_reference = o.reference AND r.state = $6)
		 FROM obligation o
		 WHERE o.registration_reference = ANY($1)
		   AND o.return_type = $2 AND o.period_start = $3
		 ORDER BY o.registration_reference`,
		registrations, normalized.returnType, normalized.periodStart,
		RequestKindExtension, RequestSubjectObligation, RequestStateApproved)
	if err != nil {
		return nil, fmt.Errorf("load obligations for group members: %w", err)
	}
	defer rows.Close()
	byRegistration := make(map[string]groupMemberObligation, len(registrations))
	for rows.Next() {
		var registration string
		var ob groupMemberObligation
		if err := rows.Scan(&registration, &ob.reference, &ob.state, &ob.filedReturn,
			&ob.effectiveDue, &ob.extendedDue, &ob.extensionRows, &ob.approvedRequest); err != nil {
			return nil, fmt.Errorf("scan obligation for group member: %w", err)
		}
		byRegistration[registration] = ob
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate obligations for group members: %w", err)
	}
	return byRegistration, nil
}

func classifyGroupMember(actor auth.Principal, pack *countrypack.Pack,
	tin string, normalized normalizedGroupExtension,
	views []groupMemberRegistration, obligations map[string]groupMemberObligation,
) GroupExtensionMemberRow {
	row := GroupExtensionMemberRow{Tin: tin, Eligibility: GroupEligibilityIneligible}
	var chosen groupMemberObligation
	foundObligation := false
	foundInScope := false
	for _, view := range views {
		ob, matched := obligations[view.registration]
		if matched {
			foundObligation = true
		}
		if !groupMemberViewInScope(actor, pack, view) {
			continue
		}
		if matched {
			chosen = ob
			foundInScope = true
			break
		}
	}
	if !foundInScope {
		if foundObligation {
			row.Reason = GroupReasonOutsideScope
			return row
		}
		if groupMemberAnyViewInScope(actor, pack, views) {
			row.Reason = GroupReasonNoObligation
			return row
		}
		row.Reason = GroupReasonOutsideScope
		return row
	}
	row.Obligation = chosen.reference
	row.PreviousDueDate = chosen.effectiveDue
	switch {
	case chosen.state == obligationStateFiled || chosen.filedReturn != "":
		row.Reason = GroupReasonAlreadyFiled
	case chosen.state == obligationStateCancelled || chosen.state == obligationStateWaived:
		row.Reason = GroupReasonCancelled
	case groupExtensionUsed(chosen) >= pack.Filing.Extensions.MaxPerObligation:
		row.Reason = GroupReasonExtensionLimit
	default:
		row.Eligibility = GroupEligibilityEligible
		row.NewDueDate = normalized.newDueDate
	}
	return row
}

func groupMemberViewInScope(actor auth.Principal, pack *countrypack.Pack,
	view groupMemberRegistration,
) bool {
	return StaffScopeAllows(actor, Assignment{Office: view.office, Segment: view.segment}, pack)
}

func groupMemberAnyViewInScope(actor auth.Principal, pack *countrypack.Pack,
	views []groupMemberRegistration,
) bool {
	for _, view := range views {
		if groupMemberViewInScope(actor, pack, view) {
			return true
		}
	}
	return false
}

func groupExtensionUsed(ob groupMemberObligation) int {
	used := max(ob.extensionRows, ob.approvedRequest)
	if used == 0 && ob.extendedDue != "" {
		return 1
	}
	return used
}

func (s *RequestService) insertGroupExtensionRequest(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, normalized normalizedGroupExtension,
	members []GroupExtensionMemberRow, now time.Time,
) (RequestView, error) {
	payload, err := json.Marshal(GroupExtensionPayload{
		ReturnType: normalized.returnType, PeriodStart: normalized.periodStart,
		NewDueDate: normalized.newDueDate,
	})
	if err != nil {
		return RequestView{}, fmt.Errorf("encode group extension payload: %w", err)
	}
	schedule, err := pinFilingApproval(s.pack, RequestKindGroupExtension)
	if err != nil {
		return RequestView{}, fmt.Errorf("pin group extension approval chain: %w", err)
	}
	reference := newRequestReference()
	req := Request{
		Reference: reference, Kind: RequestKindGroupExtension,
		SubjectKind: RequestSubjectGroupExtension, SubjectReference: reference,
		SubjectRevision: 1, State: RequestStateProposed,
		ProposedBy: string(actor.ID), Office: string(actor.Office),
		Payload: payload, Schedule: schedule, Reason: normalized.reason, Revision: 1,
	}
	if err := insertRequest(ctx, tx, req); err != nil {
		return RequestView{}, err
	}
	if err := appendRequestHistory(ctx, tx, requestHistoryInsert{
		request: reference, sequence: 1, toState: RequestStateProposed,
		cause: requestCauseProposed, actor: string(actor.ID), at: now,
	}); err != nil {
		return RequestView{}, err
	}
	if err := insertGroupExtensionMembers(ctx, tx, reference, members); err != nil {
		return RequestView{}, err
	}
	history, err := loadRequestHistory(ctx, tx, reference)
	if err != nil {
		return RequestView{}, err
	}
	return buildRequestView(req, history)
}

func insertGroupExtensionMembers(ctx context.Context, tx pgx.Tx,
	requestRef string, members []GroupExtensionMemberRow,
) error {
	for _, member := range members {
		if _, err := tx.Exec(ctx,
			`INSERT INTO group_extension_member
			 (request, tin, obligation, eligibility, reason, previous_due_date, new_due_date)
			 VALUES ($1, $2, $3, $4, $5, $6, $7)`,
			requestRef, member.Tin, member.Obligation, member.Eligibility, member.Reason,
			member.PreviousDueDate, member.NewDueDate); err != nil {
			return fmt.Errorf("insert group extension member %s for %s: %w",
				member.Tin, requestRef, err)
		}
	}
	return nil
}
