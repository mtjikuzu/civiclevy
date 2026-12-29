package payments

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	reportStateBuilding  = "building"
	reportStateComplete  = "complete"
	reportSnapshotsTable = "payments.report_snapshot"
	reportEmptyRows      = "[]"
	reportCSVMediaType   = "text/csv"
	reportCSVCharset     = "text/csv; charset=utf-8"
	reportFilenamePrefix = `attachment; filename="payment-report-`
)

const reportSnapshotColumns = `kind, to_char(day, 'YYYY-MM-DD'), state, pack_version,
	run_id, rows, built_at, revision`

var reportMetadataColumns = []string{"kind", "day", "built_at", "run_id"}

// ReportSnapshot is one stored Payments report build for a kind and day.
type ReportSnapshot struct {
	Kind        string
	Day         string
	State       string
	PackVersion string
	RunID       int64
	Rows        json.RawMessage
	BuiltAt     *time.Time
	Revision    int
}

// ReportView is a published Payments report snapshot with the day it was
// built for and the run that built it.
type ReportView struct {
	Kind    string          `json:"kind"`
	Day     string          `json:"day"`
	BuiltAt time.Time       `json:"built_at"`
	RunID   int64           `json:"run_id"`
	Rows    json.RawMessage `json:"rows"`
}

func scanReportSnapshot(row pgx.Row) (ReportSnapshot, error) {
	var snap ReportSnapshot
	var raw []byte
	err := row.Scan(&snap.Kind, &snap.Day, &snap.State, &snap.PackVersion,
		&snap.RunID, &raw, &snap.BuiltAt, &snap.Revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return ReportSnapshot{}, domain.ErrNotFound
	}
	if err != nil {
		return ReportSnapshot{}, err
	}
	if len(raw) == 0 {
		raw = []byte(reportEmptyRows)
	}
	snap.Rows = json.RawMessage(raw)
	return snap, nil
}

func loadReportSnapshot(ctx context.Context, tx pgx.Tx, kind, day string) (ReportSnapshot, error) {
	args := []any{kind, reportStateComplete}
	query := `SELECT ` + reportSnapshotColumns + ` FROM ` + reportSnapshotsTable +
		` WHERE kind=$1 AND state=$2`
	if day != "" {
		query += ` AND day=$3::date`
		args = append(args, day)
	} else {
		query += ` ORDER BY day DESC LIMIT 1`
	}
	return scanReportSnapshot(tx.QueryRow(ctx, query, args...))
}

func openReportSnapshot(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack,
	kind, day string, runID int64,
) (ReportSnapshot, error) {
	_, err := tx.Exec(ctx, `INSERT INTO `+reportSnapshotsTable+`
		(kind, day, state, pack_version, run_id, rows)
		VALUES ($1, $2::date, $3, $4, $5, '[]'::jsonb)
		ON CONFLICT (kind, day) DO NOTHING`,
		kind, day, reportStateBuilding, pack.Edition, runID)
	if err != nil {
		return ReportSnapshot{}, err
	}
	snap, err := scanReportSnapshot(tx.QueryRow(ctx, `SELECT `+reportSnapshotColumns+`
		FROM `+reportSnapshotsTable+` WHERE kind=$1 AND day=$2::date FOR UPDATE`, kind, day))
	if errors.Is(err, domain.ErrNotFound) {
		return ReportSnapshot{}, errors.New("report snapshot disappeared")
	}
	return snap, err
}

func completeReportSnapshot(ctx context.Context, tx pgx.Tx, snap ReportSnapshot,
	runID int64, at time.Time, rows json.RawMessage,
) error {
	if len(rows) == 0 {
		rows = json.RawMessage(reportEmptyRows)
	}
	tag, err := tx.Exec(ctx, `UPDATE `+reportSnapshotsTable+`
		SET state=$3, rows=$4, built_at=$5, run_id=$6, revision=revision+1
		WHERE kind=$1 AND day=$2::date AND state=$7`,
		snap.Kind, snap.Day, reportStateComplete, []byte(rows), at, runID, reportStateBuilding)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return domain.ErrConflict
	}
	return nil
}

func formatReportView(snap ReportSnapshot) (ReportView, error) {
	if snap.State != reportStateComplete || snap.BuiltAt == nil {
		return ReportView{}, errors.New("report snapshot is not complete")
	}
	rows, err := normalizeReportRows(snap.Rows)
	if err != nil {
		return ReportView{}, err
	}
	return ReportView{
		Kind: snap.Kind, Day: snap.Day, BuiltAt: snap.BuiltAt.UTC(),
		RunID: snap.RunID, Rows: rows,
	}, nil
}

func normalizeReportRows(raw json.RawMessage) (json.RawMessage, error) {
	if len(raw) == 0 {
		return json.RawMessage(reportEmptyRows), nil
	}
	var rows []map[string]any
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, fmt.Errorf("report snapshot rows: %w", err)
	}
	if rows == nil {
		return json.RawMessage(reportEmptyRows), nil
	}
	return raw, nil
}

func encodeReportCSV(view ReportView) ([]byte, error) {
	rows, err := decodeReportRows(view.Rows)
	if err != nil {
		return nil, err
	}
	columns := reportRowColumns(rows)
	var buf bytes.Buffer
	writer := csv.NewWriter(&buf)
	if err := writer.Write(append(append([]string(nil), reportMetadataColumns...), columns...)); err != nil {
		return nil, err
	}
	if err := writeReportCSVRows(writer, view, rows, columns); err != nil {
		return nil, err
	}
	writer.Flush()
	if err := writer.Error(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func writeReportCSVRows(writer *csv.Writer, view ReportView,
	rows []map[string]any, columns []string,
) error {
	if len(rows) == 0 {
		return writer.Write(reportMetadataValues(view))
	}
	for _, row := range rows {
		if err := writer.Write(reportCSVRecord(view, row, columns)); err != nil {
			return err
		}
	}
	return nil
}

func decodeReportRows(raw json.RawMessage) ([]map[string]any, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var rows []map[string]any
	if err := decoder.Decode(&rows); err != nil {
		return nil, fmt.Errorf("report rows: %w", err)
	}
	return rows, nil
}

func reportRowColumns(rows []map[string]any) []string {
	seen := make(map[string]bool)
	for _, row := range rows {
		for key := range row {
			if slices.Contains(reportMetadataColumns, key) {
				continue
			}
			seen[key] = true
		}
	}
	columns := make([]string, 0, len(seen))
	for key := range seen {
		columns = append(columns, key)
	}
	sort.Strings(columns)
	return columns
}

func reportMetadataValues(view ReportView) []string {
	builtAt := view.BuiltAt.UTC()
	return []string{
		view.Kind, view.Day, builtAt.Format(time.RFC3339Nano),
		strconv.FormatInt(view.RunID, 10),
	}
}

func reportCSVRecord(view ReportView, row map[string]any, columns []string) []string {
	record := reportMetadataValues(view)
	for _, column := range columns {
		record = append(record, reportCSVValue(row[column]))
	}
	return record
}

func reportCSVValue(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return typed
	case json.Number:
		return typed.String()
	case bool:
		return strconv.FormatBool(typed)
	default:
		raw, err := json.Marshal(typed)
		if err != nil {
			return ""
		}
		return string(raw)
	}
}
