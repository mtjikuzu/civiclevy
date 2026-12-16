package party

import (
	"context"
	"crypto/rand"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// Draft is a stored party application draft with its current snapshot.
type Draft struct {
	Reference   string               `json:"reference"`
	Kind        string               `json:"kind"`
	Purpose     string               `json:"purpose"`
	State       string               `json:"state"`
	Revision    int                  `json:"revision"`
	Owner       string               `json:"owner,omitempty"`
	Source      string               `json:"source"`
	Maker       string               `json:"maker"`
	Office      string               `json:"office"`
	PackVersion string               `json:"pack_version"`
	Profile     Profile              `json:"profile"`
	CreatedAt   time.Time            `json:"created_at"`
	UpdatedAt   time.Time            `json:"updated_at"`
	History     []audit.HistoryEntry `json:"history,omitempty"`
}

// CompletenessResult names missing and invalid fields for a draft.
type CompletenessResult struct {
	Reference      string       `json:"reference"`
	Revision       int          `json:"revision"`
	Complete       bool         `json:"complete"`
	Missing        []FieldIssue `json:"missing"`
	Invalid        []FieldIssue `json:"invalid"`
	IdentityIssued bool         `json:"identity_issued"`
}

type createRequest struct {
	Kind    *string       `json:"kind"`
	Purpose *string       `json:"purpose"`
	Profile *profileInput `json:"profile"`
}

type reviseRequest struct {
	Revision *int          `json:"revision"`
	Profile  *profileInput `json:"profile"`
}

// Service orchestrates party draft use cases inside store transactions.
type Service struct {
	store *store.Store
	pack  *countrypack.Pack
	audit *audit.Writer
	clock clock.Clock
}

// NewService builds a party service.
func NewService(st *store.Store, pack *countrypack.Pack, writer *audit.Writer, c clock.Clock) *Service {
	return &Service{store: st, pack: pack, audit: writer, clock: c}
}

func choiceValue(value *string, pointer string, allowed []string, out *issueList) string {
	if value == nil {
		out.add(pointer, "missing", "value is required")
		return ""
	}
	if !checkText(value, pointer, 40, true, out) {
		return ""
	}
	if !containsString(allowed, *value) {
		out.add(pointer, "unknown_code", "must be one of the supported values")
		return ""
	}
	return *value
}

func (s *Service) createAuthority(actor auth.Principal) (source, owner string, err error) {
	if actor.ID == "" {
		return "", "", domain.ErrForbidden
	}
	if actor.HasRole(auth.RoleApplicant) {
		return "self_service", string(actor.ID), nil
	}
	if actor.HasRole(auth.RoleMaker) {
		if !s.officeMatches(actor, string(actor.Office)) {
			return "", "", domain.ErrForbidden
		}
		return "assisted", "", nil
	}
	return "", "", domain.ErrForbidden
}

func (s *Service) officeMatches(actor auth.Principal, office string) bool {
	return actor.Office != "" &&
		string(actor.Office) == office &&
		actor.OfficeScoped(actor.Office) &&
		hasOffice(s.pack, string(actor.Office))
}

func refusalOffice(actor auth.Principal) string {
	if actor.Office != "" {
		return string(actor.Office)
	}
	return "unassigned"
}

func refusalReason(err error) string {
	switch {
	case errors.Is(err, domain.ErrForbidden):
		return "forbidden"
	case errors.Is(err, domain.ErrNotFound):
		return "not_found"
	case errors.Is(err, domain.ErrConflict):
		return "stale_revision"
	default:
		return "refused"
	}
}

func (s *Service) recordRefusal(ctx context.Context, actor auth.Principal, requestID, target, reason string) error {
	return s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return s.audit.Refusal(ctx, tx, actor.ID, refusalOffice(actor), requestID, target, reason)
	})
}

// Create saves a new draft at revision one.
func (s *Service) Create(ctx context.Context, actor auth.Principal, requestID string, req createRequest) (Draft, error) {
	source, owner, err := s.createAuthority(actor)
	if err != nil {
		if auditErr := s.recordRefusal(ctx, actor, requestID, "new-party-draft", "forbidden"); auditErr != nil {
			return Draft{}, auditErr
		}
		return Draft{}, err
	}
	now := s.clock.Now().UTC()
	today := now.Format("2006-01-02")
	issues := issueList{}
	kind := choiceValue(req.Kind, "/kind", []string{kindIndividual, kindOrganisation}, &issues)
	purpose := choiceValue(req.Purpose, "/purpose", []string{purposeFull, purposeLight}, &issues)
	profile := Profile{}
	if req.Profile == nil {
		issues.add("/profile", "missing", "profile is required")
	} else {
		profile = req.Profile.toProfile(s.pack, &issues)
		validateProfile(kind, purpose, &profile, s.pack, today, &issues)
	}
	if len(issues) > 0 {
		if auditErr := s.recordRefusal(ctx, actor, requestID, "new-party-draft", "validation_failed"); auditErr != nil {
			return Draft{}, auditErr
		}
		return Draft{}, &ValidationError{Issues: []FieldIssue(issues)}
	}

	office := routeOffice(s.pack, profile, source, string(actor.Office))
	draft := Draft{
		Reference:   "draft-" + strings.ToLower(rand.Text()),
		Kind:        kind,
		Purpose:     purpose,
		State:       string(StateDraft),
		Revision:    1,
		Owner:       owner,
		Source:      source,
		Maker:       string(actor.ID),
		Office:      office,
		PackVersion: s.pack.Edition,
		Profile:     profile,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	err = s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := insertDraft(ctx, tx, draft); err != nil {
			return err
		}
		if err := addContributor(ctx, tx, draft.Reference, string(actor.ID)); err != nil {
			return err
		}
		if err := insertVersion(ctx, tx, draft.Reference, draft.Revision, draft.Profile, now); err != nil {
			return err
		}
		return s.audit.WriteHistory(ctx, tx, audit.HistoryRecord{
			Target:               draft.Reference,
			TargetRevision:       draft.Revision,
			Action:               "draft_created",
			Actor:                actor.ID,
			Office:               draft.Office,
			Outcome:              "success",
			PreviousState:        "",
			NextState:            draft.State,
			ChangedFields:        []string{"kind", "purpose", "profile"},
			Purpose:              "party_draft",
			Channel:              draft.Source,
			CorrelationReference: requestID,
		})
	})
	if err != nil {
		return Draft{}, err
	}
	return draft, nil
}

// Get reads a draft and its history, recording the protected read.
func (s *Service) Get(ctx context.Context, actor auth.Principal, requestID, reference string) (Draft, error) {
	var out Draft
	var outcomeErr error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		d, found, err := loadDraft(ctx, tx, reference, false)
		if err != nil {
			return err
		}
		if !found {
			if auditErr := s.audit.Refusal(ctx, tx, actor.ID, refusalOffice(actor), requestID, "party-draft", "not_found"); auditErr != nil {
				return auditErr
			}
			outcomeErr = domain.ErrNotFound
			return nil
		}
		if authErr := s.authorizeRead(actor, d); authErr != nil {
			if auditErr := s.audit.Refusal(ctx, tx, actor.ID, d.Office, requestID, "party-draft", refusalReason(authErr)); auditErr != nil {
				return auditErr
			}
			outcomeErr = authErr
			return nil
		}
		if err := s.audit.ProtectedRead(ctx, tx, actor.ID, d.Office, requestID, d.Reference, "party_draft_read"); err != nil {
			return err
		}
		entries, err := audit.ReadHistory(ctx, tx, d.Reference)
		if err != nil {
			return err
		}
		d.History = entries
		out = d
		return nil
	})
	if err != nil {
		return Draft{}, err
	}
	if outcomeErr != nil {
		return Draft{}, outcomeErr
	}
	return out, nil
}

func (s *Service) authorizeRead(actor auth.Principal, d Draft) error {
	if d.Owner != "" && actor.ID == domain.PrincipalID(d.Owner) {
		return nil
	}
	if actor.HasAnyRole(auth.RoleMaker, auth.RoleChecker, auth.RoleAuditor) {
		if s.officeMatches(actor, d.Office) {
			return nil
		}
		return domain.ErrNotFound
	}
	if actor.HasRole(auth.RoleApplicant) {
		return domain.ErrNotFound
	}
	return domain.ErrForbidden
}

func (s *Service) authorizeWrite(actor auth.Principal, d Draft) error {
	if d.Owner != "" && actor.ID == domain.PrincipalID(d.Owner) {
		return nil
	}
	if actor.HasRole(auth.RoleMaker) {
		if s.officeMatches(actor, d.Office) {
			return nil
		}
		return domain.ErrNotFound
	}
	if actor.HasRole(auth.RoleApplicant) {
		return domain.ErrNotFound
	}
	return domain.ErrForbidden
}

func validateReviseRequest(req reviseRequest, d Draft, pack *countrypack.Pack, today string, out *issueList) (Profile, int) {
	revision := 0
	switch {
	case req.Revision == nil:
		out.add("/revision", "missing", "revision is required")
	case *req.Revision < 1:
		out.add("/revision", "invalid", "revision must be a positive integer")
	default:
		revision = *req.Revision
	}
	profile := Profile{}
	if req.Profile == nil {
		out.add("/profile", "missing", "profile is required")
	} else {
		profile = req.Profile.toProfile(pack, out)
		validateProfile(d.Kind, d.Purpose, &profile, pack, today, out)
	}
	return profile, revision
}

// Revise writes a new snapshot when the expected revision matches.
func (s *Service) Revise(ctx context.Context, actor auth.Principal, requestID, reference string, req reviseRequest) (Draft, error) {
	var updated Draft
	var outcomeErr error
	now := s.clock.Now().UTC()
	today := now.Format("2006-01-02")
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		d, found, err := loadDraft(ctx, tx, reference, true)
		if err != nil {
			return err
		}
		if !found {
			if auditErr := s.audit.Refusal(ctx, tx, actor.ID, refusalOffice(actor), requestID, "party-draft", "not_found"); auditErr != nil {
				return auditErr
			}
			outcomeErr = domain.ErrNotFound
			return nil
		}
		if authErr := s.authorizeWrite(actor, d); authErr != nil {
			if auditErr := s.audit.Refusal(ctx, tx, actor.ID, d.Office, requestID, "party-draft", refusalReason(authErr)); auditErr != nil {
				return auditErr
			}
			outcomeErr = authErr
			return nil
		}
		issues := issueList{}
		profile, revision := validateReviseRequest(req, d, s.pack, today, &issues)
		if len(issues) > 0 {
			if auditErr := s.audit.Refusal(ctx, tx, actor.ID, d.Office, requestID, d.Reference, "validation_failed"); auditErr != nil {
				return auditErr
			}
			outcomeErr = &ValidationError{Issues: []FieldIssue(issues)}
			return nil
		}
		if revision != d.Revision {
			if auditErr := s.audit.Refusal(ctx, tx, actor.ID, d.Office, requestID, d.Reference, "stale_revision"); auditErr != nil {
				return auditErr
			}
			outcomeErr = domain.ErrConflict
			return nil
		}
		updated, err = s.writeRevision(ctx, tx, actor, requestID, d, profile, now)
		return err
	})
	if err != nil {
		return Draft{}, err
	}
	if outcomeErr != nil {
		return Draft{}, outcomeErr
	}
	return updated, nil
}

func (s *Service) writeRevision(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID string, d Draft, profile Profile, now time.Time) (Draft, error) {
	changed := changedProfileFields(d.Profile, profile)
	next := d.Revision + 1
	affected, err := updateDraftRevision(ctx, tx, d.Reference, d.Revision, next, now)
	if err != nil {
		return Draft{}, err
	}
	if !affected {
		return Draft{}, domain.ErrConflict
	}
	if err := insertVersion(ctx, tx, d.Reference, next, profile, now); err != nil {
		return Draft{}, err
	}
	if err := addContributor(ctx, tx, d.Reference, string(actor.ID)); err != nil {
		return Draft{}, err
	}
	if err := s.audit.WriteHistory(ctx, tx, audit.HistoryRecord{
		Target:               d.Reference,
		TargetRevision:       next,
		Action:               "draft_revised",
		Actor:                actor.ID,
		Office:               d.Office,
		Outcome:              "success",
		PreviousState:        d.State,
		NextState:            d.State,
		ChangedFields:        changed,
		Purpose:              "party_draft",
		Channel:              d.Source,
		CorrelationReference: requestID,
	}); err != nil {
		return Draft{}, err
	}
	d.Revision = next
	d.Profile = profile
	d.UpdatedAt = now
	return d, nil
}

// Completeness reports missing and invalid fields for the stored snapshot.
func (s *Service) Completeness(ctx context.Context, actor auth.Principal, requestID, reference string) (CompletenessResult, error) {
	var out CompletenessResult
	var outcomeErr error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		d, found, err := loadDraft(ctx, tx, reference, false)
		if err != nil {
			return err
		}
		if !found {
			if auditErr := s.audit.Refusal(ctx, tx, actor.ID, refusalOffice(actor), requestID, "party-draft", "not_found"); auditErr != nil {
				return auditErr
			}
			outcomeErr = domain.ErrNotFound
			return nil
		}
		if authErr := s.authorizeRead(actor, d); authErr != nil {
			if auditErr := s.audit.Refusal(ctx, tx, actor.ID, d.Office, requestID, "party-draft", refusalReason(authErr)); auditErr != nil {
				return auditErr
			}
			outcomeErr = authErr
			return nil
		}
		if err := s.audit.ProtectedRead(ctx, tx, actor.ID, d.Office, requestID, d.Reference, "party_completeness"); err != nil {
			return err
		}
		missing, invalid := CheckCompleteness(d.Kind, d.Purpose, d.Profile, s.pack, s.clock.Now().UTC().Format("2006-01-02"))
		out = CompletenessResult{
			Reference:      d.Reference,
			Revision:       d.Revision,
			Complete:       len(missing) == 0 && len(invalid) == 0,
			Missing:        missing,
			Invalid:        invalid,
			IdentityIssued: false,
		}
		return nil
	})
	if err != nil {
		return CompletenessResult{}, err
	}
	if outcomeErr != nil {
		return CompletenessResult{}, outcomeErr
	}
	return out, nil
}
