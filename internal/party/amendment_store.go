package party

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

type amendmentTarget struct {
	segment   string
	Reference string
	Kind      string
	Owner     string
	Office    string
	Revision  int
}

func loadAmendmentTargetByReference(ctx context.Context, db store.DBTX, reference string) (amendmentTarget, bool, error) {
	var target amendmentTarget
	err := db.QueryRow(ctx,
		`SELECT reference, kind, owner, office, revision, `+store.AssignmentSegmentSQL+` FROM party p WHERE reference = $1 FOR SHARE`, reference,
	).Scan(&target.Reference, &target.Kind, &target.Owner, &target.Office, &target.Revision, &target.segment)
	if errors.Is(err, pgx.ErrNoRows) {
		return amendmentTarget{}, false, nil
	}
	if err != nil {
		return amendmentTarget{}, false, fmt.Errorf("load party for amendment: %w", err)
	}
	return target, true, nil
}

func loadAmendmentTargetByOwner(ctx context.Context, db store.DBTX, owner string) (amendmentTarget, bool, error) {
	var target amendmentTarget
	err := db.QueryRow(ctx,
		`SELECT reference, kind, owner, office, revision FROM party
		 WHERE owner = $1 ORDER BY created_at DESC, reference DESC LIMIT 1`, owner,
	).Scan(&target.Reference, &target.Kind, &target.Owner, &target.Office, &target.Revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return amendmentTarget{}, false, nil
	}
	if err != nil {
		return amendmentTarget{}, false, fmt.Errorf("load owned party for amendment: %w", err)
	}
	return target, true, nil
}

func loadPartySelectionsForAmendment(ctx context.Context, db store.DBTX, partyRef string) ([]countrypack.TaxChoice, error) {
	var encoded []byte
	err := db.QueryRow(ctx,
		`SELECT a.selections FROM party p
		 JOIN party_application a ON a.reference = p.application
		 WHERE p.reference = $1`, partyRef,
	).Scan(&encoded)
	if errors.Is(err, pgx.ErrNoRows) {
		return []countrypack.TaxChoice{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load party selections for amendment: %w", err)
	}
	var selections []countrypack.TaxChoice
	if err := json.Unmarshal(encoded, &selections); err != nil {
		return nil, fmt.Errorf("decode party selections for amendment: %w", err)
	}
	if selections == nil {
		return []countrypack.TaxChoice{}, nil
	}
	return selections, nil
}

func loadTaxpayerStatusForParty(ctx context.Context, db store.DBTX, reference string) (string, bool, error) {
	var status string
	err := db.QueryRow(ctx, `SELECT status FROM taxpayer WHERE party = $1`, reference).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("load taxpayer status for amendment: %w", err)
	}
	return status, true, nil
}

func checkAmendmentTaxpayerActive(ctx context.Context, db store.DBTX, partyRef string) error {
	status, found, err := loadTaxpayerStatusForParty(ctx, db, partyRef)
	if err != nil {
		return err
	}
	if found && status != "active" {
		return domain.NewConflict(domain.ReasonTaxpayerNotActive, "/taxpayer", "taxpayer is not active")
	}
	return nil
}

func loadAmendmentProfile(ctx context.Context, db store.DBTX, reference string, revision int) (Profile, bool, error) {
	var encoded []byte
	err := db.QueryRow(ctx,
		`SELECT profile FROM party_profile_version WHERE party = $1 AND revision = $2`,
		reference, revision,
	).Scan(&encoded)
	if errors.Is(err, pgx.ErrNoRows) {
		return Profile{}, false, nil
	}
	if err != nil {
		return Profile{}, false, fmt.Errorf("load party profile for amendment: %w", err)
	}
	var profile Profile
	if err := DecodeProfile(db, encoded, &profile); err != nil {
		return Profile{}, false, fmt.Errorf("decode party profile for amendment: %w", err)
	}
	return profile, true, nil
}

func amendmentRequestedParty(req createRequest) string {
	for _, candidate := range []*string{req.SubjectParty, req.Party, req.PartyRef} {
		if candidate != nil && strings.TrimSpace(*candidate) != "" {
			return strings.TrimSpace(*candidate)
		}
	}
	return ""
}

func (s *Service) resolveAmendmentTarget(ctx context.Context, db store.DBTX, actor auth.Principal, source string, req createRequest) (amendmentTarget, error) {
	reference := amendmentRequestedParty(req)
	if reference == "" {
		if source == sourceSelfService {
			target, found, err := loadAmendmentTargetByOwner(ctx, db, string(actor.ID))
			if err != nil {
				return amendmentTarget{}, err
			}
			if found {
				return target, nil
			}
		}
		return amendmentTarget{}, &ValidationError{Issues: []FieldIssue{{
			Pointer: "/subject_party", Reason: "missing", Detail: "subject party is required for a profile amendment",
		}}}
	}
	target, found, err := loadAmendmentTargetByReference(ctx, db, reference)
	if err != nil {
		return amendmentTarget{}, err
	}
	if !found {
		return amendmentTarget{}, domain.ErrNotFound
	}
	if source == sourceSelfService {
		if target.Owner != string(actor.ID) {
			return amendmentTarget{}, domain.ErrNotFound
		}
		return target, nil
	}
	if !s.assignmentMatches(actor, target.Office, target.segment) {
		return amendmentTarget{}, domain.ErrNotFound
	}
	return target, nil
}

// CheckTakeover protects the same fields at draft creation, revision and
// final review, including proposals opened before succession approval.
func CheckTakeover(ctx context.Context, db store.DBTX, partyRef string, base, proposed Profile) error {
	var ref string
	err := db.QueryRow(ctx, `SELECT taken_over_by FROM taxpayer WHERE party=$1 AND taken_over_by IS NOT NULL`, partyRef).Scan(&ref)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("load takeover: %w", err)
	}
	return validateTakeover(ref, base, proposed)
}

// CheckAmendmentHistory protects takeover locks and retired branch references
// at draft creation, revision, submission and final review.
func CheckAmendmentHistory(ctx context.Context, db store.DBTX, partyRef string, base, proposed Profile) error {
	if err := CheckTakeover(ctx, db, partyRef, base, proposed); err != nil {
		return err
	}
	current := branchesByReference(base.Branches)
	var added []string
	for _, b := range proposed.Branches {
		if _, ok := current[b.Reference]; !ok {
			added = append(added, b.Reference)
		}
	}
	if len(added) == 0 {
		return nil
	}
	var reused bool
	err := db.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM party_profile_version v, jsonb_array_elements(v.profile->'branches') b
		WHERE v.party=$1 AND b->>'reference'=ANY($2::text[]))`, partyRef, added).Scan(&reused)
	if err != nil {
		return fmt.Errorf("check branch history: %w", err)
	}
	if reused {
		return &ValidationError{Issues: []FieldIssue{{Pointer: branchesPath, Reason: "duplicate", Detail: "removed branch references cannot be reused"}}}
	}
	return nil
}
