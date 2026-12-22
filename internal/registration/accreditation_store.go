package registration

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/store"
)

func insertAccreditationExemption(ctx context.Context, db store.DBTX, a accreditationRecord, now time.Time) error {
	_, err := db.Exec(ctx,
		`INSERT INTO accreditation_exemption
		 (reference, party, taxpayer, subtype, accreditation_no, exemption_scope,
		  valid_start, valid_end, state, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7::date, $8::date, $9, $10, $10)`,
		a.Reference, a.Party, a.Taxpayer, a.Subtype, a.AccreditationNo, a.ExemptionScope,
		a.ValidStart, a.ValidEnd, a.State, now,
	)
	if err != nil {
		return fmt.Errorf("insert accreditation exemption: %w", err)
	}
	return nil
}

func upsertSuppressedFilingSignal(ctx context.Context, db store.DBTX, partyRef, taxType, exemption string,
	now time.Time) error {
	_, err := db.Exec(ctx,
		`INSERT INTO filing_signal (party, tax_type, state, exemption, updated_at)
		 VALUES ($1, $2, $3, $4, $5)
		 ON CONFLICT (party, tax_type) DO UPDATE
		 SET state = EXCLUDED.state, exemption = EXCLUDED.exemption, updated_at = EXCLUDED.updated_at`,
		partyRef, taxType, FilingSignalSuppressed, exemption, now,
	)
	if err != nil {
		return fmt.Errorf("suppress filing signal: %w", err)
	}
	return nil
}

func restoreFilingSignalsForExemption(ctx context.Context, db store.DBTX, partyRef, exemption string,
	now time.Time) error {
	_, err := db.Exec(ctx,
		`UPDATE filing_signal
		 SET state = $3, exemption = '', updated_at = $4
		 WHERE party = $1 AND exemption = $2`,
		partyRef, exemption, FilingSignalActive, now,
	)
	if err != nil {
		return fmt.Errorf("restore filing signal: %w", err)
	}
	return nil
}

func suspendAccreditationRow(ctx context.Context, db store.DBTX, reference string, now time.Time) (bool, error) {
	tag, err := db.Exec(ctx,
		`UPDATE accreditation_exemption
		 SET revision = revision + 1, state = $2, suspended_at = $3, updated_at = $3
		 WHERE reference = $1 AND state = $4`,
		reference, accreditationStateSuspend, now, accreditationStateActive,
	)
	if err != nil {
		return false, fmt.Errorf("suspend accreditation exemption: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func loadDueAccreditationExpiries(ctx context.Context, db store.DBTX, day string) ([]accreditationRecord, error) {
	rows, err := db.Query(ctx,
		`SELECT a.reference, a.party, a.taxpayer, a.subtype, a.accreditation_no,
		        a.exemption_scope, to_char(a.valid_start, 'YYYY-MM-DD'),
		        to_char(a.valid_end, 'YYYY-MM-DD'), p.revision
		 FROM accreditation_exemption a
		 JOIN party p ON p.reference = a.party
		 WHERE a.state = $2
		   AND a.valid_end <= $1::date
		   AND NOT EXISTS (
		       SELECT 1 FROM accreditation_exemption r
		       WHERE r.party = a.party AND r.state = $2
                 AND (r.subtype = a.subtype OR (a.subtype NOT LIKE 'programme:%' AND r.subtype NOT LIKE 'programme:%'))
		         AND r.reference <> a.reference AND r.valid_end > a.valid_end)
		 ORDER BY a.valid_end, a.reference
		 FOR UPDATE OF a`,
		day, accreditationStateActive,
	)
	if err != nil {
		return nil, fmt.Errorf("load due accreditation expiries: %w", err)
	}
	defer rows.Close()
	out := make([]accreditationRecord, 0)
	for rows.Next() {
		var a accreditationRecord
		if err := rows.Scan(&a.Reference, &a.Party, &a.Taxpayer, &a.Subtype,
			&a.AccreditationNo, &a.ExemptionScope, &a.ValidStart, &a.ValidEnd, &a.PartyRevision); err != nil {
			return nil, fmt.Errorf("scan due accreditation expiry: %w", err)
		}
		a.State = accreditationStateActive
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate due accreditation expiries: %w", err)
	}
	return out, nil
}

func loadCurrentAccreditation(ctx context.Context, db store.DBTX, partyRef string) (*AccreditationView, error) {
	var out AccreditationView
	err := db.QueryRow(ctx,
		`SELECT reference, subtype, accreditation_no, exemption_scope,
		        to_char(valid_start, 'YYYY-MM-DD'), to_char(valid_end, 'YYYY-MM-DD'),
		        state, suspended_at, revision
		 FROM accreditation_exemption
		 WHERE party = $1 AND subtype NOT LIKE 'programme:%'
		 ORDER BY valid_end DESC, created_at DESC, reference DESC
		 LIMIT 1`, partyRef,
	).Scan(&out.Reference, &out.Subtype, &out.AccreditationNo, &out.ExemptionScope,
		&out.ValidStart, &out.ValidEnd, &out.State, &out.SuspendedAt, &out.Revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load current accreditation: %w", err)
	}
	return &out, nil
}

func loadFilingSignals(ctx context.Context, db store.DBTX, partyRef string) ([]FilingSignal, error) {
	rows, err := db.Query(ctx,
		`SELECT party, tax_type, state, exemption, updated_at
		 FROM filing_signal
		 WHERE party = $1
		 ORDER BY tax_type`, partyRef,
	)
	if err != nil {
		return nil, fmt.Errorf("load filing signals: %w", err)
	}
	defer rows.Close()
	out := make([]FilingSignal, 0)
	for rows.Next() {
		var s FilingSignal
		if err := rows.Scan(&s.Party, &s.TaxType, &s.State, &s.Exemption, &s.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan filing signal: %w", err)
		}
		s.UpdatedAt = s.UpdatedAt.UTC()
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate filing signals: %w", err)
	}
	return out, nil
}
