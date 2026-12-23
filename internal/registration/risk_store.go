package registration

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const riskAssessmentSelect = `SELECT subject, revision, application, application_revision,
       pack_version, band, rule_id, reasons, assessed_at
FROM risk_assessment`

func scanRiskAssessment(scanner rowScanner) (RiskAssessment, error) {
	var assessment RiskAssessment
	err := scanner.Scan(
		&assessment.Subject, &assessment.Revision, &assessment.Application,
		&assessment.ApplicationRevision, &assessment.PackVersion, &assessment.Band,
		&assessment.RuleID, &assessment.Reasons, &assessment.AssessedAt,
	)
	if assessment.Reasons == nil {
		assessment.Reasons = []string{}
	}
	return assessment, err
}

func insertRiskAssessment(ctx context.Context, db store.DBTX, assessment RiskAssessment) (bool, error) {
	if assessment.Reasons == nil {
		assessment.Reasons = []string{}
	}
	tag, err := db.Exec(ctx,
		`INSERT INTO risk_assessment
		 (subject, revision, application, application_revision, pack_version,
		  band, rule_id, reasons, assessed_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		 ON CONFLICT (subject, revision) DO NOTHING`,
		assessment.Subject, assessment.Revision, assessment.Application,
		assessment.ApplicationRevision, assessment.PackVersion, assessment.Band,
		assessment.RuleID, assessment.Reasons, assessment.AssessedAt,
	)
	if err != nil {
		return false, fmt.Errorf("insert risk assessment: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func loadRiskAssessment(ctx context.Context, db store.DBTX, subject string, revision int) (RiskAssessment, bool, error) {
	assessment, err := scanRiskAssessment(db.QueryRow(ctx,
		riskAssessmentSelect+` WHERE subject = $1 AND revision = $2`, subject, revision))
	if errors.Is(err, pgx.ErrNoRows) {
		return RiskAssessment{}, false, nil
	}
	if err != nil {
		return RiskAssessment{}, false, fmt.Errorf("load risk assessment: %w", err)
	}
	return assessment, true, nil
}

// recordFirstImportIntent records the earliest approved import intent date and
// never overwrites an existing date. It returns the preserved date, which is
// empty when no import intent has ever been approved for the party.
func recordFirstImportIntent(ctx context.Context, db store.DBTX, partyRef string, declares bool, day string) (string, error) {
	var first string
	err := db.QueryRow(ctx,
		`UPDATE party
		 SET first_import_intent_on = CASE
		     WHEN first_import_intent_on IS NULL AND $2 THEN $3::date
		     ELSE first_import_intent_on
		 END
		 WHERE reference = $1
		 RETURNING COALESCE(to_char(first_import_intent_on, 'YYYY-MM-DD'), '')`,
		partyRef, declares, day,
	).Scan(&first)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("party %s missing for first import intent", partyRef)
	}
	if err != nil {
		return "", fmt.Errorf("record first import intent: %w", err)
	}
	return first, nil
}

func loadFirstImportIntentOn(ctx context.Context, db store.DBTX, partyRef string) (string, error) {
	var first string
	err := db.QueryRow(ctx,
		`SELECT COALESCE(to_char(first_import_intent_on, 'YYYY-MM-DD'), '')
		 FROM party WHERE reference = $1`, partyRef,
	).Scan(&first)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("party %s missing for first import intent", partyRef)
	}
	if err != nil {
		return "", fmt.Errorf("load first import intent: %w", err)
	}
	return first, nil
}

// Take the maximum per director so links from unrelated people never add up.
func loadEntryFacts(ctx context.Context, db store.DBTX, app Application, directors, owners []string, f *countrypack.EntryFacts) error {
	return db.QueryRow(ctx, `SELECT
 EXISTS(SELECT FROM risk_signal WHERE application=$1 AND application_revision=$2 AND signal_type='shared_bank_reference'),
 EXISTS(SELECT FROM risk_signal WHERE application=$1 AND application_revision=$2 AND signal_type='shared_physical_address'),
 COALESCE(bool_or(disqualified) FILTER (WHERE person_key=ANY($3)),false),
 COALESCE(max(liquidated_debtors) FILTER (WHERE person_key=ANY($3)),0),
 COALESCE(bool_or(high_risk) FILTER (WHERE person_key=ANY($4)),false),
 COALESCE(to_char(max(birth_date) FILTER (WHERE person_key=ANY($4) AND birth_date <= $5::date),'YYYY-MM-DD'),'')
 FROM risk_person_fact WHERE person_key=ANY($3) OR person_key=ANY($4)`, app.Reference, app.Revision, directors, owners, f.AssessedOn).Scan(
		&f.SharedBank, &f.SharedAddress, &f.Disqualified, &f.MaxLiquidatedDebtors, &f.HighRiskOwner, &f.YoungestBirthDate)
}

func insertEntryScore(ctx context.Context, db store.DBTX, app Application, now time.Time, stage, edition string, score countrypack.RiskScore) error {
	_, err := db.Exec(ctx, `INSERT INTO application_risk_score
 (application,application_revision,stage,assessed_at,pack_version,rule_id,tier,total,contributions)
 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
 ON CONFLICT (application,application_revision,stage) DO NOTHING`,
		app.Reference, app.Revision, stage, now, edition, countrypack.RuleRisk, score.Tier, score.Total, score.Contributions)
	return err
}

// Delivery is local to the simulation. Both inbox writes commit with the
// assessment, including when the assessment prevents approval.
func deliverEntryAlerts(ctx context.Context, db store.DBTX, app Application, now time.Time, edition string) error {
	_, err := db.Exec(ctx, `INSERT INTO entry_risk_alert
 (application,application_revision,recipient,received_at,pack_version)
 VALUES ($1,$2,'compliance',$3,$4), ($1,$2,'customs',$3,$4)
 ON CONFLICT (application,application_revision,recipient) DO NOTHING`, app.Reference, app.Revision, now, edition)
	return err
}

// Resolve today's assignment in the same snapshot as the historical scores.
// No linked dossier, live screening fact or current rule enters the explanation.
func loadRiskReviews(ctx context.Context, db store.DBTX, ref string) ([]riskReview, string, string, error) {
	rows, err := db.Query(ctx, `SELECT `+store.ApplicationAssignmentSQL+`,
 r.application,r.application_revision,r.stage,r.assessed_at,r.pack_version,
 r.rule_id,r.tier,r.total,r.contributions
 FROM application_risk_score r
 JOIN party_application a ON a.reference=r.application
 LEFT JOIN party p ON p.reference=a.party_ref
 WHERE r.application=$1
 ORDER BY r.application_revision DESC, r.stage='approval' DESC`, ref)
	if err != nil {
		return nil, "", "", err
	}
	defer rows.Close()
	var office, segment string
	var reviews []riskReview
	for rows.Next() {
		var r riskReview
		if err := rows.Scan(&office, &segment, &r.Application, &r.Revision, &r.Stage, &r.AssessedAt, &r.PackVersion, &r.RuleID, &r.Tier, &r.Total, &r.Contributions); err != nil {
			return nil, "", "", err
		}
		reviews = append(reviews, r)
	}
	return reviews, office, segment, rows.Err()
}
