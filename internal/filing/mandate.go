package filing

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// CloudEvents types of the registry facts that keep Filing's mandate view.
const (
	EventTypeMandateAccepted              = "io.civiclevy.registry.mandate_accepted"
	EventTypeMandateEnded                 = "io.civiclevy.registry.mandate_ended"
	EventTypeMandateExpired               = "io.civiclevy.registry.mandate_expired"
	EventTypeMandateRevoked               = "io.civiclevy.registry.mandate_revoked"
	EventTypeMandateRenounced             = "io.civiclevy.registry.mandate_renounced"
	EventTypeMandateWithdrawn             = "io.civiclevy.registry.mandate_withdrawn"
	EventTypeRepresentativeRoleSuspended  = "io.civiclevy.registry.representative_role_suspended"
	EventTypeRepresentativeRoleClosed     = "io.civiclevy.registry.representative_role_closed"
	EventTypeRepresentativeRoleReinstated = "io.civiclevy.registry.representative_role_reinstated"
	mandateLegacyFileVATReturn            = "file_vat_return"
	MandateActionFileReturn               = "file_return"
	MandateActionRequestExtension         = "request_extension"
	MandateActionReadObligations          = "read_obligations"
	MandateStateAccepted                  = "accepted"
	MandateStateSuspended                 = "suspended"
	MandateStateEnded                     = "ended"
	MandateStateRevoked                   = "revoked"
	MandateStateRenounced                 = "renounced"
	MandateStateWithdrawn                 = "withdrawn"
	MandateStateExpired                   = "expired"
	mandateTaxTypeVAT                     = "vat"
)

// MandateSnapshot is Filing's copy of one scoped registry mandate snapshot.
type MandateSnapshot struct {
	MandateReference        string
	ClientReference         string
	RepresentativeReference string
	RepresentativePrincipal string
	Actions                 []string
	TaxTypes                []string
	ValidFrom               string
	ValidUntil              string
	State                   string
	EndedAt                 *time.Time
	Revision                int
}

// MandateSnapshotSource reads the registry's scoped mandate snapshots. Wiring
// translates the registry's service snapshot into Filing's own types.
type MandateSnapshotSource interface {
	MandateSnapshot(ctx context.Context, reference string) (MandateSnapshot, error)
	MandateSnapshots(ctx context.Context) ([]MandateSnapshot, error)
}

// MandateScope is one action and tax type pair granted by a mandate.
type MandateScope struct {
	Action  string
	TaxType string
}

// MandateView is one stored Filing mandate view row and its scope.
type MandateView struct {
	MandateReference        string
	ClientReference         string
	RepresentativeReference string
	RepresentativePrincipal string
	ValidFrom               string
	ValidUntil              string
	State                   string
	EndedAt                 time.Time
	Revision                int
	UpdatedAt               time.Time
	Scope                   []MandateScope
}

// SetMandateSnapshotSource installs the optional registry mandate snapshot
// path used to bootstrap existing mandates.
func (p *ViewProjector) SetMandateSnapshotSource(source MandateSnapshotSource) *ViewProjector {
	if p != nil {
		p.mandates = source
	}
	return p
}

// IsMandateEventType reports whether eventType keeps Filing's mandate view.
func IsMandateEventType(eventType string) bool {
	switch eventType {
	case EventTypeMandateAccepted, EventTypeMandateEnded, EventTypeMandateExpired,
		EventTypeMandateRevoked, EventTypeMandateRenounced, EventTypeMandateWithdrawn,
		EventTypeRepresentativeRoleSuspended, EventTypeRepresentativeRoleClosed,
		EventTypeRepresentativeRoleReinstated:
		return true
	default:
		return false
	}
}

func isMandateLifecycleEvent(eventType string) bool {
	switch eventType {
	case EventTypeMandateAccepted, EventTypeMandateEnded, EventTypeMandateExpired,
		EventTypeMandateRevoked, EventTypeMandateRenounced, EventTypeMandateWithdrawn:
		return true
	default:
		return false
	}
}

func validateMandateInboxEvent(event Event, payload inboxPayload) error {
	if isMandateLifecycleEvent(event.Type) {
		return validateMandateLifecyclePayload(payload)
	}
	if payload.RepresentativeReference == "" || payload.RepresentativePrincipal == "" ||
		payload.State == "" {
		return malformed("representative role event is missing its representative fields")
	}
	return nil
}

func validateMandateLifecyclePayload(payload inboxPayload) error {
	if payload.MandateReference == "" || payload.ClientReference == "" ||
		payload.RepresentativeReference == "" || payload.RepresentativePrincipal == "" ||
		payload.State == "" || len(payload.Actions) == 0 {
		return malformed("mandate event is missing required mandate scope fields")
	}
	if !validDay(payload.ValidFrom) || !validDay(payload.ValidUntil) ||
		payload.ValidUntil <= payload.ValidFrom {
		return malformed("mandate event has invalid valid_from or valid_until")
	}
	if payload.Target != "" && payload.Target != payload.MandateReference {
		return malformed("mandate event target does not match its mandate reference")
	}
	return nil
}

func (p *ViewProjector) applyMandateEvent(ctx context.Context, tx pgx.Tx, event Event, payload inboxPayload) error {
	if !isMandateLifecycleEvent(event.Type) {
		return p.applyMandateRoleEvent(ctx, tx, event, payload)
	}
	at := mandateEventTime(event, p.clock.Now().UTC())
	ref := payload.MandateReference
	candidate := mandateViewFromPayload(ref, payload, at)

	existing, found, err := loadMandateViewForUpdate(ctx, tx, ref)
	if err != nil {
		return err
	}
	if !found && p.mandates != nil {
		snap, snapErr := p.mandates.MandateSnapshot(ctx, ref)
		if snapErr != nil && !errors.Is(snapErr, domain.ErrNotFound) {
			return fmt.Errorf("read mandate snapshot for %s: %w", ref, snapErr)
		}
		if snapErr == nil {
			view := mandateViewFromSnapshot(snap)
			if err := saveMandateView(ctx, tx, view, at); err != nil {
				return err
			}
			existing, found = view, true
		}
	}
	if found && candidate.Revision < existing.Revision {
		return nil
	}
	return saveMandateView(ctx, tx, candidate, at)
}

func (p *ViewProjector) applyMandateRoleEvent(ctx context.Context, tx pgx.Tx, event Event, payload inboxPayload) error {
	at := mandateEventTime(event, p.clock.Now().UTC())
	if p.mandates != nil {
		if err := p.bootstrapMandateSnapshots(ctx, tx, at); err != nil {
			return err
		}
	}
	return updateMandateRoleState(ctx, tx, event.Type, payload.RepresentativeReference, at)
}

func (p *ViewProjector) bootstrapMandateSnapshots(ctx context.Context, tx pgx.Tx, at time.Time) error {
	snapshots, err := p.mandates.MandateSnapshots(ctx)
	if err != nil {
		return fmt.Errorf("read mandate snapshots: %w", err)
	}
	for _, snap := range snapshots {
		view := mandateViewFromSnapshot(snap)
		existing, found, err := loadMandateViewForUpdate(ctx, tx, view.MandateReference)
		if err != nil {
			return err
		}
		if found && view.Revision < existing.Revision {
			continue
		}
		if err := saveMandateView(ctx, tx, view, at); err != nil {
			return err
		}
	}
	return nil
}

func updateMandateRoleState(ctx context.Context, tx pgx.Tx, eventType, rep string, at time.Time) error {
	var query string
	var args []any
	switch eventType {
	case EventTypeRepresentativeRoleSuspended:
		query = `UPDATE mandate_view SET state = $2, ended_at = NULL, updated_at = $3
		 WHERE representative_reference = $1 AND state = $4 AND updated_at <= $3`
		args = []any{rep, MandateStateSuspended, at, MandateStateAccepted}
	case EventTypeRepresentativeRoleReinstated:
		query = `UPDATE mandate_view SET state = $2, updated_at = $3
		 WHERE representative_reference = $1 AND state = $4 AND updated_at <= $3`
		args = []any{rep, MandateStateAccepted, at, MandateStateSuspended}
	case EventTypeRepresentativeRoleClosed:
		query = `UPDATE mandate_view SET state = $2, ended_at = $3, updated_at = $3
		 WHERE representative_reference = $1 AND state IN ($4, $5) AND updated_at <= $3`
		args = []any{rep, MandateStateEnded, at, MandateStateAccepted, MandateStateSuspended}
	default:
		return nil
	}
	if _, err := tx.Exec(ctx, query, args...); err != nil {
		return fmt.Errorf("update mandates for representative %s: %w", rep, err)
	}
	return nil
}

func mandateEventTime(event Event, now time.Time) time.Time {
	at := event.Time.UTC()
	if at.IsZero() {
		return now.UTC()
	}
	return at
}

func mandateViewFromPayload(ref string, payload inboxPayload, at time.Time) MandateView {
	state := payload.State
	view := MandateView{
		MandateReference:        ref,
		ClientReference:         payload.ClientReference,
		RepresentativeReference: payload.RepresentativeReference,
		RepresentativePrincipal: payload.RepresentativePrincipal,
		ValidFrom:               payload.ValidFrom,
		ValidUntil:              payload.ValidUntil,
		State:                   state,
		Revision:                payload.Revision,
		UpdatedAt:               at,
		Scope:                   mandateScopeRows(payload.Actions, payload.TaxTypes),
	}
	if mandateStateEndedAt(state) {
		view.EndedAt = at
	}
	return view
}

func mandateViewFromSnapshot(snap MandateSnapshot) MandateView {
	state := snap.State
	view := MandateView{
		MandateReference:        snap.MandateReference,
		ClientReference:         snap.ClientReference,
		RepresentativeReference: snap.RepresentativeReference,
		RepresentativePrincipal: snap.RepresentativePrincipal,
		ValidFrom:               snap.ValidFrom,
		ValidUntil:              snap.ValidUntil,
		State:                   state,
		Revision:                snap.Revision,
		Scope:                   mandateScopeRows(snap.Actions, snap.TaxTypes),
	}
	if snap.EndedAt != nil {
		view.EndedAt = snap.EndedAt.UTC()
	}
	return view
}

func mandateStateEndedAt(state string) bool {
	switch state {
	case MandateStateEnded, MandateStateExpired, MandateStateRevoked,
		MandateStateRenounced, MandateStateWithdrawn:
		return true
	default:
		return false
	}
}

// mandateScopeRows expands a mandate's actions and tax types into scope rows.
// The legacy file_vat_return action is the generic file_return action limited
// to VAT, whatever tax types the mandate stores.
func mandateScopeRows(actions, taxTypes []string) []MandateScope {
	seen := map[MandateScope]bool{}
	out := make([]MandateScope, 0, len(actions)*max(1, len(taxTypes)))
	add := func(action, taxType string) {
		action = strings.TrimSpace(action)
		taxType = strings.TrimSpace(taxType)
		if action == "" || taxType == "" {
			return
		}
		row := MandateScope{Action: action, TaxType: taxType}
		if seen[row] {
			return
		}
		seen[row] = true
		out = append(out, row)
	}
	for _, rawAction := range actions {
		action := strings.TrimSpace(rawAction)
		if action == "" {
			continue
		}
		if action == mandateLegacyFileVATReturn {
			add(MandateActionFileReturn, mandateTaxTypeVAT)
			continue
		}
		for _, taxType := range taxTypes {
			add(action, strings.TrimSpace(taxType))
		}
	}
	slices.SortFunc(out, func(a, b MandateScope) int {
		if a.Action != b.Action {
			return strings.Compare(a.Action, b.Action)
		}
		return strings.Compare(a.TaxType, b.TaxType)
	})
	return out
}

func loadMandateViewForUpdate(ctx context.Context, tx pgx.Tx, ref string) (MandateView, bool, error) {
	var view MandateView
	var endedAt *time.Time
	err := tx.QueryRow(ctx,
		`SELECT mandate_reference, client_reference, representative_reference,
		        representative_principal, valid_from, valid_until, state, ended_at,
		        revision, updated_at
		 FROM mandate_view WHERE mandate_reference = $1 FOR UPDATE`, ref,
	).Scan(&view.MandateReference, &view.ClientReference, &view.RepresentativeReference,
		&view.RepresentativePrincipal, &view.ValidFrom, &view.ValidUntil, &view.State,
		&endedAt, &view.Revision, &view.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return MandateView{}, false, nil
	}
	if err != nil {
		return MandateView{}, false, fmt.Errorf("load mandate view %s: %w", ref, err)
	}
	if endedAt != nil {
		view.EndedAt = endedAt.UTC()
	}
	scope, err := loadMandateScope(ctx, tx, ref)
	if err != nil {
		return MandateView{}, false, err
	}
	view.Scope = scope
	return view, true, nil
}

func loadMandateScope(ctx context.Context, tx pgx.Tx, ref string) ([]MandateScope, error) {
	rows, err := tx.Query(ctx,
		`SELECT action, tax_type FROM mandate_view_scope
		 WHERE mandate_reference = $1 ORDER BY action, tax_type`, ref)
	if err != nil {
		return nil, fmt.Errorf("load mandate scope for %s: %w", ref, err)
	}
	defer rows.Close()
	out := make([]MandateScope, 0)
	for rows.Next() {
		var scope MandateScope
		if err := rows.Scan(&scope.Action, &scope.TaxType); err != nil {
			return nil, fmt.Errorf("scan mandate scope for %s: %w", ref, err)
		}
		out = append(out, scope)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate mandate scope for %s: %w", ref, err)
	}
	return out, nil
}

func sameMandateView(a, b MandateView) bool {
	if a.MandateReference != b.MandateReference ||
		a.ClientReference != b.ClientReference ||
		a.RepresentativeReference != b.RepresentativeReference ||
		a.RepresentativePrincipal != b.RepresentativePrincipal ||
		a.ValidFrom != b.ValidFrom || a.ValidUntil != b.ValidUntil ||
		a.State != b.State || a.Revision != b.Revision ||
		!a.EndedAt.Equal(b.EndedAt) {
		return false
	}
	return slices.Equal(a.Scope, b.Scope)
}

func saveMandateView(ctx context.Context, tx pgx.Tx, view MandateView, at time.Time) error {
	existing, found, err := loadMandateViewForUpdate(ctx, tx, view.MandateReference)
	if err != nil {
		return err
	}
	if view.UpdatedAt.IsZero() {
		view.UpdatedAt = at.UTC()
	}
	if found && (view.Revision < existing.Revision || sameMandateView(existing, view)) {
		return nil
	}
	var endedAt *time.Time
	if !view.EndedAt.IsZero() {
		ended := view.EndedAt.UTC()
		endedAt = &ended
	}
	if err := writeMandateViewRow(ctx, tx, view, endedAt, found); err != nil {
		return err
	}
	return replaceMandateScope(ctx, tx, view)
}

func writeMandateViewRow(ctx context.Context, tx pgx.Tx, view MandateView, endedAt *time.Time, found bool) error {
	if !found {
		_, err := tx.Exec(ctx,
			`INSERT INTO mandate_view
			 (mandate_reference, client_reference, representative_reference,
			  representative_principal, valid_from, valid_until, state, ended_at,
			  revision, updated_at)
			 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
			view.MandateReference, view.ClientReference, view.RepresentativeReference,
			view.RepresentativePrincipal, view.ValidFrom, view.ValidUntil, view.State,
			endedAt, view.Revision, view.UpdatedAt)
		if err != nil {
			return fmt.Errorf("insert mandate view %s: %w", view.MandateReference, err)
		}
		return nil
	}
	_, err := tx.Exec(ctx,
		`UPDATE mandate_view SET client_reference=$2, representative_reference=$3,
		 representative_principal=$4, valid_from=$5, valid_until=$6, state=$7,
		 ended_at=$8, revision=$9, updated_at=$10
		 WHERE mandate_reference=$1`,
		view.MandateReference, view.ClientReference, view.RepresentativeReference,
		view.RepresentativePrincipal, view.ValidFrom, view.ValidUntil, view.State,
		endedAt, view.Revision, view.UpdatedAt)
	if err != nil {
		return fmt.Errorf("update mandate view %s: %w", view.MandateReference, err)
	}
	return nil
}

func replaceMandateScope(ctx context.Context, tx pgx.Tx, view MandateView) error {
	if _, err := tx.Exec(ctx,
		`DELETE FROM mandate_view_scope WHERE mandate_reference = $1`,
		view.MandateReference); err != nil {
		return fmt.Errorf("clear mandate scope for %s: %w", view.MandateReference, err)
	}
	for _, scope := range view.Scope {
		if _, err := tx.Exec(ctx,
			`INSERT INTO mandate_view_scope (mandate_reference, action, tax_type)
			 VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`,
			view.MandateReference, scope.Action, scope.TaxType); err != nil {
			return fmt.Errorf("insert mandate scope for %s: %w", view.MandateReference, err)
		}
	}
	return nil
}
