package duplicate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/store"
)

const reservationBaseColumns = `reference, kind, issuer, document_kind, number,
	official_name, alias, birth_date, locality, application, revision, lineage,
	party, office, state, pack_version, created_at, updated_at, gender, trade_number`

const reservationColumns = reservationBaseColumns + `, trading_names`

// Approved alias amendments advance the party profile without replacing its
// identity. Pending and historical records retain their application snapshot.
const screeningColumns = reservationBaseColumns + `,
 CASE WHEN i.state = 'active' THEN coalesce((
     SELECT ARRAY(SELECT jsonb_array_elements_text(v.profile->'trading_names'))
     FROM party p JOIN party_profile_version v
       ON v.party = p.reference AND v.revision = p.revision
     WHERE p.reference = i.party
 ), i.trading_names) ELSE i.trading_names END`

const candidateColumns = `application, revision, candidate_reference,
	candidate_kind, candidate_application, criterion, reason, corroboration,
	score, match_band, field_scores,
	office, resolution, reviewer, resolution_reason, resolution_signature, resolved_at, pack_version,
	created_at`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanReservation(scanner rowScanner) (Reservation, error) {
	var r Reservation
	if err := scanner.Scan(
		&r.Reference, &r.Key.Kind, &r.Key.Issuer, &r.Key.DocumentKind,
		&r.Key.Number, &r.OfficialName, &r.TradingName, &r.BirthDate, &r.Locality,
		&r.Application, &r.Revision, &r.Lineage, &r.Party, &r.Office, &r.State,
		&r.PackVersion, &r.CreatedAt, &r.UpdatedAt, &r.Gender, &r.TradeNumber, &r.TradingNames,
	); err != nil {
		return Reservation{}, err
	}
	return r, nil
}

func loadPendingByApplication(ctx context.Context, db store.DBTX, application string, forUpdate bool) (Reservation, bool, error) {
	query := `SELECT ` + reservationColumns + `
		FROM identity_record WHERE application = $1 AND state = 'pending'`
	if forUpdate {
		query += " FOR UPDATE"
	}
	r, err := scanReservation(db.QueryRow(ctx, query, application))
	if errors.Is(err, pgx.ErrNoRows) {
		return Reservation{}, false, nil
	}
	if err != nil {
		return Reservation{}, false, fmt.Errorf("load pending identity reservation: %w", err)
	}
	return r, true, nil
}

func loadActiveByParty(ctx context.Context, db store.DBTX, party string, forUpdate bool) (Reservation, bool, error) {
	query := `SELECT ` + reservationColumns + `
		FROM identity_record WHERE party = $1 AND state = 'active'`
	if forUpdate {
		query += " FOR UPDATE"
	}
	r, err := scanReservation(db.QueryRow(ctx, query, party))
	if errors.Is(err, pgx.ErrNoRows) {
		return Reservation{}, false, nil
	}
	if err != nil {
		return Reservation{}, false, fmt.Errorf("load active party identity: %w", err)
	}
	return r, true, nil
}

func findBlockingRecord(ctx context.Context, db store.DBTX, key Key, excludeApplication, excludeParty string) (bool, error) {
	_, found, err := loadBlockingRecord(ctx, db, key, excludeApplication, excludeParty)
	return found, err
}

func loadBlockingRecord(ctx context.Context, db store.DBTX, key Key, excludeApplication, excludeParty string) (Reservation, bool, error) {
	r, err := scanReservation(db.QueryRow(ctx,
		`SELECT `+reservationColumns+` FROM identity_record
		 WHERE kind = $1 AND issuer = $2 AND document_kind = $3 AND number = $4
		   AND state IN ('pending', 'active', 'archived')
		   AND ($5 = '' OR application <> $5)
		   AND ($6 = '' OR party <> $6)`,
		key.Kind, key.Issuer, key.DocumentKind, key.Number, excludeApplication, excludeParty,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return Reservation{}, false, nil
	}
	if err != nil {
		return Reservation{}, false, fmt.Errorf("check identity collision: %w", err)
	}
	return r, true, nil
}

func insertReservation(ctx context.Context, db store.DBTX, r Reservation) (bool, error) {
	tag, err := db.Exec(ctx,
		`INSERT INTO identity_record
		 (reference, kind, issuer, document_kind, number, official_name, alias,
		  birth_date, locality, application, revision, lineage, party, office,
		  state, pack_version, created_at, updated_at, gender, trade_number, trading_names)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21)
		 ON CONFLICT DO NOTHING`,
		r.Reference, r.Key.Kind, r.Key.Issuer, r.Key.DocumentKind, r.Key.Number,
		r.OfficialName, r.TradingName, r.BirthDate, r.Locality, r.Application,
		r.Revision, r.Lineage, r.Party, r.Office, r.State, r.PackVersion,
		r.CreatedAt, r.UpdatedAt, r.Gender, r.TradeNumber, r.TradingNames,
	)
	if err != nil {
		return false, fmt.Errorf("insert identity reservation: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func updateReservationSameKey(ctx context.Context, db store.DBTX, r Reservation) error {
	tag, err := db.Exec(ctx,
		`UPDATE identity_record
		 SET revision = $2, official_name = $3, alias = $4, birth_date = $5,
		     locality = $6, party = $7, office = $8, lineage = $9, updated_at = $10,
		     gender = $11, trade_number = $12, trading_names = $13
		 WHERE reference = $1`,
		r.Reference, r.Revision, r.OfficialName, r.TradingName, r.BirthDate,
		r.Locality, r.Party, r.Office, r.Lineage, r.UpdatedAt, r.Gender, r.TradeNumber, r.TradingNames,
	)
	if err != nil {
		return fmt.Errorf("update identity reservation: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return errors.New("update identity reservation: unexpected row count")
	}
	return nil
}

func swapReservationKey(ctx context.Context, tx pgx.Tx, r Reservation) error {
	if _, err := tx.Exec(ctx, "SAVEPOINT duplicate_reservation_swap"); err != nil {
		return fmt.Errorf("create reservation savepoint: %w", err)
	}
	tag, err := tx.Exec(ctx,
		`UPDATE identity_record
		 SET kind = $2, issuer = $3, document_kind = $4, number = $5,
		     official_name = $6, alias = $7, birth_date = $8, locality = $9,
		     revision = $10, lineage = $11, party = $12, office = $13, updated_at = $14,
		     gender = $15, trade_number = $16, trading_names = $17
		 WHERE reference = $1`,
		r.Reference, r.Key.Kind, r.Key.Issuer, r.Key.DocumentKind, r.Key.Number,
		r.OfficialName, r.TradingName, r.BirthDate, r.Locality, r.Revision,
		r.Lineage, r.Party, r.Office, r.UpdatedAt, r.Gender, r.TradeNumber, r.TradingNames,
	)
	if err != nil {
		if rollbackErr := rollbackReservationSavepoint(ctx, tx); rollbackErr != nil {
			return fmt.Errorf("swap reservation key: %w", errors.Join(err, rollbackErr))
		}
		if isUniqueViolation(err) {
			return ErrDuplicateIdentity
		}
		return fmt.Errorf("swap reservation key: %w", err)
	}
	if _, err := tx.Exec(ctx, "RELEASE SAVEPOINT duplicate_reservation_swap"); err != nil {
		return fmt.Errorf("release reservation savepoint: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return errors.New("swap reservation key: unexpected row count")
	}
	return nil
}

func rollbackReservationSavepoint(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, "ROLLBACK TO SAVEPOINT duplicate_reservation_swap"); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, "RELEASE SAVEPOINT duplicate_reservation_swap")
	return err
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

func updateStateByReference(ctx context.Context, db store.DBTX, reference, fromState, toState, party string, now time.Time) (bool, error) {
	tag, err := db.Exec(ctx,
		`UPDATE identity_record
		 SET state = $2,
		     party = CASE WHEN $3 <> '' THEN $3 ELSE party END,
		     updated_at = $4
		 WHERE reference = $1 AND state = $5`,
		reference, toState, party, now, fromState,
	)
	if err != nil {
		return false, fmt.Errorf("update identity state: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func loadBlockingByPartyKey(ctx context.Context, db store.DBTX, key Key, party string) (Reservation, bool, error) {
	r, err := scanReservation(db.QueryRow(ctx,
		`SELECT `+reservationColumns+`
		 FROM identity_record
		 WHERE kind = $1 AND issuer = $2 AND document_kind = $3 AND number = $4
		   AND party = $5
		   AND state IN ('pending', 'active', 'archived')
		 ORDER BY reference LIMIT 1`,
		key.Kind, key.Issuer, key.DocumentKind, key.Number, party,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return Reservation{}, false, nil
	}
	if err != nil {
		return Reservation{}, false, fmt.Errorf("load excluded party identity: %w", err)
	}
	return r, true, nil
}

func listScreeningRecords(ctx context.Context, db store.DBTX, kind, excludeApplication, excludeLineage, excludeParty string) ([]Reservation, error) {
	rows, err := db.Query(ctx,
		`SELECT `+screeningColumns+`
		 FROM identity_record i
		 WHERE kind = $1
		   AND state IN ('pending', 'active', 'archived', 'rejected')
		   AND application <> $2
		   AND ($3 = '' OR lineage <> $3)
		   AND ($4 = '' OR party <> $4)
		 ORDER BY reference`,
		kind, excludeApplication, excludeLineage, excludeParty,
	)
	if err != nil {
		return nil, fmt.Errorf("list screening records: %w", err)
	}
	defer rows.Close()
	records := make([]Reservation, 0)
	for rows.Next() {
		r, scanErr := scanReservation(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("scan screening record: %w", scanErr)
		}
		records = append(records, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate screening records: %w", err)
	}
	return records, nil
}

type keyMatch struct {
	Reference   string
	State       string
	Application string
}

func listBankKeyMatches(ctx context.Context, db store.DBTX, normalized, excludeParty string) ([]keyMatch, error) {
	return listProfileKeyMatches(ctx, db,
		`upper(replace(replace(coalesce(v.profile->>'bank_reference', ''), ' ', ''), '-', '')) = $1`, normalized, excludeParty)
}

func listLEIKeyMatches(ctx context.Context, db store.DBTX, normalized, excludeParty string) ([]keyMatch, error) {
	return listProfileKeyMatches(ctx, db,
		`upper(replace(replace(coalesce(v.profile->>'lei', ''), ' ', ''), '-', '')) = $1`, normalized, excludeParty)
}

func listProfileKeyMatches(ctx context.Context, db store.DBTX, matchExpr, normalized, excludeParty string) ([]keyMatch, error) {
	if normalized == "" {
		return nil, nil
	}
	rows, err := db.Query(ctx,
		`SELECT i.reference, i.state, i.application
		 FROM identity_record i
		 JOIN party p ON p.reference = i.party
		 JOIN party_profile_version v ON v.party = p.reference AND v.revision = p.revision
		 JOIN taxpayer t ON t.party = p.reference
		 WHERE i.state IN ('active', 'archived')
		   AND t.status IN ('active', 'dormant')
		   AND ($2 = '' OR i.party <> $2)
		   AND `+matchExpr+`
		 ORDER BY i.reference`, normalized, excludeParty,
	)
	if err != nil {
		return nil, fmt.Errorf("list profile key matches: %w", err)
	}
	defer rows.Close()
	out := make([]keyMatch, 0)
	for rows.Next() {
		var m keyMatch
		if scanErr := rows.Scan(&m.Reference, &m.State, &m.Application); scanErr != nil {
			return nil, fmt.Errorf("scan profile key match: %w", scanErr)
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate profile key matches: %w", err)
	}
	return out, nil
}

func insertCandidate(ctx context.Context, db store.DBTX, c Candidate) (bool, error) {
	fields := c.FieldScores
	if fields == nil {
		fields = []NameFieldScore{}
	}
	fieldScores, err := json.Marshal(fields)
	if err != nil {
		return false, fmt.Errorf("encode candidate field scores: %w", err)
	}
	tag, err := db.Exec(ctx,
		`INSERT INTO review_candidate
		 (application, revision, candidate_reference, candidate_kind,
		  candidate_application, criterion, reason, corroboration, score,
		  match_band, field_scores, office, pack_version, created_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
		 ON CONFLICT (application, revision, candidate_reference) DO UPDATE
		 SET criterion = excluded.criterion, reason = excluded.reason, score = excluded.score,
		     candidate_kind = excluded.candidate_kind, match_band = excluded.match_band,
		     corroboration = excluded.corroboration, field_scores = excluded.field_scores,
		     pack_version = excluded.pack_version,
		     resolution = 'open', reviewer = '', resolution_reason = '', resolution_signature = '', resolved_at = NULL
		 WHERE (excluded.criterion = 'exact_identity'
		   AND (review_candidate.criterion <> excluded.criterion OR review_candidate.resolution = 'distinct'))
		    OR (excluded.criterion IN ('name_equal', 'name_similar')
		        AND review_candidate.criterion IN ('name_equal', 'name_similar')
		        AND review_candidate.field_scores IS DISTINCT FROM excluded.field_scores)
		    OR (review_candidate.match_band = 'advisory' AND (
		        excluded.match_band = 'blocking' OR
		        (review_candidate.criterion NOT IN ('email_equal', 'phone_equal')
		         AND excluded.criterion IN ('email_equal', 'phone_equal'))
		    ))`,
		c.Application, c.Revision, c.CandidateReference, c.CandidateKind,
		c.CandidateApplication, c.Criterion, c.Reason, c.Corroboration,
		c.Score, c.MatchBand, fieldScores, c.Office, c.PackVersion, c.CreatedAt,
	)
	if err != nil {
		return false, fmt.Errorf("insert review candidate: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func scanCandidate(scanner rowScanner) (Candidate, error) {
	var c Candidate
	var resolvedAt *time.Time
	var fieldScoresJSON []byte
	if err := scanner.Scan(
		&c.Application, &c.Revision, &c.CandidateReference, &c.CandidateKind,
		&c.CandidateApplication, &c.Criterion, &c.Reason, &c.Corroboration,
		&c.Score, &c.MatchBand, &fieldScoresJSON,
		&c.Office, &c.Resolution, &c.Reviewer, &c.ResolutionReason, &c.ResolutionSignature,
		&resolvedAt, &c.PackVersion, &c.CreatedAt,
	); err != nil {
		return Candidate{}, err
	}
	if c.Corroboration == nil {
		c.Corroboration = []string{}
	}
	if err := json.Unmarshal(fieldScoresJSON, &c.FieldScores); err != nil {
		return Candidate{}, err
	}
	c.ResolvedAt = resolvedAt
	return c, nil
}

func listCandidates(ctx context.Context, db store.DBTX, application string, revision int) ([]Candidate, error) {
	rows, err := db.Query(ctx,
		`SELECT `+candidateColumns+`
		 FROM review_candidate
		 WHERE application = $1 AND revision = $2
		 ORDER BY candidate_reference`,
		application, revision,
	)
	if err != nil {
		return nil, fmt.Errorf("list review candidates: %w", err)
	}
	defer rows.Close()
	out := make([]Candidate, 0)
	for rows.Next() {
		c, scanErr := scanCandidate(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("scan review candidate: %w", scanErr)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate review candidates: %w", err)
	}
	return out, nil
}

func loadCandidateForUpdate(ctx context.Context, tx pgx.Tx, application string, revision int, reference string) (Candidate, bool, error) {
	c, err := scanCandidate(tx.QueryRow(ctx,
		`SELECT `+candidateColumns+`
		 FROM review_candidate
		 WHERE application = $1 AND revision = $2 AND candidate_reference = $3
		 FOR UPDATE`,
		application, revision, reference,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return Candidate{}, false, nil
	}
	if err != nil {
		return Candidate{}, false, fmt.Errorf("load review candidate: %w", err)
	}
	return c, true, nil
}

type candidateResolution struct {
	application string
	revision    int
	reference   string
	resolution  string
	reviewer    string
	signature   string
	reason      string
	now         time.Time
}

func resolveCandidateUpdate(ctx context.Context, db store.DBTX, p candidateResolution) (bool, error) {
	tag, err := db.Exec(ctx,
		`UPDATE review_candidate
		 SET resolution = $4, reviewer = $5, resolution_reason = $6, resolved_at = $7, resolution_signature = $8
		 WHERE application = $1 AND revision = $2 AND candidate_reference = $3
		   AND resolution = 'open'`,
		p.application, p.revision, p.reference, p.resolution, p.reviewer, p.reason, p.now, p.signature,
	)
	if err != nil {
		return false, fmt.Errorf("resolve review candidate: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}
