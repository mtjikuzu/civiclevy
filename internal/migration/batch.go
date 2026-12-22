package migration

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"math"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const batchKind = "migration-batch"
const importPurpose = "migration_import"

type batchCommand struct {
	actor             auth.Principal
	requestID, source string
}

func (s *Service) event(ctx context.Context, tx pgx.Tx, c batchCommand, action, reason string, metadata map[string]any) error {
	return s.audit.WriteHistory(ctx, tx, audit.HistoryRecord{
		Target: "migration-" + c.source, TargetKind: batchKind, Action: action, Reason: reason, Metadata: metadata,
		Actor: c.actor.ID, Office: string(c.actor.Office), Channel: channelForActor(c.actor),
		Outcome: outcomeSuccess, Purpose: importPurpose, CorrelationReference: c.requestID, BasisReference: s.pack.Edition,
	})
}

func (s *Service) refuseBatch(ctx context.Context, tx pgx.Tx, c batchCommand, err error, out *error) error {
	var reason string
	switch {
	case errors.Is(err, domain.ErrForbidden):
		reason = "forbidden"
	case errors.Is(err, domain.ErrBadRequest):
		reason = "invalid_batch"
	case errors.Is(err, domain.ErrConflict):
		reason = "batch_conflict"
	case errors.Is(err, domain.ErrNotFound):
		reason = "not_found"
	default:
		return err
	}
	*out = err
	return s.recordRefusalFor(ctx, tx, c.actor, c.requestID, batchKind, importPurpose, reason)
}

func (s *Service) batchTx(ctx context.Context, c batchCommand, fn func(pgx.Tx, storedBatch) error) error {
	var refused error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if s.authorize(c.actor) != nil || !s.validStaffOffice(c.actor) {
			return s.refuseBatch(ctx, tx, c, domain.ErrForbidden, &refused)
		}
		if strings.TrimSpace(c.source) == "" {
			return s.refuseBatch(ctx, tx, c, domain.ErrBadRequest, &refused)
		}
		b, err := loadBatch(ctx, tx, c.source)
		if err == nil {
			err = b.check(c, s.pack.Edition)
		}
		if err == nil {
			err = fn(tx, b)
		}
		if err != nil {
			return s.refuseBatch(ctx, tx, c, err, &refused)
		}
		return nil
	})
	if err != nil {
		return err
	}
	return refused
}

func validKeys(rows []batchRow) bool {
	keys := map[string]bool{}
	numbers := map[int]bool{}
	for _, r := range rows {
		if keys[r.key()] || numbers[r.Row] || r.Row > math.MaxInt32 {
			return false
		}
		keys[r.key()] = true
		numbers[r.Row] = true
	}
	return len(rows) > 0
}

func (s *Service) stage(ctx context.Context, tx pgx.Tx, c batchCommand, rows []batchRow, out *PreviewResult) error {
	if !s.validStaffOffice(c.actor) {
		return domain.ErrForbidden
	}
	if !validKeys(rows) || strings.TrimSpace(c.source) == "" {
		return domain.ErrBadRequest
	}
	data, err := json.Marshal(rows)
	if err != nil {
		return err
	}
	digest := sha256.Sum256(data)
	out.Manifest = newManifest(c.source, digest[:], rows)
	created, err := insertBatch(ctx, tx, c, digest[:], s.pack.Edition)
	if err != nil {
		return err
	}
	if !created {
		b, err := loadBatch(ctx, tx, c.source)
		if err != nil {
			return err
		}
		if err = b.check(c, s.pack.Edition); err != nil {
			return err
		}
		if !bytes.Equal(digest[:], b.digest) {
			return domain.ErrConflict
		}
		out.Clusters, err = readClusters(ctx, tx, c.source)
		return err
	}
	if err = insertMembers(ctx, tx, c, rows, *out); err != nil {
		return err
	}
	return s.event(ctx, tx, c, "migration_staged", "", map[string]any{"total": len(rows), "clusters": len(out.Clusters)})
}

// Resolve records an independent decision for one open cluster.
func (s *Service) Resolve(ctx context.Context, actor auth.Principal, id string, r Resolution) (Cluster, error) {
	c := batchCommand{actor, id, r.Source}
	var out Cluster
	err := s.batchTx(ctx, c, func(tx pgx.Tx, b storedBatch) error {
		if !actor.HasAnyRole(auth.RoleMaker, auth.RoleChecker) || string(actor.ID) == b.uploader {
			return domain.ErrForbidden
		}
		cluster, err := openForDecision(ctx, tx, r)
		if err != nil {
			return err
		}
		skip, err := r.skippedRows(cluster.Rows)
		if err != nil {
			return err
		}
		if err = saveDecision(ctx, tx, c, r, skip); err != nil {
			return err
		}
		cluster.Status = r.Decision
		out = cluster
		return s.event(ctx, tx, c, "migration_cluster_resolved", r.Reason, map[string]any{"cluster": r.Cluster, "decision": r.Decision, "skipped": skip})
	})
	return out, err
}
