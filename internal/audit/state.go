package audit

import (
	"context"
	"fmt"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

type originKey struct{}

// WithOrigin identifies an internal job independently of its correlation ID.
func WithOrigin(ctx context.Context, origin string) context.Context {
	return context.WithValue(ctx, originKey{}, origin)
}

// StateChange records categorical states only. Protected field changes use
// sealed pairs instead. An empty Before denotes creation.
type StateChange struct {
	Target, Kind, Action string
	Before, After        string
	Reason, Correlation  string
	At                   time.Time
}

// WriteState records a change without emitting another lifecycle event.
// Internal calls without a request principal run as the registry service.
func WriteState(ctx context.Context, db store.DBTX, c StateChange) error {
	p, ok := auth.PrincipalFrom(ctx)
	if !ok || p.ID == "" {
		ctx = auth.WithPrincipal(ctx, auth.Principal{ID: "principal-service", Roles: []auth.Role{auth.RoleService}})
	}
	if c.Reason == "" {
		c.Reason = c.Action
	}
	if c.Correlation == "" {
		c.Correlation = api.RequestID(ctx)
	}
	mc := MutationContextFor(ctx, "", "", c.Reason)
	mc.Timestamp = c.At
	if mc.Channel == ChannelService && mc.Origin == "" {
		mc.Origin = c.Kind
	}
	return NewWriter(clock.NewFixedClock(c.At)).WriteMutation(ctx, db, MutationRecord{
		Target: c.Target, TargetKind: c.Kind, Action: c.Action, Purpose: c.Kind, Outcome: OutcomeSuccess,
		PreviousState: c.Before, NextState: c.After, VersionReference: c.Target + "@" + c.After,
		CorrelationReference: c.Correlation, Context: mc,
	})
}

// RecordTaskCreation is shared by registry and clearance task producers.
func RecordTaskCreation(ctx context.Context, db store.DBTX, id int64, state, correlation string, at time.Time) error {
	return WriteState(ctx, db, StateChange{Target: fmt.Sprint(id), Kind: "task_notice", Action: "task_enqueued", After: state, Correlation: correlation, At: at})
}

// RecordClearanceCreation records the first insert, excluding case replays.
func RecordClearanceCreation(ctx context.Context, db store.DBTX, ref string, at time.Time) error {
	return WriteState(ctx, db, StateChange{Target: ref, Kind: "clearance_case", Action: "clearance_opened", After: "open", At: at})
}
