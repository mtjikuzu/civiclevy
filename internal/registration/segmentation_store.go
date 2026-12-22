package registration

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const segmentationSelect = `SELECT party, profile_revision, application, pack_version,
       outcome, size, service_group, rule_id, reasons,
       size_rule_id, size_threshold, size_reasons,
       service_group_rule_id, service_group_threshold, service_group_reasons,
       comparisons, recorded_at
FROM segmentation_decision`

func scanSegmentationRecord(scanner rowScanner) (SegmentationRecord, error) {
	var record SegmentationRecord
	err := scanner.Scan(
		&record.Party, &record.ProfileRevision, &record.Application, &record.PackVersion,
		&record.Outcome, &record.Size, &record.ServiceGroup, &record.RuleID, &record.Reasons,
		&record.SizeDecision.RuleID, &record.SizeDecision.Threshold, &record.SizeDecision.Reasons,
		&record.ServiceGroupDecision.RuleID, &record.ServiceGroupDecision.Threshold,
		&record.ServiceGroupDecision.Reasons, &record.Comparisons, &record.RecordedAt,
	)
	record.SizeDecision.Size = record.Size
	record.ServiceGroupDecision.ServiceGroup = record.ServiceGroup
	return record, err
}

func insertSegmentationDecision(ctx context.Context, db store.DBTX, record SegmentationRecord) error {
	_, err := db.Exec(ctx,
		`INSERT INTO segmentation_decision
		 (party, profile_revision, application, pack_version, outcome, size, service_group,
		  rule_id, reasons, size_rule_id, size_threshold, size_reasons,
		  service_group_rule_id, service_group_threshold, service_group_reasons, comparisons, recorded_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17)`,
		record.Party, record.ProfileRevision, record.Application, record.PackVersion,
		record.Outcome, record.Size, record.ServiceGroup, record.RuleID, record.Reasons,
		record.SizeDecision.RuleID, record.SizeDecision.Threshold, record.SizeDecision.Reasons,
		record.ServiceGroupDecision.RuleID, record.ServiceGroupDecision.Threshold,
		record.ServiceGroupDecision.Reasons, record.Comparisons, record.RecordedAt,
	)
	if err != nil {
		return fmt.Errorf("insert segmentation decision: %w", err)
	}
	return nil
}

func loadCurrentSegmentation(ctx context.Context, db store.DBTX, partyRef string) (SegmentationRecord, bool, error) {
	record, err := scanSegmentationRecord(db.QueryRow(ctx,
		segmentationSelect+` WHERE party = $1 ORDER BY profile_revision DESC, id DESC LIMIT 1`, partyRef))
	if errors.Is(err, pgx.ErrNoRows) {
		return SegmentationRecord{}, false, nil
	}
	if err != nil {
		return SegmentationRecord{}, false, fmt.Errorf("load current segmentation: %w", err)
	}
	return record, true, nil
}

func loadSegmentationByRevision(ctx context.Context, db store.DBTX, partyRef string, revision int) (SegmentationRecord, bool, error) {
	record, err := scanSegmentationRecord(db.QueryRow(ctx,
		segmentationSelect+` WHERE party = $1 AND profile_revision = $2 ORDER BY id DESC LIMIT 1`,
		partyRef, revision))
	if errors.Is(err, pgx.ErrNoRows) {
		return SegmentationRecord{}, false, nil
	}
	if err != nil {
		return SegmentationRecord{}, false, fmt.Errorf("load segmentation revision: %w", err)
	}
	return record, true, nil
}

func loadSegmentationHistory(ctx context.Context, db store.DBTX, partyRef string) ([]SegmentationRecord, error) {
	rows, err := db.Query(ctx,
		segmentationSelect+` WHERE party = $1 ORDER BY profile_revision ASC, id ASC`, partyRef)
	if err != nil {
		return nil, fmt.Errorf("load segmentation history: %w", err)
	}
	defer rows.Close()
	records := []SegmentationRecord{}
	for rows.Next() {
		record, err := scanSegmentationRecord(rows)
		if err != nil {
			return nil, fmt.Errorf("scan segmentation history: %w", err)
		}
		records = append(records, record)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate segmentation history: %w", err)
	}
	return records, nil
}

func loadSegmentationAssessment(ctx context.Context, db store.DBTX, partyRef string, facts *countrypack.SegmentationFacts) error {
	err := db.QueryRow(ctx, `SELECT COALESCE(assessed_turnover::text,''), COALESCE(tax_paid::text,'')
        FROM segmentation_assessment WHERE party = $1`, partyRef).Scan(&facts.AssessedTurnover, &facts.TaxPaid)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	return err
}
