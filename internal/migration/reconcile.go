package migration

import (
	"context"
	"encoding/hex"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// SourceManifest captures the parsed source before any rows are applied.
type SourceManifest struct {
	Source      string   `json:"source"`
	Fingerprint string   `json:"fingerprint"`
	Count       int      `json:"count"`
	RowKeys     []string `json:"row_keys"`
}

func newManifest(source string, digest []byte, rows []batchRow) *SourceManifest {
	m := &SourceManifest{Source: source, Fingerprint: hex.EncodeToString(digest), Count: len(rows), RowKeys: make([]string, len(rows))}
	for i, row := range rows {
		m.RowKeys[i] = row.key()
	}
	return m
}

// ReconcileRequest selects a detailed or identifier-free report.
type ReconcileRequest struct {
	SourceManifest
	AggregateOnly bool `json:"aggregate_only"`
}

// Discrepancy identifies a batch or row check that prevents cutover.
type Discrepancy struct {
	Key    string `json:"row_key,omitempty"`
	Reason string `json:"reason"`
}

// Reconciliation counts staged outcomes even when their evidence is inconsistent.
type Reconciliation struct {
	Cutoff           time.Time     `json:"cutoff"`
	Complete         bool          `json:"complete"`
	Total            int           `json:"total"`
	Admitted         int           `json:"admitted"`
	Quarantined      int           `json:"quarantined"`
	Skipped          int           `json:"skipped"`
	Failed           int           `json:"failed"`
	Pending          int           `json:"pending"`
	DiscrepancyCount int           `json:"discrepancy_count"`
	Discrepancies    []Discrepancy `json:"discrepancies,omitempty"`
}

type reconciliationRow struct {
	Key, Status, Reference string
	Duplicate              bool
	SourceTIN, AssignedTIN string
	Linked, SkipApproved   bool
}

// Reconcile audits the read in the same transaction as the scoped batch check.
func (s *Service) Reconcile(ctx context.Context, actor auth.Principal, id string, in ReconcileRequest) (Reconciliation, error) {
	c := batchCommand{actor, id, in.Source}
	var out Reconciliation
	err := s.batchTx(ctx, c, func(tx pgx.Tx, b storedBatch) error {
		if in.Fingerprint == "" || in.RowKeys == nil || in.Count < 0 {
			return domain.ErrBadRequest
		}
		cutoff := s.clock.Now().UTC()
		rows, err := reconciliationRows(ctx, tx, c.source)
		if err != nil {
			return err
		}
		out = in.compare(b.digest, rows, cutoff)
		return s.audit.RecordRead(ctx, tx, audit.Event{
			Actor: actor.ID, Office: string(actor.Office), Channel: channelForActor(actor), Purpose: importPurpose,
			Correlation: id, Target: "migration-" + c.source, TargetKind: batchKind, Reason: "migration_reconcile",
		})
	})
	if err != nil {
		return Reconciliation{}, err
	}
	return out, nil
}

func (in ReconcileRequest) compare(digest []byte, rows []reconciliationRow, cutoff time.Time) Reconciliation {
	out := Reconciliation{Cutoff: cutoff, Total: len(rows)}
	flag := func(key, reason string) {
		out.DiscrepancyCount++
		if !in.AggregateOnly {
			out.Discrepancies = append(out.Discrepancies, Discrepancy{key, reason})
		}
	}
	if in.Fingerprint != hex.EncodeToString(digest) {
		flag("", "fingerprint_mismatch")
	}
	if in.Count != len(rows) || in.Count != len(in.RowKeys) {
		flag("", "count_mismatch")
	}
	expected := make(map[string]bool, len(in.RowKeys))
	for _, key := range in.RowKeys {
		if _, ok := expected[key]; ok {
			flag(key, "duplicate_key")
		}
		expected[key] = false
	}
	for _, row := range rows {
		if _, ok := expected[row.Key]; !ok {
			flag(row.Key, "unexpected_row")
		}
		expected[row.Key] = true
		out.checkRow(row, flag)
	}
	for _, key := range in.RowKeys {
		if !expected[key] {
			flag(key, "missing_row")
			expected[key] = true
		}
	}
	out.Complete = out.DiscrepancyCount == 0
	return out
}

func (out *Reconciliation) checkRow(row reconciliationRow, flag func(string, string)) {
	if row.Duplicate {
		flag(row.Key, "duplicate_target")
	}
	if row.SkipApproved != (row.Status == skipped) {
		flag(row.Key, "skip_mismatch")
	}
	switch row.Status {
	case StatusAdmitted:
		out.Admitted++
		if row.AssignedTIN == "" || row.AssignedTIN != strings.TrimSpace(row.SourceTIN) {
			flag(row.Key, "tin_mismatch")
		}
	case StatusQuarantined:
		out.Quarantined++
		if !row.Linked {
			flag(row.Key, "quarantine_mismatch")
		}
	case skipped:
		out.Skipped++
		if row.Reference != "" {
			flag(row.Key, "unexpected_target")
		}
	case StatusFailed:
		out.Failed++
		flag(row.Key, StatusFailed)
	case pending:
		out.Pending++
		flag(row.Key, pending)
	default:
		flag(row.Key, "unknown_status")
	}
}
