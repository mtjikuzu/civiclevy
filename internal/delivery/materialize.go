package delivery

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

const outboxBatch = 256

// A cursor is only an acceleration for this dispatcher. Each registered
// destination has immutable subscriptions. A new one starts at zero and
// a restart replays against the durable (destination, event_id) keys.
type materialized struct {
	names   []string
	through int64
	gaps    []idRange
}

type idRange struct{ after, through int64 }

// Publish progress only after commit. Concurrent polls can safely replay the
// same range, but a slower pass must never overwrite another pass's cursor.
func (d *Dispatcher) prepareSource(ctx context.Context, source *sourceBinding, now time.Time, names []string) ([]string, error) {
	if source.store == nil {
		return nil, fmt.Errorf("source %q store unavailable", source.name())
	}
	previous := source.progress.Load()
	next := &materialized{names: names}
	var ready []string
	err := source.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		m := materializer{d, tx, source, now, next}
		if err := m.advance(ctx, previous); err != nil {
			return err
		}
		// Keep each arm eligible for its partial index, even on long histories.
		rows, err := tx.Query(ctx, fmt.Sprintf(`
            SELECT destination FROM %[1]s WHERE state='pending' AND destination=ANY($1)
            UNION
            SELECT destination FROM %[1]s WHERE state='claimed' AND destination=ANY($1)
            ORDER BY destination`, source.tables.Deliveries), names)
		if err != nil {
			return err
		}
		ready, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	if err == nil {
		source.progress.CompareAndSwap(previous, next)
	}
	return ready, err
}

type materializer struct {
	d      *Dispatcher
	tx     pgx.Tx
	source *sourceBinding
	now    time.Time
	next   *materialized
}

func (m materializer) advance(ctx context.Context, previous *materialized) error {
	if previous == nil {
		previous = &materialized{}
	}
	if err := m.tx.QueryRow(ctx, fmt.Sprintf("SELECT COALESCE(max(id),0) FROM %s", m.source.tables.Outbox)).Scan(&m.next.through); err != nil {
		return err
	}
	var added []string
	for _, name := range m.next.names {
		if _, known := slices.BinarySearch(previous.names, name); !known {
			added = append(added, name)
		}
	}
	if len(added) > 0 && previous.through > 0 {
		if err := m.scan(ctx, idRange{through: previous.through}, added, false); err != nil {
			return err
		}
	}
	if previous.through == m.next.through && len(previous.gaps) == 0 {
		return nil
	}

	// The outboxes use uncached identity sequences. INSERT takes RowExclusiveLock
	// before allocating an ID and holds it through commit. Once the upper bound
	// is fixed, only existing writers can fill holes below it. Check locks before
	// the fresh READ COMMITTED range reads, retaining holes if a writer remains.
	var writing bool
	err := m.tx.QueryRow(ctx, `SELECT EXISTS (
        SELECT 1 FROM pg_locks
        WHERE locktype='relation' AND relation=$1::regclass AND mode='RowExclusiveLock' AND granted
          AND database=(SELECT oid FROM pg_database WHERE datname=current_database())
    )`, m.source.tables.Outbox).Scan(&writing)
	if err != nil {
		return err
	}
	for _, gap := range previous.gaps {
		if err := m.scan(ctx, gap, m.next.names, writing); err != nil {
			return err
		}
	}
	return m.scan(ctx, idRange{previous.through, m.next.through}, m.next.names, writing)
}

// Complete the bounded snapshot before claiming any deliveries, including
// when one subject's revisions span multiple batches.
func (m materializer) scan(ctx context.Context, window idRange, names []string, track bool) error {
	for window.after < window.through {
		rows, err := loadOutboxRows(ctx, m.tx, m.source, window, outboxBatch)
		if err != nil {
			return err
		}
		if err := m.insert(ctx, rows, names); err != nil {
			return err
		}
		for _, row := range rows {
			m.revisit(window.after, row.outboxID-1, track)
			window.after = row.outboxID
		}
		if len(rows) < outboxBatch {
			m.revisit(window.after, window.through, track)
			break
		}
	}
	return nil
}

func (m materializer) revisit(after, through int64, writing bool) {
	if writing && after < through {
		m.next.gaps = append(m.next.gaps, idRange{after, through})
	}
}

func (d *Dispatcher) validateTask(id string, meta eventMeta) error {
	if meta.EventType != outbox.TaskEventType && meta.EventType != outbox.RefundClearanceEventType {
		return nil
	}
	if !outbox.IsTaskDestination(meta.Destination) || !d.registry.subscribed(meta.Destination, meta) {
		return fmt.Errorf("task event %s has unknown or unconfigured destination %q", id, meta.Destination)
	}
	return nil
}

func (m materializer) insert(ctx context.Context, rows []outboxRow, names []string) error {
	var destinations []string
	var ids []int64
	for _, row := range rows {
		meta := row.meta(m.source)
		if err := m.d.validateTask(row.eventID, meta); err != nil {
			return err
		}
		for _, name := range names {
			if m.d.registry.subscribed(name, meta) {
				destinations = append(destinations, name)
				ids = append(ids, row.outboxID)
			}
		}
	}
	if len(ids) == 0 {
		return nil
	}
	_, err := m.tx.Exec(ctx, fmt.Sprintf(`INSERT INTO %[1]s
        (destination, event_id, subject, revision, sequence, outbox_id, state, next_attempt_at, created_at, updated_at)
        SELECT s.destination, o.event_id, o.subject, o.revision, o.sequence, o.id, 'pending', $3, $3, $3
        FROM unnest($1::text[], $2::bigint[]) s(destination,id)
        JOIN %[2]s o ON o.id=s.id
        WHERE NOT EXISTS (
            SELECT FROM %[1]s d WHERE d.destination=s.destination AND d.event_id=o.event_id
        )
        ORDER BY o.id, s.destination
        ON CONFLICT (destination,event_id) DO NOTHING`, m.source.tables.Deliveries, m.source.tables.Outbox), destinations, ids, m.now)
	if err != nil {
		return fmt.Errorf("materialize event deliveries: %w", err)
	}
	return nil
}
