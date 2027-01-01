package delivery

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

func (d *Dispatcher) deliveryViews(ctx context.Context, tx pgx.Tx, office, subject, destination string, bounds page) (StatusView, error) {
	if d.sourceErr != nil {
		return StatusView{}, d.sourceErr
	}
	filter := ScopeFilter{Office: office, Subject: subject}
	p := statusPage{
		page: bounds, destination: destination, streams: make(map[string]string),
		StatusView: StatusView{Deliveries: []View{}, Counts: map[string]int{
			StatePending: 0, StateClaimed: 0, StateAcknowledged: 0, StateDeadLettered: 0,
		}},
	}
	for i := range d.sources {
		if err := d.deliveryViewsFor(ctx, tx, &d.sources[i], filter, &p); err != nil {
			return StatusView{}, err
		}
	}
	if subject != "" {
		p.Status = rollup(p.streams)
	}
	return p.StatusView, nil
}

func (d *Dispatcher) deliveryViewsFor(ctx context.Context, registryTx pgx.Tx, source *sourceBinding, filter ScopeFilter, p *statusPage) error {
	if source.store == nil {
		return fmt.Errorf("source %q store unavailable", source.name())
	}
	read := func(ctx context.Context, tx pgx.Tx) error {
		ids, err := source.visibleEvents(ctx, tx, registryTx, filter)
		if err != nil || len(ids) == 0 {
			return err
		}
		routes, err := d.statusRoutes(ctx, tx, source, ids, filter.Subject, p)
		if err != nil || len(routes.ids) == 0 {
			return err
		}
		return p.readStates(ctx, tx, source, routes)
	}
	if source.store == d.store {
		return read(ctx, registryTx)
	}
	return source.store.WithTx(ctx, read)
}

// Preserve subscription pattern semantics, including events still waiting
// for materialization. Only compact routing keys are needed off the page.
type statusRoutes struct {
	ids, names []string
	detail     []bool
}

func (d *Dispatcher) statusRoutes(ctx context.Context, tx pgx.Tx, source *sourceBinding, ids []string, subject string, p *statusPage) (statusRoutes, error) {
	var routes statusRoutes
	rows, err := tx.Query(ctx, fmt.Sprintf(`
 SELECT event_id,event_type,COALESCE(data->>'action',''),
        COALESCE(data->>'target_kind',''),COALESCE(data->>'destination','')
 FROM %s WHERE event_id=ANY($1)
 ORDER BY subject,revision,sequence,id`, source.tables.Outbox), ids)
	if err != nil {
		return routes, err
	}
	var id string
	meta := eventMeta{Source: source.name()}
	_, err = pgx.ForEachRow(rows, []any{&id, &meta.EventType, &meta.Action, &meta.TargetKind, &meta.Destination}, func() error {
		names := []string{p.destination}
		if subject != "" {
			names = d.registry.subscribersFor(meta)
		} else if !d.registry.subscribed(p.destination, meta) {
			return nil
		}
		for _, name := range names {
			routes.ids = append(routes.ids, id)
			routes.names = append(routes.names, name)
			routes.detail = append(routes.detail, p.include(name))
		}
		return nil
	})
	return routes, err
}

// Take every state and the selected details from the same statement
// snapshot. CASE keeps attempt and recovery lookups off unrequested rows.
func (p *statusPage) readStates(ctx context.Context, tx pgx.Tx, source *sourceBinding, routes statusRoutes) error {
	rows, err := tx.Query(ctx, fmt.Sprintf(`
 SELECT r.destination,COALESCE(d.state,'pending'),
        CASE WHEN r.detail THEN (
          SELECT jsonb_build_object(
            'event_id',o.event_id,'subject',o.subject,'revision',o.revision,'sequence',o.sequence,
            'next_attempt_at',d.next_attempt_at,'acknowledged_at',d.acknowledged_at,
            'dead_letter',(SELECT jsonb_build_object('id',l.id,'dead_lettered_at',l.dead_lettered_at)
                           FROM %s l WHERE l.delivery_id=d.id AND l.recovered_at IS NULL),
            'attempts',COALESCE((SELECT jsonb_agg(jsonb_build_object(
                 'attempt',a.attempt_number,'outcome',a.outcome,
                 'attempted_at',a.attempted_at,'next_attempt_at',a.next_attempt_at
              ) ORDER BY a.attempt_number) FROM %s a WHERE a.delivery_id=d.id),'[]')
          ) FROM %s o WHERE o.event_id=r.event_id
        ) END
 FROM unnest($1::text[],$2::text[],$3::boolean[]) WITH ORDINALITY r(event_id,destination,detail,pos)
 LEFT JOIN %s d ON d.event_id=r.event_id AND d.destination=r.destination
 ORDER BY r.pos`, source.tables.DeadLetters, source.tables.Attempts, source.tables.Outbox, source.tables.Deliveries), routes.ids, routes.names, routes.detail)
	if err != nil {
		return fmt.Errorf("read delivery status: %w", err)
	}
	var name, state string
	var row *View
	_, err = pgx.ForEachRow(rows, []any{&name, &state, &row}, func() error {
		p.record(source.name(), name, state)
		if row != nil {
			row.Destination, row.State = name, state
			row.setSource(source.name())
			p.Deliveries = append(p.Deliveries, *row)
		}
		return nil
	})
	return err
}
