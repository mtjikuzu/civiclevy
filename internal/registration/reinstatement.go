package registration

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/party"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// defaultReinstatementEvidenceMaxAge bounds how old current address and bank
// verification evidence may be when a suspended tax type is reinstated.
const defaultReinstatementEvidenceMaxAge = 30 * 24 * time.Hour

const (
	reinstatementEvidenceMissing = "missing"
	reinstatementEvidenceStale   = "stale"
)

type freshnessProblem string

const (
	freshnessMissingTimestamp freshnessProblem = "missing_timestamp"
	freshnessFuture           freshnessProblem = "future"
	freshnessStale            freshnessProblem = "stale"
)

// checkFreshness classifies one evidence timestamp against now and maxAge.
// Callers map the returned problem to their own error vocabulary, so stale
// evidence comparisons stay in one place.
func checkFreshness(stamp, now time.Time, maxAge time.Duration) freshnessProblem {
	if stamp.IsZero() {
		return freshnessMissingTimestamp
	}
	recorded := stamp.UTC()
	current := now.UTC()
	if recorded.After(current) {
		return freshnessFuture
	}
	if maxAge > 0 && current.Sub(recorded) > maxAge {
		return freshnessStale
	}
	return ""
}

func reinstatementFreshnessDetail(problem freshnessProblem) string {
	switch problem {
	case freshnessMissingTimestamp:
		return "has no evidence timestamp"
	case freshnessFuture:
		return "is recorded in the future"
	default:
		return "exceeds freshness window"
	}
}

func hasPhysicalAddressEvidence(profile party.Profile) bool {
	for _, address := range profile.Addresses {
		if address.Use == nil || *address.Use != "physical" {
			continue
		}
		if strings.TrimSpace(stringValue(address.FirstLine)) == "" ||
			strings.TrimSpace(stringValue(address.Locality)) == "" ||
			strings.TrimSpace(stringValue(address.Country)) == "" {
			continue
		}
		return true
	}
	return false
}

func loadReinstatementProfile(ctx context.Context, db store.DBTX, taxpayerRef string) (party.Profile, time.Time, bool, error) {
	var encoded []byte
	var recordedAt time.Time
	err := db.QueryRow(ctx,
		`SELECT v.profile, v.recorded_at
		 FROM taxpayer t
		 JOIN party p ON p.reference = t.party
		 JOIN party_profile_version v ON v.party = p.reference AND v.revision = p.revision
		 WHERE t.reference = $1`, taxpayerRef,
	).Scan(&encoded, &recordedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return party.Profile{}, time.Time{}, false, nil
	}
	if err != nil {
		return party.Profile{}, time.Time{}, false, err
	}
	var profile party.Profile
	if err := party.DecodeProfile(db, encoded, &profile); err != nil {
		return party.Profile{}, time.Time{}, false, err
	}
	return profile, recordedAt, true, nil
}

func latestBankEvidenceAt(ctx context.Context, db store.DBTX, partyRef string) (time.Time, bool, error) {
	var at time.Time
	err := db.QueryRow(ctx,
		`SELECT COALESCE(c.resolved_at, c.attempted_at)
		 FROM verification_check c
		 JOIN party_application a ON a.reference = c.application
		 WHERE c.provider = $2 AND c.outcome = $3
		   AND (a.party_ref = $1
		        OR a.reference = (SELECT application FROM party WHERE reference = $1))
		 ORDER BY COALESCE(c.resolved_at, c.attempted_at) DESC, c.id DESC
		 LIMIT 1`,
		partyRef, bank, CheckOutcomePassed,
	).Scan(&at)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, err
	}
	return at, true, nil
}

func (s *Service) reinstatementEvidenceIssues(ctx context.Context, tx pgx.Tx, data typeActionContext,
	now time.Time) (issueList, error) {
	issues := issueList{}
	profile, recordedAt, found, err := loadReinstatementProfile(ctx, tx, data.reg.Taxpayer)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, domain.NewConflict(domain.ReasonInvalidState, pointerParty, "reinstatement profile is not available")
	}
	maxAge := defaultReinstatementEvidenceMaxAge
	if !hasPhysicalAddressEvidence(profile) {
		issues.add("/profile/addresses", reinstatementEvidenceMissing,
			"current physical address evidence is required")
	} else if problem := checkFreshness(recordedAt, now, maxAge); problem != "" {
		issues.add("/profile/addresses", reinstatementEvidenceStale,
			"address evidence "+reinstatementFreshnessDetail(problem))
	}
	if strings.TrimSpace(stringValue(profile.BankReference)) == "" {
		issues.add(bankReferencePointer, reinstatementEvidenceMissing,
			"current bank verification evidence is required")
		return issues, nil
	}
	bankAt, found, err := latestBankEvidenceAt(ctx, tx, data.partyInfo.Reference)
	if err != nil {
		return nil, err
	}
	if !found {
		issues.add(bankReferencePointer, reinstatementEvidenceMissing,
			"current bank verification evidence is required")
	} else if problem := checkFreshness(bankAt, now, maxAge); problem != "" {
		issues.add(bankReferencePointer, reinstatementEvidenceStale,
			"bank evidence "+reinstatementFreshnessDetail(problem))
	}
	return issues, nil
}
