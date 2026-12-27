package accounting

import (
	"context"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const accountingJobTargetKind = "accounting_job"

type jobReader struct {
	db    *Store
	clock clock.Clock
	roles []string
}

type jobQuery struct {
	id     int64
	kind   string
	before int64
}

func (s jobReader) mayRead(p auth.Principal) bool {
	for _, role := range s.roles {
		if p.HasRole(auth.Role(role)) {
			return true
		}
	}
	return false
}

func (s jobReader) read(ctx context.Context, p auth.Principal, requestID string, q jobQuery) ([]JobRun, error) {
	var runs []JobRun
	err := s.readProgress(ctx, p, requestID, accountingJobTargetKind, func(tx pgx.Tx, event *audit.Event) error {
		var err error
		runs, err = readJobs(ctx, tx, q, s.clock.Now())
		if err != nil {
			return err
		}
		if q.id != 0 {
			if len(runs) == 0 {
				return domain.ErrNotFound
			}
			event.Target = "accounting-job-" + strconv.FormatInt(q.id, 10)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return runs, nil
}

func (s jobReader) readProgress(ctx context.Context, p auth.Principal, requestID, kind string,
	read func(pgx.Tx, *audit.Event) error,
) error {
	if s.db == nil || s.clock == nil {
		return domain.ErrUnavailable
	}
	writer := audit.NewWriter(s.clock)
	event := audit.Event{Actor: p.ID, Office: string(p.Office), Channel: audit.ChannelStaff,
		Purpose: audit.PurposeReadProgress, Correlation: requestID,
		TargetKind: kind, Target: kind}
	allowed := s.mayRead(p)
	err := s.db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if !allowed {
			event.Reason = string(domain.ReasonRoleMissing)
			return writer.RecordReadDenied(ctx, tx, event)
		}
		if err := read(tx, &event); err != nil {
			return err
		}
		return writer.RecordRead(ctx, tx, event)
	})
	if err != nil {
		return err
	}
	if !allowed {
		return domain.NewForbidden(domain.ReasonRoleMissing, "/roles", "An accounting role is required.")
	}
	return nil
}

func (s jobReader) readImport(ctx context.Context, p auth.Principal, requestID string) (ImportProgress, error) {
	var progress ImportProgress
	err := s.readProgress(ctx, p, requestID, "accounting_import", func(tx pgx.Tx, _ *audit.Event) error {
		var err error
		progress, err = readImportProgress(ctx, tx)
		return err
	})
	return progress, err
}
