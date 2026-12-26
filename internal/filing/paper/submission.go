package paper

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/filing"
)

type captureResult struct {
	ref     string
	version int
}

type captureTx struct {
	pgx.Tx
	result captureResult
}

// A final pass and a final resolution share the same commit boundary. As
// with digital submission, assessment can retry independently after commit.
func (s *Service) withCaptureTx(ctx context.Context, save func(context.Context, *captureTx) error) error {
	var tx captureTx
	err := s.store.WithTx(ctx, func(ctx context.Context, db pgx.Tx) error {
		tx = captureTx{Tx: db}
		return save(ctx, &tx)
	})
	if err == nil && tx.result.ref != "" {
		filing.NewAssessmentService(s.store, s.pack, s.clock).AfterSubmission(ctx, tx.result.ref, tx.result.version)
	}
	return err
}

func (s *Service) finishCapture(ctx context.Context, tx *captureTx, actor auth.Principal, doc captureDocument) (captureDocument, error) {
	content, err := capturedContent(ctx, tx, doc.reference)
	if err != nil {
		return captureDocument{}, err
	}
	returns := filing.NewReturnService(s.store, s.pack, s.clock)
	tx.result.ref, tx.result.version, err = returns.SubmitCaptured(ctx, tx, actor, doc.obligation, doc.stampDate, content)
	if err != nil {
		return captureDocument{}, err
	}
	doc.result = tx.result
	return moveCaptureDocument(ctx, tx, doc, captureStateCaptured)
}

// Use the first immutable pass as the base. Every difference, including a
// value present only on the second pass, has a supervisor decision by now.
func capturedContent(ctx context.Context, tx pgx.Tx, document string) (filing.ReturnDraftContent, error) {
	var content filing.ReturnDraftContent
	var choices map[string]json.RawMessage
	err := tx.QueryRow(ctx, `SELECT content, (SELECT jsonb_object_agg(pointer, resolved_value)
		FROM capture_discrepancy WHERE document = $1)
		FROM capture_attempt WHERE document = $1 AND pass_no = 1`, document).Scan(&content, &choices)
	if err != nil {
		return content, fmt.Errorf("read completed capture: %w", err)
	}
	for pointer, value := range choices {
		if err := applyCaptureChoice(&content, pointer, value); err != nil {
			return content, err
		}
	}
	// Compact only after applying every one-based row pointer.
	for code, rows := range content.Schedules {
		content.Schedules[code] = slices.DeleteFunc(rows, func(row map[string]json.RawMessage) bool { return row == nil })
	}
	return content, nil
}

var captureToken = strings.NewReplacer("~1", "/", "~0", "~")

func applyCaptureChoice(content *filing.ReturnDraftContent, pointer string, value json.RawMessage) error {
	parts := strings.Split(pointer, "/")
	switch {
	case len(parts) == 3 && parts[1] == "fields":
		setCaptureValue(content.Fields, captureToken.Replace(parts[2]), value)
	case len(parts) == 6 && parts[1] == "schedules" && parts[3] == "rows":
		n, err := strconv.Atoi(parts[4])
		if err != nil || n < 1 {
			return fmt.Errorf("invalid capture row pointer %q", pointer)
		}
		setScheduleChoice(content, captureToken.Replace(parts[2]), n, captureToken.Replace(parts[5]), value)
	default:
		return fmt.Errorf("invalid capture pointer %q", pointer)
	}
	return nil
}

func setCaptureValue(row map[string]json.RawMessage, key string, value json.RawMessage) {
	if string(value) == jsonNull {
		delete(row, key)
	} else {
		row[key] = value
	}
}

func setScheduleChoice(content *filing.ReturnDraftContent, code string, n int, key string, value json.RawMessage) {
	if content.Schedules == nil {
		content.Schedules = make(map[string][]map[string]json.RawMessage)
	}
	rows := content.Schedules[code]
	for len(rows) < n {
		rows = append(rows, nil)
	}
	row := rows[n-1]
	if row == nil {
		row = make(map[string]json.RawMessage)
	}
	setCaptureValue(row, key, value)
	// Mark a removed row separately from an empty row keyed on both passes.
	if len(row) == 0 {
		row = nil
	}
	rows[n-1] = row
	content.Schedules[code] = rows
}
