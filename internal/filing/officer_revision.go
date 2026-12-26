package filing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Officer revision request kind, pointers and payload fixed by F5c.
const (
	RequestKindOfficerRevision = "officer_revision"
	ReturnKindOfficerRevision  = "officer_revision"

	revisionPointerFields  = "/fields"
	revisionPointerVersion = "/version"
	revisionPointerReturn  = "/return"
)

// OfficerRevisionRequestInput is the body of POST
// /api/v1/returns/{return}/revision-requests.
type OfficerRevisionRequestInput struct {
	Reason    string                     `json:"reason"`
	Fields    map[string]json.RawMessage `json:"fields"`
	Schedules map[string]json.RawMessage `json:"schedules,omitempty"`
}

// OfficerRevisionPayload pins the standing version a revision request was
// proposed against and stores its proposed content.
type OfficerRevisionPayload struct {
	Version         int                `json:"version"`
	VersionRevision int                `json:"version_revision"`
	Content         ReturnDraftContent `json:"content"`
}

type revisionReturnRecord struct {
	reference       string
	standingVersion int
	latestVersionNo int
	revision        int
	office          string
	segment         string
	viewState       string
}

type revisionStandingVersion struct {
	revision          int
	state             string
	channel           string
	definitionCode    string
	definitionVersion int
	content           json.RawMessage
	contentDigest     string
	nilReturn         bool
}

type officerRevisionProposal struct {
	actor     auth.Principal
	returnRef string
	reason    string
	fields    map[string]json.RawMessage
	schedules map[string]json.RawMessage
	now       time.Time
}

// CreateOfficerRevisionRequest proposes changed content for a filed return as
// a request of kind officer_revision for a maker in the return's office and
// segment scope. Proposing it changes nothing on the return.
func (s *RequestService) CreateOfficerRevisionRequest(ctx context.Context,
	actor auth.Principal, returnRef string, in OfficerRevisionRequestInput,
) (RequestView, error) {
	if err := requireRequestMaker(actor); err != nil {
		return RequestView{}, err
	}
	if s == nil || s.store == nil {
		return RequestView{}, errors.New("filing store unavailable")
	}
	if s.pack == nil {
		return RequestView{}, errors.New("filing pack unavailable")
	}
	reason, issues := validateRequiredReason(in.Reason, "propose an officer revision")
	if in.Fields == nil {
		issues = append(issues, RequestIssue{
			Pointer: revisionPointerFields, Reason: reasonFieldRequired,
			Detail: "proposed return content fields are required",
		})
	}
	if len(issues) > 0 {
		return RequestView{}, &RequestValidationError{Issues: issues}
	}
	now := s.clock.Now().UTC()
	proposal := officerRevisionProposal{
		actor: actor, returnRef: returnRef, reason: reason,
		fields: in.Fields, schedules: in.Schedules, now: now,
	}
	var out RequestView
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		view, err := s.proposeOfficerRevision(ctx, tx, proposal)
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

func (s *RequestService) proposeOfficerRevision(ctx context.Context, tx pgx.Tx,
	proposal officerRevisionProposal,
) (RequestView, error) {
	record, found, err := loadReturnForRevision(ctx, tx, proposal.returnRef)
	if err != nil {
		return RequestView{}, err
	}
	if !found {
		return RequestView{}, domain.ErrNotFound
	}
	if record.viewState != ViewReady {
		return RequestView{}, registrationViewNotReady()
	}
	if err := checkRevisionScope(proposal.actor, record, s.pack); err != nil {
		return RequestView{}, err
	}
	standing, err := checkRevisionSubject(ctx, tx, record)
	if err != nil {
		return RequestView{}, err
	}
	if err := checkRevisionOpenRequest(ctx, tx, record.reference); err != nil {
		return RequestView{}, err
	}
	definition, err := revisionDefinition(s.pack, standing)
	if err != nil {
		return RequestView{}, err
	}
	content, err := validateRevisionContent(definition, s.pack, standing.content, proposal)
	if err != nil {
		return RequestView{}, err
	}
	if err := checkRevisionChanged(definition, s.pack, content, standing.contentDigest); err != nil {
		return RequestView{}, err
	}
	return s.insertOfficerRevision(ctx, tx, proposal, record, standing, content.draft)
}

type revisionProposedContent struct {
	draft     ReturnDraftContent
	nilReturn bool
}

func (s *RequestService) insertOfficerRevision(ctx context.Context, tx pgx.Tx,
	proposal officerRevisionProposal, record revisionReturnRecord,
	standing revisionStandingVersion, content ReturnDraftContent,
) (RequestView, error) {
	schedule, err := pinFilingApproval(s.pack, RequestKindOfficerRevision)
	if err != nil {
		return RequestView{}, fmt.Errorf("pin officer revision approval chain: %w", err)
	}
	payload, err := json.Marshal(OfficerRevisionPayload{
		Version: record.standingVersion, VersionRevision: standing.revision,
		Content: content,
	})
	if err != nil {
		return RequestView{}, fmt.Errorf("encode officer revision payload: %w", err)
	}
	req := Request{
		Reference: newRequestReference(), Kind: RequestKindOfficerRevision,
		SubjectKind: RequestSubjectReturn, SubjectReference: record.reference,
		SubjectRevision: record.revision, State: RequestStateProposed,
		ProposedBy: string(proposal.actor.ID), Office: record.office,
		Payload: payload, Schedule: schedule, Reason: proposal.reason, Revision: 1,
	}
	if err := insertRequest(ctx, tx, req); err != nil {
		return RequestView{}, err
	}
	if err := appendRequestHistory(ctx, tx, requestHistoryInsert{
		request: req.Reference, sequence: 1, toState: RequestStateProposed,
		cause: requestCauseProposed, actor: string(proposal.actor.ID), at: proposal.now,
	}); err != nil {
		return RequestView{}, err
	}
	history, err := loadRequestHistory(ctx, tx, req.Reference)
	if err != nil {
		return RequestView{}, err
	}
	return buildRequestView(req, history)
}

func loadReturnForRevision(ctx context.Context, tx pgx.Tx,
	ref string,
) (revisionReturnRecord, bool, error) {
	var record revisionReturnRecord
	err := tx.QueryRow(ctx,
		`SELECT tr.reference, tr.standing_version, tr.latest_version_no, tr.revision,
		        COALESCE(rv.office, ''), COALESCE(rv.segment, ''), COALESCE(rv.view_state, '')
		 FROM tax_return tr LEFT JOIN registration_view rv
		   ON rv.registration_reference = tr.registration_reference
		 WHERE tr.reference = $1
		 FOR UPDATE OF tr`, ref).Scan(
		&record.reference, &record.standingVersion, &record.latestVersionNo,
		&record.revision, &record.office, &record.segment, &record.viewState)
	if errors.Is(err, pgx.ErrNoRows) {
		return revisionReturnRecord{}, false, nil
	}
	if err != nil {
		return revisionReturnRecord{}, false,
			fmt.Errorf("load return %s for revision: %w", ref, err)
	}
	return record, true, nil
}

func checkRevisionScope(actor auth.Principal, record revisionReturnRecord,
	pack *countrypack.Pack,
) error {
	if !StaffScopeAllows(actor,
		Assignment{Office: record.office, Segment: record.segment}, pack) {
		return domain.NewForbidden(domain.ReasonOfficeScope, "/office",
			"the return is outside the caller's office or segment scope")
	}
	return nil
}

func checkRevisionSubject(ctx context.Context, tx pgx.Tx,
	record revisionReturnRecord,
) (revisionStandingVersion, error) {
	inFlight, err := hasVersionInFlight(ctx, tx, record.reference)
	if err != nil {
		return revisionStandingVersion{}, err
	}
	if inFlight {
		return revisionStandingVersion{}, domain.NewConflict(domain.ReasonVersionInFlight,
			revisionPointerVersion, "a version of the return is still being processed")
	}
	if record.standingVersion < 1 {
		return revisionStandingVersion{}, domain.NewConflict(domain.ReasonInvalidState,
			revisionPointerVersion, "the return has no standing version to revise")
	}
	standing, err := loadStandingVersionForRevision(ctx, tx, record.reference,
		record.standingVersion)
	if err != nil {
		return revisionStandingVersion{}, err
	}
	if standing.state != ReturnStatePosted {
		return revisionStandingVersion{}, domain.NewConflict(domain.ReasonInvalidState,
			revisionPointerVersion, "only a posted standing version can be revised")
	}
	return standing, nil
}

func checkRevisionOpenRequest(ctx context.Context, tx pgx.Tx, returnRef string) error {
	var state string
	err := tx.QueryRow(ctx, requestOpenQuery, RequestKindOfficerRevision,
		RequestSubjectReturn, returnRef).Scan(&state)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("load open officer revision request for %s: %w", returnRef, err)
	}
	return domain.NewConflict(domain.ReasonRequestAlreadyOpen, revisionPointerReturn,
		"an officer revision request is already open for the return")
}

func loadStandingVersionForRevision(ctx context.Context, tx pgx.Tx,
	returnRef string, version int,
) (revisionStandingVersion, error) {
	var standing revisionStandingVersion
	err := tx.QueryRow(ctx,
		`SELECT state, revision, channel, definition_code, definition_version,
		        content, content_digest, nil
		 FROM return_version WHERE "return" = $1 AND version_no = $2`,
		returnRef, version).Scan(&standing.state, &standing.revision,
		&standing.channel, &standing.definitionCode, &standing.definitionVersion,
		&standing.content, &standing.contentDigest, &standing.nilReturn)
	if errors.Is(err, pgx.ErrNoRows) {
		return revisionStandingVersion{}, domain.NewConflict(domain.ReasonInvalidState,
			revisionPointerVersion, "the return has no standing version to revise")
	}
	if err != nil {
		return revisionStandingVersion{}, fmt.Errorf(
			"load standing version for %s: %w", returnRef, err)
	}
	return standing, nil
}

func revisionDefinition(pack *countrypack.Pack,
	standing revisionStandingVersion,
) (countrypack.ReturnDefinition, error) {
	definition, found := returnDefinitionVersion(pack, standing.definitionCode,
		standing.definitionVersion)
	if !found {
		return countrypack.ReturnDefinition{}, fmt.Errorf(
			"officer revision pins missing %s definition version %d",
			standing.definitionCode, standing.definitionVersion)
	}
	return definition, nil
}

func validateRevisionContent(definition countrypack.ReturnDefinition,
	pack *countrypack.Pack, standingContent json.RawMessage, proposal officerRevisionProposal,
) (revisionProposedContent, error) {
	standing, err := decodeSubmittedContent(standingContent, definition, pack)
	if err != nil {
		return revisionProposedContent{}, fmt.Errorf("decode standing return content: %w", err)
	}
	fields, fieldIssues := validateReturnFields(definition, pack, proposal.fields)
	schedules, scheduleIssues := validateDraftSchedules(definition, pack, proposal.schedules)
	issues := make([]api.FieldError, 0, len(fieldIssues)+len(scheduleIssues))
	issues = append(issues, fieldIssues...)
	issues = append(issues, scheduleIssues...)
	if len(issues) == 0 {
		return revisionProposedContent{
			draft: ReturnDraftContent{
				Fields:    mergeRevisionFields(standing.Fields, fields),
				Schedules: mergeRevisionSchedules(standing.Schedules, schedules),
			},
			nilReturn: standing.Nil,
		}, nil
	}
	converted := make([]RequestIssue, 0, len(issues))
	for _, issue := range issues {
		converted = append(converted, RequestIssue{
			Pointer: issue.Pointer, Reason: issue.Reason, Detail: issue.Detail,
		})
	}
	return revisionProposedContent{}, &RequestValidationError{Issues: converted}
}

func mergeRevisionFields(standing, proposed map[string]json.RawMessage,
) map[string]json.RawMessage {
	merged := make(map[string]json.RawMessage, len(standing)+len(proposed))
	for id, value := range standing {
		merged[id] = value
	}
	for id, value := range proposed {
		merged[id] = value
	}
	if len(merged) == 0 {
		return nil
	}
	return merged
}

func mergeRevisionSchedules(standing, proposed map[string][]map[string]json.RawMessage,
) map[string][]map[string]json.RawMessage {
	if len(standing) == 0 && len(proposed) == 0 {
		return nil
	}
	merged := make(map[string][]map[string]json.RawMessage, len(standing)+len(proposed))
	for code, rows := range standing {
		merged[code] = rows
	}
	for code, rows := range proposed {
		merged[code] = rows
	}
	return merged
}

func checkRevisionChanged(definition countrypack.ReturnDefinition,
	pack *countrypack.Pack, content revisionProposedContent, standingDigest string,
) error {
	_, digest, _, err := canonicalSubmittedContent(definition, pack, content.draft,
		content.nilReturn)
	if err != nil {
		return fmt.Errorf("digest proposed revision content: %w", err)
	}
	if digest == standingDigest {
		return domain.NewConflict(domain.ReasonNothingChanged, revisionPointerFields,
			"the proposed content is identical to the standing version")
	}
	return nil
}
