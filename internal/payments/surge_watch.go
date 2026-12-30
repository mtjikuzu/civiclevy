package payments

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	surgeAlertTargetKind    = "surge_alert"
	surgeAlertAction        = "surge_alert_raised"
	surgeAlertReason        = "claim_count_above_baseline"
	surgeCheckpointPrefix   = "tax:"
	surgeWindow             = time.Hour
	surgeAlertChangedField  = "claim_count"
	surgeAlertScheduleField = "baseline"
)

type surgeAlert struct {
	TaxType     string    `json:"tax_type"`
	ClaimCount  int64     `json:"claim_count"`
	Baseline    int64     `json:"baseline"`
	WindowStart time.Time `json:"window_start"`
	WindowEnd   time.Time `json:"window_end"`
}

type surgeWatch struct {
	pack   *countrypack.Pack
	writer *audit.Writer
}

// next records one alert per tax type whose claim count in the hour before
// the run cutoff exceeds the pack baseline, then advances the checkpoint.
func (w surgeWatch) next(ctx context.Context, tx pgx.Tx, run JobRun) (string, error) {
	after, err := surgeCheckpoint(run.Checkpoint)
	if err != nil {
		return "", err
	}
	windowEnd := run.Cutoff.UTC()
	windowStart := windowEnd.Add(-surgeWindow)
	taxType, count, found, err := nextSurgeTaxType(ctx, tx, windowStart, windowEnd, after)
	if err != nil || !found {
		return "", err
	}
	key := surgeCheckpointPrefix + taxType
	baseline := int64(w.pack.SurgeBaselineClaims())
	if baseline <= 0 || count <= baseline {
		return key, nil
	}
	target := "surge:" + taxType + ":" + windowEnd.Format(time.RFC3339)
	exists, err := surgeAlertExists(ctx, tx, target)
	if err != nil || exists {
		return key, err
	}
	alert := surgeAlert{
		TaxType: taxType, ClaimCount: count, Baseline: baseline,
		WindowStart: windowStart, WindowEnd: windowEnd,
	}
	err = WriteHistory(ctx, tx, w.writer, HistoryChange{
		Record: audit.HistoryRecord{
			Target: target, TargetKind: surgeAlertTargetKind, Action: surgeAlertAction,
			Actor: domain.PrincipalID(Source), Channel: audit.ChannelService,
			ChangedFields: []string{surgeAlertChangedField}, Reason: surgeAlertReason,
			Purpose: surgeAlertTargetKind, BasisReference: w.pack.Edition, TaxType: taxType,
			CorrelationReference: "payments-job-" + strconv.FormatInt(run.ID, 10),
			Metadata: map[string]any{
				"tax_type": taxType, "claim_count": count, surgeAlertScheduleField: baseline,
				"window_start": windowStart, "window_end": windowEnd,
			},
		},
		After: alert, JobRun: strconv.FormatInt(run.ID, 10),
	})
	return key, err
}

func surgeCheckpoint(checkpoint string) (string, error) {
	if checkpoint == "" {
		return "", nil
	}
	after, ok := strings.CutPrefix(checkpoint, surgeCheckpointPrefix)
	if !ok || after == "" {
		return "", fmt.Errorf("payments surge watch checkpoint %q is invalid", checkpoint)
	}
	return after, nil
}

func nextSurgeTaxType(ctx context.Context, tx pgx.Tx, from, to time.Time,
	after string,
) (string, int64, bool, error) {
	var taxType string
	var count int64
	err := tx.QueryRow(ctx, `SELECT tax_type,count(*) FROM payments.refund_claim
		WHERE created_at >= $1 AND created_at < $2 AND tax_type > $3
		GROUP BY tax_type ORDER BY tax_type LIMIT 1`, from, to, after).Scan(&taxType, &count)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", 0, false, nil
	}
	if err != nil {
		return "", 0, false, err
	}
	return taxType, count, true, nil
}

func surgeAlertExists(ctx context.Context, tx pgx.Tx, target string) (bool, error) {
	var exists bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM core.history_record
		WHERE target_kind=$1 AND target=$2 AND action=$3)`,
		surgeAlertTargetKind, target, surgeAlertAction).Scan(&exists)
	return exists, err
}
