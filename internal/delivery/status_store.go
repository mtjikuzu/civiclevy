package delivery

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// Read the outbox, attempts and unresolved letters in one snapshot. A committed
// event can be visible before the dispatcher's first materialization pass.
func (d *Dispatcher) deliveryViews(ctx context.Context, tx pgx.Tx, office, subject, destination string) ([]View, error) {
	names := d.registry.Names()
	if subject == "" {
		names = []string{destination}
	}
	if d.sourceErr != nil {
		return nil, d.sourceErr
	}
	filter := ScopeFilter{Office: office, Subject: subject}
	result := make([]View, 0)
	for i := range d.sources {
		source := &d.sources[i]
		rows, err := d.deliveryViewsFor(ctx, tx, source, filter, destination, names)
		if err != nil {
			return nil, err
		}
		result = append(result, rows...)
	}
	return result, nil
}

func (d *Dispatcher) deliveryViewsFor(ctx context.Context, tx pgx.Tx, source *sourceBinding,
	filter ScopeFilter, destination string, names []string) ([]View, error) {
	if source.store == nil {
		return nil, fmt.Errorf("source %q store unavailable", source.name())
	}
	if source.store == d.store {
		return d.deliveryViewsForSource(ctx, tx, tx, source, filter, destination, names)
	}
	var rows []View
	err := source.store.WithTx(ctx, func(ctx context.Context, sourceTx pgx.Tx) error {
		var err error
		rows, err = d.deliveryViewsForSource(ctx, sourceTx, tx, source, filter, destination, names)
		return err
	})
	return rows, err
}

func (d *Dispatcher) deliveryViewsForSource(ctx context.Context, tx, registryTx pgx.Tx,
	source *sourceBinding, filter ScopeFilter, destination string, names []string) ([]View, error) {
	ids, err := source.visibleEvents(ctx, tx, registryTx, filter)
	if err != nil || len(ids) == 0 {
		return nil, err
	}
	rows, err := tx.Query(ctx, fmt.Sprintf(`
 SELECT o.subject, o.event_id, o.revision, o.sequence, o.event_type,
        COALESCE(o.data->>'action', ''), COALESCE(o.data->>'target_kind', ''),
        COALESCE(o.data->>'destination', ''), COALESCE(deliveries.details, '{}')
 FROM %s o
 LEFT JOIN LATERAL (
     SELECT jsonb_object_agg(d.destination, jsonb_build_object(
         'state', d.state, 'next_attempt_at', d.next_attempt_at,
         'acknowledged_at', d.acknowledged_at,
         'dead_letter', CASE WHEN l.id IS NOT NULL THEN
             jsonb_build_object('id', l.id, 'dead_lettered_at', l.dead_lettered_at) END,
         'attempts', COALESCE(attempts.details, '[]')
     )) AS details
     FROM %s d
     LEFT JOIN %s l ON l.delivery_id = d.id AND l.recovered_at IS NULL
     LEFT JOIN LATERAL (
         SELECT jsonb_agg(jsonb_build_object(
             'attempt', a.attempt_number, 'outcome', a.outcome,
             'attempted_at', a.attempted_at, 'next_attempt_at', a.next_attempt_at
         ) ORDER BY a.attempt_number) AS details
         FROM %s a WHERE a.delivery_id = d.id
     ) attempts ON true
     WHERE d.destination = ANY($2) AND d.event_id = o.event_id
 ) deliveries ON true
 WHERE o.event_id = ANY($1)
 ORDER BY o.subject, o.revision, o.sequence, o.id`,
		source.tables.Outbox, source.tables.Deliveries,
		source.tables.DeadLetters, source.tables.Attempts), ids, names)
	if err != nil {
		return nil, fmt.Errorf("read delivery status: %w", err)
	}
	defer rows.Close()
	var result []View
	for rows.Next() {
		var base View
		var meta eventMeta
		var stored map[string]View
		if err := rows.Scan(&base.Subject, &base.EventID, &base.Revision, &base.Sequence, &meta.EventType,
			&meta.Action, &meta.TargetKind, &meta.Destination, &stored); err != nil {
			return nil, fmt.Errorf("scan delivery status: %w", err)
		}
		meta.Source = source.name()
		for _, name := range d.registry.subscribersFor(meta) {
			if filter.Subject == "" && name != destination {
				continue
			}
			row, ok := stored[name]
			if !ok {
				row = View{State: StatePending, Attempts: []AttemptView{}}
			}
			row.setSource(source.name())
			row.Destination = name
			row.Subject, row.EventID, row.Revision, row.Sequence = base.Subject, base.EventID, base.Revision, base.Sequence
			result = append(result, row)
		}
	}
	return result, rows.Err()
}
