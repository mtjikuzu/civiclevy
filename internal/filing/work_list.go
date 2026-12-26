package filing

import (
	"context"
	"errors"
	"fmt"
	"sort"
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

	// WorkKindHandoff is the work list kind for refused and stalled handoffs.
	WorkKindHandoff = "handoff"
	// WorkKindReviewFlag is the work list kind for flagged subjects.
	WorkKindReviewFlag = "review_flag"
	// WorkKindPaperReallocation is the work list kind for paper batches
	// awaiting reallocation after every eligible officer was excluded.
	WorkKindPaperReallocation = "paper_reallocation"

	workSubjectLiabilityHandoff = "liability_handoff"
	workSubjectPaperBatch       = "paper_batch"
	workHandoffReasonStalled    = "stalled"
	workPaperReasonReallocation = "pending_reallocation"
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
 LEFT JOIN tax_return tr ON r.subject_kind = $5 AND r.kind = $6 AND tr.reference = r.subject_reference
 JOIN obligation o ON o.reference = COALESCE(tr.obligation, r.subject_reference)
 JOIN registration_view rv ON rv.registration_reference = o.registration_reference
 WHERE r.state = $1 AND (r.subject_kind = $2 OR tr.reference IS NOT NULL) AND ($4 = '' OR r.kind = $4)
 ORDER BY h.recorded_at ASC, r.reference ASC`

// ListWork returns the open requests, refused or stalled handoffs and flagged
// obligations and returns visible to actor in their office and segment,
// optionally narrowed to one configured request kind or a non-request work
// kind. A request the actor proposed or contributed to is listed and marked
// not theirs to decide.
func (s *RequestService) ListWork(ctx context.Context, actor auth.Principal,
	kind string,
) ([]WorkItem, error) {
	if err := requireDecisionActor(actor); err != nil {
		return nil, err
	}
	if err := s.validateWorkList(kind); err != nil {
		return nil, err
	}
	items, err := s.collectWork(ctx, actor, kind, s.listWorkNow())
	if err != nil {
		return nil, err
	}
	sortWorkItems(items)
	return items, nil
}

func (s *RequestService) validateWorkList(kind string) error {
	if s == nil || s.store == nil {
		return errors.New("filing store unavailable")
	}
	if s.pack == nil {
		return errors.New("filing pack unavailable")
	}
	return validateWorkKind(s.pack, kind)
}

func (s *RequestService) listWorkNow() time.Time {
	if s.clock == nil {
		return clock.RealClock{}.Now().UTC()
	}
	return s.clock.Now().UTC()
}

func (s *RequestService) collectWork(ctx context.Context, actor auth.Principal,
	kind string, now time.Time,
) ([]WorkItem, error) {
	items := make([]WorkItem, 0)
	if kind == "" || configuredWorkKind(s.pack, kind) {
		requests, err := s.listRequestWork(ctx, actor, kind, now)
		if err != nil {
			return nil, err
		}
		items = append(items, requests...)
	}
	return s.appendOptionalWork(ctx, actor, kind, now, items)
}

func (s *RequestService) appendOptionalWork(ctx context.Context, actor auth.Principal,
	kind string, now time.Time, items []WorkItem,
) ([]WorkItem, error) {
	if kind == "" || kind == WorkKindHandoff {
		handoffs, err := s.listHandoffWork(ctx, actor, now)
		if err != nil {
			return nil, err
		}
		items = append(items, handoffs...)
	}
	if kind == "" || kind == WorkKindReviewFlag {
		flagged, err := s.listReviewFlagWork(ctx, actor, now)
		if err != nil {
			return nil, err
		}
		items = append(items, flagged...)
	}
	if kind == "" || kind == WorkKindPaperReallocation {
		papers, err := s.listPaperReallocationWork(ctx, actor)
		if err != nil {
			return nil, err
		}
		items = append(items, papers...)
	}
	return items, nil
}

func sortWorkItems(items []WorkItem) {
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].AgeDays != items[j].AgeDays {
			return items[i].AgeDays > items[j].AgeDays
		}
		return items[i].Reference < items[j].Reference
	})
}

func (s *RequestService) listRequestWork(ctx context.Context,
	actor auth.Principal, kind string, now time.Time,
) ([]WorkItem, error) {
	rows, err := loadWorkRequestRows(ctx, s.store, string(actor.ID), kind)
	if err != nil {
		return nil, err
	}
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
	if kind == "" || kind == WorkKindHandoff || kind == WorkKindReviewFlag ||
		kind == WorkKindPaperReallocation {
		return nil
	}
	if configuredWorkKind(pack, kind) {
		return nil
	}
	return &RequestValidationError{Issues: []RequestIssue{{
		Pointer: workPointerKind, Reason: workReasonNotAChoice,
		Detail: "kind is not a configured filing request kind or work kind",
	}}}
}

func configuredWorkKind(pack *countrypack.Pack, kind string) bool {
	_, configured := pack.Filing.Approvals[kind]
	return configured
}

type workHandoffRow struct {
	reference     string
	state         string
	refusalReason string
	office        string
	segment       string
	revision      int
	requestedAt   time.Time
}

const workHandoffQuery = `SELECT h.reference, h.state, h.refusal_reason, h.revision,
        h.requested_at, COALESCE(rv.office, ''), COALESCE(rv.segment, '')
 FROM liability_handoff h
 LEFT JOIN registration_view rv
   ON rv.registration_reference = h.registration_reference
 WHERE h.state IN ($1, $2)
 ORDER BY h.requested_at ASC, h.reference ASC`

func (s *RequestService) listHandoffWork(ctx context.Context,
	actor auth.Principal, now time.Time,
) ([]WorkItem, error) {
	rows, err := s.store.Query(ctx, workHandoffQuery,
		HandoffStateRequested, HandoffStateRefused)
	if err != nil {
		return nil, fmt.Errorf("list filing work handoffs: %w", err)
	}
	defer rows.Close()
	items := make([]WorkItem, 0)
	for rows.Next() {
		var row workHandoffRow
		if err := rows.Scan(&row.reference, &row.state, &row.refusalReason,
			&row.revision, &row.requestedAt, &row.office, &row.segment); err != nil {
			return nil, fmt.Errorf("scan filing work handoff: %w", err)
		}
		row.requestedAt = row.requestedAt.UTC()
		item, include, err := buildHandoffWorkItem(actor, row, now, s.pack)
		if err != nil {
			return nil, err
		}
		if include {
			items = append(items, item)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate filing work handoffs: %w", err)
	}
	return items, nil
}

func buildHandoffWorkItem(actor auth.Principal, row workHandoffRow,
	now time.Time, pack *countrypack.Pack,
) (WorkItem, bool, error) {
	if !StaffScopeAllows(actor, Assignment{
		Office: row.office, Segment: row.segment,
	}, pack) {
		return WorkItem{}, false, nil
	}
	age, err := workAgeDays(now, row.requestedAt, pack)
	if err != nil {
		return WorkItem{}, false, err
	}
	stalled := row.state == HandoffStateRequested
	if stalled && age <= pack.Filing.Handoffs.StalledAfterDays {
		return WorkItem{}, false, nil
	}
	reason := row.refusalReason
	if stalled {
		reason = workHandoffReasonStalled
	}
	return WorkItem{
		Reference: row.reference, Kind: WorkKindHandoff,
		SubjectKind: workSubjectLiabilityHandoff, SubjectReference: row.reference,
		SubjectRevision: row.revision, AgeDays: age, Office: row.office,
		MayDecide: !stalled && actor.HasRole(auth.RoleSupervisor),
		Reason:    reason,
	}, true, nil
}

type workFlagRow struct {
	reference string
	flag      string
	office    string
	segment   string
	revision  int
	flaggedAt *time.Time
}

const (
	workFlaggedObligationQuery = `SELECT o.reference, o.review_flag, o.revision,
        o.review_flagged_at, COALESCE(rv.office, ''), COALESCE(rv.segment, '')
 FROM obligation o
 LEFT JOIN registration_view rv
   ON rv.registration_reference = o.registration_reference
 WHERE o.review_flag <> ''
 ORDER BY o.reference ASC`
	workFlaggedReturnQuery = `SELECT tr.reference, tr.review_flag, tr.revision,
        tr.review_flagged_at, COALESCE(rv.office, ''), COALESCE(rv.segment, '')
 FROM tax_return tr
 LEFT JOIN registration_view rv
   ON rv.registration_reference = tr.registration_reference
 WHERE tr.review_flag <> ''
 ORDER BY tr.reference ASC`
)

func (s *RequestService) listReviewFlagWork(ctx context.Context,
	actor auth.Principal, now time.Time,
) ([]WorkItem, error) {
	obligations, err := s.listFlaggedSubjects(ctx, actor, now,
		workFlaggedObligationQuery, ReviewClearanceSubjectObligation)
	if err != nil {
		return nil, err
	}
	returns, err := s.listFlaggedSubjects(ctx, actor, now,
		workFlaggedReturnQuery, ReviewClearanceSubjectReturn)
	if err != nil {
		return nil, err
	}
	return append(obligations, returns...), nil
}

func (s *RequestService) listFlaggedSubjects(ctx context.Context,
	actor auth.Principal, now time.Time, query, subjectKind string,
) ([]WorkItem, error) {
	rows, err := s.store.Query(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("list filing work %s review flags: %w", subjectKind, err)
	}
	defer rows.Close()
	items := make([]WorkItem, 0)
	for rows.Next() {
		var row workFlagRow
		if err := rows.Scan(&row.reference, &row.flag, &row.revision,
			&row.flaggedAt, &row.office, &row.segment); err != nil {
			return nil, fmt.Errorf("scan filing work %s review flag: %w", subjectKind, err)
		}
		item, include, err := buildFlagWorkItem(actor, row, subjectKind, now, s.pack)
		if err != nil {
			return nil, err
		}
		if include {
			items = append(items, item)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate filing work %s review flags: %w", subjectKind, err)
	}
	return items, nil
}

func buildFlagWorkItem(actor auth.Principal, row workFlagRow, subjectKind string,
	now time.Time, pack *countrypack.Pack,
) (WorkItem, bool, error) {
	if !StaffScopeAllows(actor, Assignment{
		Office: row.office, Segment: row.segment,
	}, pack) {
		return WorkItem{}, false, nil
	}
	age := 0
	if row.flaggedAt != nil {
		var err error
		age, err = workAgeDays(now, row.flaggedAt.UTC(), pack)
		if err != nil {
			return WorkItem{}, false, err
		}
	}
	return WorkItem{
		Reference: row.reference, Kind: WorkKindReviewFlag,
		SubjectKind: subjectKind, SubjectReference: row.reference,
		SubjectRevision: row.revision, AgeDays: age, Office: row.office,
		MayDecide: true, Reason: row.flag,
	}, true, nil
}

type workPaperReallocationRow struct {
	reference string
	office    string
	revision  int
	segments  []string
}

const workPaperReallocationQuery = `SELECT b.reference, b.office, b.revision,
        COALESCE(array_agg(DISTINCT rv.segment) FILTER (WHERE rv.segment IS NOT NULL),
                 '{}'::text[])
 FROM paper_batch b
 LEFT JOIN paper_document d ON d.batch = b.reference
 LEFT JOIN registration_view rv
   ON rv.registration_reference = d.registration_reference
 WHERE b.state = $1
 GROUP BY b.reference, b.office, b.revision
 ORDER BY b.reference ASC`

func (s *RequestService) listPaperReallocationWork(ctx context.Context,
	actor auth.Principal,
) ([]WorkItem, error) {
	if !actor.HasRole(auth.RoleSupervisor) {
		return []WorkItem{}, nil
	}
	rows, err := s.store.Query(ctx, workPaperReallocationQuery, "pending_reallocation")
	if err != nil {
		return nil, fmt.Errorf("list filing work paper reallocations: %w", err)
	}
	defer rows.Close()
	items := make([]WorkItem, 0)
	for rows.Next() {
		var row workPaperReallocationRow
		if err := rows.Scan(&row.reference, &row.office, &row.revision,
			&row.segments); err != nil {
			return nil, fmt.Errorf("scan filing work paper reallocation: %w", err)
		}
		if paperReallocationVisible(actor, row, s.pack) {
			items = append(items, WorkItem{
				Reference: row.reference, Kind: WorkKindPaperReallocation,
				SubjectKind: workSubjectPaperBatch, SubjectReference: row.reference,
				SubjectRevision: row.revision, Office: row.office,
				MayDecide: false, Reason: workPaperReasonReallocation,
			})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate filing work paper reallocations: %w", err)
	}
	return items, nil
}

func paperReallocationVisible(actor auth.Principal, row workPaperReallocationRow,
	pack *countrypack.Pack,
) bool {
	if actor.Office == "" || string(actor.Office) != row.office ||
		!actor.OfficeScoped(actor.Office) {
		return false
	}
	if len(row.segments) == 0 {
		return StaffScopeAllows(actor, Assignment{Office: row.office}, pack)
	}
	for _, segment := range row.segments {
		if !StaffScopeAllows(actor, Assignment{Office: row.office, Segment: segment}, pack) {
			return false
		}
	}
	return true
}

func loadWorkRequestRows(ctx context.Context, q requestQuerier, actorID, kind string,
) ([]workRequestRow, error) {
	rows, err := q.Query(ctx, workListQuery, workRequestStateOpen,
		workSubjectObligation, actorID, kind, RequestSubjectReturn, RequestKindRejectionReview)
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
