package filing

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	workPointerKind       = "/kind"
	workReasonNotAChoice  = "not_a_choice"
	workRequestStateOpen  = RequestStateProposed
	workSubjectObligation = RequestSubjectObligation
)

// WorkItem is one open filing request on an officer's work list.
type WorkItem struct {
	Reference        string `json:"reference"`
	Kind             string `json:"kind"`
	SubjectKind      string `json:"subject_kind"`
	SubjectReference string `json:"subject_reference"`
	SubjectRevision  int    `json:"subject_revision"`
	AgeDays          int    `json:"age_days"`
	ProposedBy       string `json:"proposed_by"`
	Office           string `json:"office"`
	MayDecide        bool   `json:"may_decide"`
	Reason           string `json:"reason,omitempty"`
}

type workRequestRow struct {
	req            Request
	proposedAt     time.Time
	subjectOffice  string
	subjectSegment string
	contributor    bool
}

const workListQuery = `SELECT r.reference, r.kind, r.subject_kind, r.subject_reference,
        r.subject_revision, r.state, r.proposed_by, r.office, r.payload, r.schedule,
        r.reason, r.revision, r.vote_round, h.recorded_at, rv.office, rv.segment,
        EXISTS (SELECT 1 FROM request_contributor c
                WHERE c.request = r.reference AND c.principal = $3)
 FROM request r
 JOIN request_history h ON h.request = r.reference AND h.sequence = 1
 JOIN obligation o ON o.reference = r.subject_reference
 JOIN registration_view rv ON rv.registration_reference = o.registration_reference
 WHERE r.state = $1 AND r.subject_kind = $2 AND ($4 = '' OR r.kind = $4)
 ORDER BY h.recorded_at ASC, r.reference ASC`

// ListWork returns the open requests visible to actor in their office and
// segment, optionally narrowed to one configured request kind. A request the
// actor proposed or contributed to is listed and marked not theirs to decide.
func (s *RequestService) ListWork(ctx context.Context, actor auth.Principal,
	kind string,
) ([]WorkItem, error) {
	if err := requireDecisionActor(actor); err != nil {
		return nil, err
	}
	if s == nil || s.store == nil {
		return nil, errors.New("filing store unavailable")
	}
	if s.pack == nil {
		return nil, errors.New("filing pack unavailable")
	}
	if err := validateWorkKind(s.pack, kind); err != nil {
		return nil, err
	}
	rows, err := loadWorkRequestRows(ctx, s.store, string(actor.ID), kind)
	if err != nil {
		return nil, err
	}
	clockSource := s.clock
	if clockSource == nil {
		clockSource = clock.RealClock{}
	}
	now := clockSource.Now().UTC()
	visible := make([]workRequestRow, 0, len(rows))
	refs := make([]string, 0, len(rows))
	for _, row := range rows {
		if workRequestVisible(actor, row, s.pack) {
			visible = append(visible, row)
			refs = append(refs, row.req.Reference)
		}
	}
	votes, err := loadWorkVotes(ctx, s.store, refs)
	if err != nil {
		return nil, err
	}
	items := make([]WorkItem, 0, len(visible))
	for _, row := range visible {
		item, err := buildWorkItem(actor, row, votes[row.req.Reference], now, s.pack)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, nil
}

func validateWorkKind(pack *countrypack.Pack, kind string) error {
	if kind == "" {
		return nil
	}
	if _, configured := pack.Filing.Approvals[kind]; configured {
		return nil
	}
	return &RequestValidationError{Issues: []RequestIssue{{
		Pointer: workPointerKind, Reason: workReasonNotAChoice,
		Detail: "kind is not a configured filing request kind",
	}}}
}

func loadWorkRequestRows(ctx context.Context, q requestQuerier, actorID, kind string,
) ([]workRequestRow, error) {
	rows, err := q.Query(ctx, workListQuery, workRequestStateOpen,
		workSubjectObligation, actorID, kind)
	if err != nil {
		return nil, fmt.Errorf("list filing work requests: %w", err)
	}
	defer rows.Close()
	var out []workRequestRow
	for rows.Next() {
		var row workRequestRow
		req := &row.req
		if err := rows.Scan(&req.Reference, &req.Kind, &req.SubjectKind,
			&req.SubjectReference, &req.SubjectRevision, &req.State,
			&req.ProposedBy, &req.Office, &req.Payload, &req.Schedule,
			&req.Reason, &req.Revision, &req.VoteRound, &row.proposedAt, &row.subjectOffice,
			&row.subjectSegment, &row.contributor); err != nil {
			return nil, fmt.Errorf("scan filing work request: %w", err)
		}
		row.proposedAt = row.proposedAt.UTC()
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate filing work requests: %w", err)
	}
	return out, nil
}

func workRequestVisible(actor auth.Principal, row workRequestRow,
	pack *countrypack.Pack,
) bool {
	return RequestInOfficeScope(row.req.Office, row.subjectOffice,
		string(actor.Office), true) &&
		StaffScopeAllows(actor, Assignment{
			Office: string(actor.Office), Segment: row.subjectSegment,
		}, pack)
}

func workScopeAllows(actor auth.Principal, row workRequestRow,
	pack *countrypack.Pack,
) bool {
	return actor.OfficeScoped(actor.Office) &&
		RequestDecidableBy(row.req.Office, row.subjectOffice,
			string(actor.Office), true) &&
		StaffScopeAllows(actor, Assignment{
			Office: string(actor.Office), Segment: row.subjectSegment,
		}, pack)
}

func loadWorkVotes(ctx context.Context, q requestQuerier,
	refs []string,
) (map[string][]storedVote, error) {
	out := make(map[string][]storedVote, len(refs))
	if len(refs) == 0 {
		return out, nil
	}
	rows, err := q.Query(ctx,
		`SELECT v.request, v.level, v.voter, v.decision, v.reason
		 FROM request_vote v JOIN request r ON r.reference = v.request
		 WHERE v.request = ANY($1) AND v.vote_round = r.vote_round ORDER BY v.id`, refs)
	if err != nil {
		return nil, fmt.Errorf("list filing work votes: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var ref string
		var vote storedVote
		if err := rows.Scan(&ref, &vote.level, &vote.voter, &vote.decision,
			&vote.reason); err != nil {
			return nil, fmt.Errorf("scan filing work vote: %w", err)
		}
		out[ref] = append(out[ref], vote)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate filing work votes: %w", err)
	}
	return out, nil
}

func buildWorkItem(actor auth.Principal, row workRequestRow, votes []storedVote,
	now time.Time, pack *countrypack.Pack,
) (WorkItem, error) {
	age, err := workAgeDays(now, row.proposedAt, pack)
	if err != nil {
		return WorkItem{}, err
	}
	mayDecide, reason, err := workMayDecide(actor, row, votes, pack)
	if err != nil {
		return WorkItem{}, err
	}
	return WorkItem{
		Reference: row.req.Reference, Kind: row.req.Kind,
		SubjectKind: row.req.SubjectKind, SubjectReference: row.req.SubjectReference,
		SubjectRevision: row.req.SubjectRevision, AgeDays: age,
		ProposedBy: row.req.ProposedBy, Office: row.req.Office,
		MayDecide: mayDecide, Reason: reason,
	}, nil
}

func workAgeDays(now, proposedAt time.Time, pack *countrypack.Pack) (int, error) {
	nowDay, err := pack.LocalDay(now)
	if err != nil {
		return 0, fmt.Errorf("work list local day: %w", err)
	}
	proposedDay, err := pack.LocalDay(proposedAt)
	if err != nil {
		return 0, fmt.Errorf("work list proposed day: %w", err)
	}
	nowDate, err := parseStatutoryDay(nowDay)
	if err != nil {
		return 0, err
	}
	proposedDate, err := parseStatutoryDay(proposedDay)
	if err != nil {
		return 0, err
	}
	days := int(nowDate.Sub(proposedDate) / (24 * time.Hour))
	if days < 0 {
		return 0, nil
	}
	return days, nil
}

func workMayDecide(actor auth.Principal, row workRequestRow, votes []storedVote,
	pack *countrypack.Pack,
) (bool, string, error) {
	if row.req.ProposedBy == string(actor.ID) || row.contributor {
		return false, string(domain.ReasonSeparationOfDuties), nil
	}
	if !workScopeAllows(actor, row, pack) {
		return false, string(domain.ReasonOfficeScope), nil
	}
	review, err := loadPinnedApproval(row.req, pack)
	if err != nil {
		return false, "", err
	}
	review.Maker = domain.PrincipalID(row.req.ProposedBy)
	review.Contributors = []domain.PrincipalID{}
	existing, err := approvalVotes(review.Schedule.Chain, votes)
	if err != nil {
		return false, "", fmt.Errorf("load votes for %s: %w", row.req.Reference, err)
	}
	progress, err := review.Evaluate(existing)
	if err != nil {
		return false, "", fmt.Errorf("evaluate approval chain for %s: %w",
			row.req.Reference, err)
	}
	if progress.Complete {
		return false, string(domain.ReasonInvalidState), nil
	}
	if !actor.HasRole(auth.Role(progress.NextRole)) {
		return false, string(domain.ReasonRoleMissing), nil
	}
	for _, vote := range votes {
		if vote.voter == string(actor.ID) {
			return false, string(domain.ReasonInvalidState), nil
		}
	}
	return true, "", nil
}
