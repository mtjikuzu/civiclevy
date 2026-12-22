package duplicate

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// ContactSignal identifies advisory comparisons which route an application to
// review but need no separate distinct-party decision.
func (c Candidate) ContactSignal() bool {
	return c.MatchBand == MatchBandAdvisory && c.Resolution == ResolutionOpen && (c.Criterion == CriterionEmail || c.Criterion == CriterionPhone)
}

func (s *Service) contactCandidates(ctx context.Context, tx pgx.Tx, cmd ScreeningCommand, office string, now time.Time) ([]Candidate, error) {
	var email, phone string
	err := tx.QueryRow(ctx, `SELECT coalesce(profile #>> '{channels,email}',''),coalesce(profile #>> '{channels,phone}','')
 FROM party_application_version WHERE application=$1 AND revision=$2`, cmd.Application, cmd.Revision).Scan(&email, &phone)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	policy := s.pack.Contact
	var out []Candidate
	for _, field := range []struct{ kind, index, mode, criterion string }{
		{"email", email, policy.EmailUniqueness, CriterionEmail},
		{"phone", phone, policy.PhoneUniqueness, CriterionPhone},
	} {
		if field.index == "" || field.mode == "off" {
			continue
		}
		matches, err := contactMatches(ctx, tx, cmd, field.kind, field.index)
		if err != nil {
			return nil, err
		}
		candidates := buildKeyCandidateList(cmd, matches, field.criterion, "same "+field.kind, s.pack.Edition, office, now)
		for i := range candidates {
			candidates[i].MatchBand = field.mode
		}
		out = append(out, candidates...)
	}
	return out, nil
}

// Serialize concurrent submissions on the blind index, then use a fresh
// statement snapshot to see the earlier commit. Never restrict by office.
func contactMatches(ctx context.Context, tx pgx.Tx, cmd ScreeningCommand, kind, index string) ([]keyMatch, error) {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, index); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `SELECT i.reference,i.state,i.application
 FROM party_profile_version v JOIN party p ON p.reference=v.party AND p.revision=v.revision
 JOIN taxpayer t ON t.party=p.reference AND t.status IN ('active','dormant')
 JOIN identity_record i ON i.party=p.reference AND i.state='active'
 WHERE v.profile #>> ARRAY['channels',$1] = $2 AND p.reference<>$3
 UNION ALL
 SELECT i.reference,'pending',a.reference
 FROM party_application_version v JOIN party_application a ON a.reference=v.application AND a.revision=v.revision
 JOIN identity_record i ON (i.application=a.reference AND i.state='pending') OR (i.party=a.party_ref AND i.state='active')
 WHERE v.profile #>> ARRAY['channels',$1] = $2 AND a.state IN ('submitted','held')
 AND a.reference<>$4 AND ($3='' OR a.party_ref<>$3)
 ORDER BY 1`, kind, index, cmd.ExcludeParty, cmd.Application)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[keyMatch])
}
