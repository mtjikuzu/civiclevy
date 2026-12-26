package filing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

func (s *RequestService) staffRequestScope(ctx context.Context, actor auth.Principal,
	req Request,
) (bool, error) {
	office, segment, found, err := s.staffRequestAssignment(ctx, s.store, req)
	if err != nil || !found {
		return false, err
	}
	return StaffScopeAllows(actor, Assignment{Office: office, Segment: segment}, s.pack), nil
}

func (s *RequestService) staffRequestAssignment(ctx context.Context, q ViewQueryer,
	req Request,
) (string, string, bool, error) {
	switch req.SubjectKind {
	case RequestSubjectObligation:
		return s.requestObligationAssignment(ctx, q, req.SubjectReference)
	case RequestSubjectReturn:
		return s.requestReturnAssignment(ctx, q, req.SubjectReference)
	default:
		return "", "", false, nil
	}
}

func (s *RequestService) requestObligationAssignment(ctx context.Context, q ViewQueryer,
	obligationRef string,
) (string, string, bool, error) {
	var office, segment string
	err := q.QueryRow(ctx,
		`SELECT COALESCE(rv.office, ''), COALESCE(rv.segment, '')
		 FROM obligation o LEFT JOIN registration_view rv
		   ON rv.registration_reference = o.registration_reference
		 WHERE o.reference = $1`, obligationRef).Scan(&office, &segment)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, fmt.Errorf(
			"load obligation assignment for %s: %w", obligationRef, err)
	}
	return office, segment, true, nil
}

func (s *RequestService) requestReturnAssignment(ctx context.Context, q ViewQueryer,
	returnRef string,
) (string, string, bool, error) {
	var office, segment string
	err := q.QueryRow(ctx,
		`SELECT COALESCE(rv.office, ''), COALESCE(rv.segment, '')
		 FROM tax_return tr LEFT JOIN registration_view rv
		   ON rv.registration_reference = tr.registration_reference
		 WHERE tr.reference = $1`, returnRef).Scan(&office, &segment)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, fmt.Errorf(
			"load return assignment for %s: %w", returnRef, err)
	}
	return office, segment, true, nil
}

func (s *RequestService) withOfficerRevisionDifferences(ctx context.Context,
	q ViewQueryer, req Request, view RequestView,
) (RequestView, error) {
	var payload OfficerRevisionPayload
	if err := json.Unmarshal(req.Payload, &payload); err != nil {
		return RequestView{}, fmt.Errorf(
			"decode officer revision payload for %s: %w", req.Reference, err)
	}
	if payload.Version < 1 {
		return RequestView{}, fmt.Errorf(
			"officer revision payload for %s has no standing version", req.Reference)
	}
	standing, definition, err := loadComparisonVersionContent(ctx, q, s.pack,
		req.SubjectReference, payload.Version)
	if err != nil {
		return RequestView{}, err
	}
	proposed := ReturnVersionContent{
		Fields: payload.Content.Fields, Schedules: payload.Content.Schedules,
		Nil: standing.Nil,
	}
	changes, taxDueChange, err := CompareReturnContent(s.pack, standing, proposed,
		definition, definition)
	if err != nil {
		return RequestView{}, fmt.Errorf(
			"compare officer revision proposal for %s: %w", req.Reference, err)
	}
	view.Fields = nil
	view.Schedules = nil
	view.Changes = changes
	view.TaxDueChange = taxDueChange
	return view, nil
}

func loadComparisonVersionContent(ctx context.Context, q ViewQueryer, pack *countrypack.Pack,
	returnRef string, versionNo int,
) (ReturnVersionContent, countrypack.ReturnDefinition, error) {
	if q == nil {
		return ReturnVersionContent{}, countrypack.ReturnDefinition{},
			errors.New("filing return version query unavailable")
	}
	var definitionCode string
	var definitionVersion int
	var raw json.RawMessage
	err := q.QueryRow(ctx,
		`SELECT definition_code, definition_version, content
		 FROM return_version WHERE "return" = $1 AND version_no = $2`,
		returnRef, versionNo).Scan(&definitionCode, &definitionVersion, &raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return ReturnVersionContent{}, countrypack.ReturnDefinition{}, fmt.Errorf(
			"return version %s/v%d not found for comparison", returnRef, versionNo)
	}
	if err != nil {
		return ReturnVersionContent{}, countrypack.ReturnDefinition{}, fmt.Errorf(
			"load return version %s/v%d content: %w", returnRef, versionNo, err)
	}
	definition, found := returnDefinitionVersion(pack, definitionCode, definitionVersion)
	if !found {
		return ReturnVersionContent{}, countrypack.ReturnDefinition{}, fmt.Errorf(
			"return version %s/v%d pins missing definition %s version %d",
			returnRef, versionNo, definitionCode, definitionVersion)
	}
	content, err := decodeSubmittedContent(raw, definition, pack)
	if err != nil {
		return ReturnVersionContent{}, countrypack.ReturnDefinition{}, fmt.Errorf(
			"decode return version %s/v%d content: %w", returnRef, versionNo, err)
	}
	return content, definition, nil
}
