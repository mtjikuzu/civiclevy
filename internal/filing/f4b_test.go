package filing_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

type f4bMandateSource struct {
	single    map[string]filing.MandateSnapshot
	singleErr map[string]error
	all       []filing.MandateSnapshot
	allErr    error
}

func (s *f4bMandateSource) MandateSnapshot(_ context.Context, ref string) (filing.MandateSnapshot, error) {
	if err := s.singleErr[ref]; err != nil {
		return filing.MandateSnapshot{}, err
	}
	snap, ok := s.single[ref]
	if !ok {
		return filing.MandateSnapshot{}, errors.New("mandate snapshot not found")
	}
	return snap, nil
}

func (s *f4bMandateSource) MandateSnapshots(context.Context) ([]filing.MandateSnapshot, error) {
	if s.allErr != nil {
		return nil, s.allErr
	}
	return slices.Clone(s.all), nil
}

func f4bMandatePayload(action, subject string, revision int, fields map[string]any) map[string]any {
	payload := map[string]any{
		"schema_id":      "TransitionData",
		"schema_version": 1,
		"action":         action,
		"target":         subject,
		"target_kind":    "representative-mandate",
		"revision":       revision,
		"changed_fields": []string{"state"},
		"previous_state": "accepted",
		"next_state":     "accepted",
	}
	for key, value := range fields {
		payload[key] = value
	}
	return payload
}

func f4bMandateEvent(t *testing.T, id, eventType, action, subject string, revision int,
	at time.Time, fields map[string]any,
) filing.Event {
	t.Helper()
	return filing.Event{
		ID: id, Source: "urn:civiclevy:registry", Type: eventType,
		Subject: subject, Time: at,
		Data: inboxPayload(t, f4bMandatePayload(action, subject, revision, fields)),
	}
}

func f4bRoleEvent(t *testing.T, id, eventType, action, subject string, revision int,
	at time.Time, rep, principal, state string,
) filing.Event {
	t.Helper()
	payload := map[string]any{
		"schema_id":                "TransitionData",
		"schema_version":           1,
		"action":                   action,
		"target":                   subject,
		"target_kind":              "representative-agent",
		"revision":                 revision,
		"changed_fields":           []string{"state"},
		"previous_state":           "verified",
		"next_state":               state,
		"representative_reference": rep,
		"representative_principal": principal,
		"state":                    state,
	}
	return filing.Event{
		ID: id, Source: "urn:civiclevy:registry", Type: eventType,
		Subject: subject, Time: at, Data: inboxPayload(t, payload),
	}
}

func f4bAcceptedFields(mandateRef string) map[string]any {
	return map[string]any{
		"mandate_reference":        mandateRef,
		"client_reference":         "taxpayer-client",
		"representative_reference": "taxpayer-rep",
		"representative_principal": "principal-rep",
		"actions":                  []string{"file_return", "read_obligations"},
		"tax_types":                []string{"vat", "paye"},
		"valid_from":               "2026-12-01",
		"valid_until":              "2027-12-01",
		"state":                    "accepted",
	}
}

func TestF4bMandateViewHoldsOneMandateWithScopeOnRedelivery(t *testing.T) {
	t.Parallel()
	st := openFilingTestStore(t)
	c := clock.NewFixedClock(inboxInstant)
	projector := filing.NewViewProjector(nil, c)
	receiver := filing.NewViewReceiver(filing.NewInbox(st, c, filing.WithInboxApply(projector.Apply)))
	const ref = "mandate-1"
	event := f4bMandateEvent(t, "evt-mandate-accepted", filing.EventTypeMandateAccepted,
		"mandate_accepted", ref, 2, inboxInstant, f4bAcceptedFields(ref))
	if err := receiver.Receive(t.Context(), filing.Destination, event); err != nil {
		t.Fatalf("receive accepted mandate: %v", err)
	}
	if err := receiver.Receive(t.Context(), filing.Destination, event); err != nil {
		t.Fatalf("receive duplicate accepted mandate: %v", err)
	}
	if got := fieldCount(t, st, `SELECT count(*) FROM mandate_view`); got != 1 {
		t.Fatalf("mandate_view rows = %d, want 1", got)
	}
	if got := fieldCount(t, st,
		`SELECT count(*) FROM mandate_view_scope WHERE mandate_reference = $1`, ref); got != 4 {
		t.Fatalf("mandate_view_scope rows = %d, want 4", got)
	}
	var client, rep, principal, from, until, state string
	if err := st.QueryRow(t.Context(),
		`SELECT client_reference, representative_reference, representative_principal,
		        valid_from, valid_until, state
		 FROM mandate_view WHERE mandate_reference = $1`, ref).
		Scan(&client, &rep, &principal, &from, &until, &state); err != nil {
		t.Fatalf("read mandate view: %v", err)
	}
	if client != "taxpayer-client" || rep != "taxpayer-rep" || principal != "principal-rep" ||
		from != "2026-12-01" || until != "2027-12-01" || state != "accepted" {
		t.Fatalf("mandate view = %s/%s/%s/%s/%s/%s", client, rep, principal, from, until, state)
	}
}

func TestF4bMandateRevocationEndsViewFromInstant(t *testing.T) {
	t.Parallel()
	st := openFilingTestStore(t)
	c := clock.NewFixedClock(inboxInstant)
	projector := filing.NewViewProjector(nil, c)
	receiver := filing.NewViewReceiver(filing.NewInbox(st, c, filing.WithInboxApply(projector.Apply)))
	const ref = "mandate-revoked"
	accepted := f4bMandateEvent(t, "evt-accepted", filing.EventTypeMandateAccepted,
		"mandate_accepted", ref, 2, inboxInstant, f4bAcceptedFields(ref))
	if err := receiver.Receive(t.Context(), filing.Destination, accepted); err != nil {
		t.Fatalf("receive accepted mandate: %v", err)
	}
	revokedAt := inboxInstant.Add(2 * time.Hour)
	fields := f4bAcceptedFields(ref)
	fields["state"] = "revoked"
	revoked := f4bMandateEvent(t, "evt-revoked", filing.EventTypeMandateRevoked,
		"mandate_revoked", ref, 3, revokedAt, fields)
	if err := receiver.Receive(t.Context(), filing.Destination, revoked); err != nil {
		t.Fatalf("receive revoked mandate: %v", err)
	}
	var state string
	var endedAt time.Time
	if err := st.QueryRow(t.Context(),
		`SELECT state, ended_at FROM mandate_view WHERE mandate_reference = $1`, ref).
		Scan(&state, &endedAt); err != nil {
		t.Fatalf("read revoked mandate view: %v", err)
	}
	if state != "revoked" || !endedAt.Equal(revokedAt) {
		t.Fatalf("revoked view = state %q ended_at %s, want revoked at %s", state, endedAt, revokedAt)
	}
	if err := receiver.Receive(t.Context(), filing.Destination, revoked); err != nil {
		t.Fatalf("receive duplicate revocation: %v", err)
	}
	if err := st.QueryRow(t.Context(),
		`SELECT state, ended_at FROM mandate_view WHERE mandate_reference = $1`, ref).
		Scan(&state, &endedAt); err != nil {
		t.Fatalf("read revoked mandate view again: %v", err)
	}
	if state != "revoked" || !endedAt.Equal(revokedAt) {
		t.Fatalf("duplicate revocation changed view = state %q ended_at %s", state, endedAt)
	}
}

func TestF4bLegacyFileVatReturnGrantsFileReturnForVATOnly(t *testing.T) {
	t.Parallel()
	st := openFilingTestStore(t)
	c := clock.NewFixedClock(inboxInstant)
	projector := filing.NewViewProjector(nil, c)
	receiver := filing.NewViewReceiver(filing.NewInbox(st, c, filing.WithInboxApply(projector.Apply)))
	const ref = "mandate-legacy"
	fields := f4bAcceptedFields(ref)
	fields["actions"] = []string{"file_vat_return", "request_extension"}
	fields["tax_types"] = []string{"vat", "paye"}
	event := f4bMandateEvent(t, "evt-legacy", filing.EventTypeMandateAccepted,
		"mandate_accepted", ref, 2, inboxInstant, fields)
	if err := receiver.Receive(t.Context(), filing.Destination, event); err != nil {
		t.Fatalf("receive legacy mandate: %v", err)
	}
	got := f4bScopeRows(t, st, ref)
	want := []string{"file_return:vat", "request_extension:paye", "request_extension:vat"}
	if !slices.Equal(got, want) {
		t.Fatalf("legacy scope rows = %v, want %v", got, want)
	}
}

func TestF4bMandateViewBootstrapsExistingMandatesFromSnapshot(t *testing.T) {
	t.Parallel()
	st := openFilingTestStore(t)
	c := clock.NewFixedClock(inboxInstant)
	endedAt := inboxInstant.Add(-time.Hour)
	source := &f4bMandateSource{
		single: map[string]filing.MandateSnapshot{
			"mandate-existing": {
				MandateReference: "mandate-existing",
				ClientReference:  "client-existing", RepresentativeReference: "taxpayer-rep",
				RepresentativePrincipal: "principal-rep",
				Actions:                 []string{"file_vat_return"}, TaxTypes: []string{"vat", "paye"},
				ValidFrom: "2026-12-01", ValidUntil: "2027-12-01",
				State: "revoked", EndedAt: &endedAt, Revision: 4,
			},
		},
		all: []filing.MandateSnapshot{
			{
				MandateReference: "mandate-existing", ClientReference: "stale-client",
				RepresentativeReference: "taxpayer-rep", RepresentativePrincipal: "stale-principal",
				Actions: []string{"read_obligations"}, TaxTypes: []string{"vat"},
				ValidFrom: "2026-12-01", ValidUntil: "2027-12-01",
				State: "accepted", Revision: 2,
			},
			{
				MandateReference: "mandate-rep-a", ClientReference: "client-a",
				RepresentativeReference: "taxpayer-rep", RepresentativePrincipal: "principal-rep",
				Actions: []string{"file_return"}, TaxTypes: []string{"vat"},
				ValidFrom: "2026-12-01", ValidUntil: "2027-12-01",
				State: "accepted", Revision: 2,
			},
			{
				MandateReference: "mandate-other", ClientReference: "client-b",
				RepresentativeReference: "taxpayer-other", RepresentativePrincipal: "principal-other",
				Actions: []string{"read_obligations"}, TaxTypes: []string{"vat"},
				ValidFrom: "2026-12-01", ValidUntil: "2027-12-01",
				State: "accepted", Revision: 2,
			},
		},
	}
	projector := filing.NewViewProjector(nil, c).SetMandateSnapshotSource(source)
	receiver := filing.NewViewReceiver(filing.NewInbox(st, c, filing.WithInboxApply(projector.Apply)))
	const existing = "mandate-existing"
	fields := f4bAcceptedFields(existing)
	accepted := f4bMandateEvent(t, "evt-existing-accepted", filing.EventTypeMandateAccepted,
		"mandate_accepted", existing, 2, inboxInstant, fields)
	if err := receiver.Receive(t.Context(), filing.Destination, accepted); err != nil {
		t.Fatalf("receive stale accepted event: %v", err)
	}
	if state := f4bMandateState(t, st, existing); state != "revoked" {
		t.Fatalf("bootstrapped mandate state = %q, want snapshot state revoked", state)
	}
	var storedEnded time.Time
	if err := st.QueryRow(t.Context(),
		`SELECT ended_at FROM mandate_view WHERE mandate_reference = $1`, existing).
		Scan(&storedEnded); err != nil || !storedEnded.Equal(endedAt) {
		t.Fatalf("bootstrapped ended_at = %s, %v; want %s", storedEnded, err, endedAt)
	}
	if got := f4bScopeRows(t, st, existing); !slices.Equal(got, []string{"file_return:vat"}) {
		t.Fatalf("bootstrapped legacy scope = %v, want [file_return:vat]", got)
	}

	roleAt := inboxInstant.Add(time.Minute)
	suspended := f4bRoleEvent(t, "evt-role-suspended", filing.EventTypeRepresentativeRoleSuspended,
		"representative_role_suspended", "agent-rep", 3, roleAt, "taxpayer-rep", "principal-rep", "suspended")
	if err := receiver.Receive(t.Context(), filing.Destination, suspended); err != nil {
		t.Fatalf("receive role suspended: %v", err)
	}
	if state := f4bMandateState(t, st, "mandate-rep-a"); state != "suspended" {
		t.Fatalf("mandate after suspension = %q, want suspended", state)
	}
	if state := f4bMandateState(t, st, "mandate-other"); state != "accepted" {
		t.Fatalf("other representative mandate after suspension = %q, want accepted", state)
	}
	reinstated := f4bRoleEvent(t, "evt-role-reinstated", filing.EventTypeRepresentativeRoleReinstated,
		"representative_role_reinstated", "agent-rep", 4, roleAt.Add(time.Minute),
		"taxpayer-rep", "principal-rep", "verified")
	if err := receiver.Receive(t.Context(), filing.Destination, reinstated); err != nil {
		t.Fatalf("receive role reinstated: %v", err)
	}
	if state := f4bMandateState(t, st, "mandate-rep-a"); state != "accepted" {
		t.Fatalf("mandate after reinstatement = %q, want accepted", state)
	}
	closedAt := roleAt.Add(2 * time.Minute)
	closed := f4bRoleEvent(t, "evt-role-closed", filing.EventTypeRepresentativeRoleClosed,
		"representative_role_closed", "agent-rep", 5, closedAt,
		"taxpayer-rep", "principal-rep", "withdrawn")
	if err := receiver.Receive(t.Context(), filing.Destination, closed); err != nil {
		t.Fatalf("receive role closed: %v", err)
	}
	if state := f4bMandateState(t, st, "mandate-rep-a"); state != "ended" {
		t.Fatalf("mandate after role closure = %q, want ended", state)
	}
}

func TestMandateViewDeliveredRepeatedlyInEitherOrder(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		run   func(t *testing.T, st *store.Store, receiver *filing.ViewReceiver)
		state string
		scope []string
	}{
		{
			name: "accepted twice",
			run: func(t *testing.T, _ *store.Store, receiver *filing.ViewReceiver) {
				event := f4bMandateEvent(t, "evt-accepted", filing.EventTypeMandateAccepted,
					"mandate_accepted", "mandate-accepted", 2, inboxInstant,
					f4bAcceptedFields("mandate-accepted"))
				for range 2 {
					if err := receiver.Receive(t.Context(), filing.Destination, event); err != nil {
						t.Fatalf("receive accepted: %v", err)
					}
				}
			},
			state: "accepted",
			scope: []string{"file_return:paye", "file_return:vat", "read_obligations:paye", "read_obligations:vat"},
		},
		{
			name: "revoked before accepted settles revoked",
			run: func(t *testing.T, _ *store.Store, receiver *filing.ViewReceiver) {
				fields := f4bAcceptedFields("mandate-revoked-first")
				fields["state"] = "revoked"
				revoked := f4bMandateEvent(t, "evt-revoked", filing.EventTypeMandateRevoked,
					"mandate_revoked", "mandate-revoked-first", 3,
					inboxInstant.Add(time.Hour), fields)
				if err := receiver.Receive(t.Context(), filing.Destination, revoked); err != nil {
					t.Fatalf("receive revocation first: %v", err)
				}
				accepted := f4bMandateEvent(t, "evt-accepted", filing.EventTypeMandateAccepted,
					"mandate_accepted", "mandate-revoked-first", 2, inboxInstant,
					f4bAcceptedFields("mandate-revoked-first"))
				if err := receiver.Receive(t.Context(), filing.Destination, accepted); err != nil {
					t.Fatalf("receive older acceptance: %v", err)
				}
			},
			state: "revoked",
			scope: []string{"file_return:paye", "file_return:vat", "read_obligations:paye", "read_obligations:vat"},
		},
		{
			name: "accepted twice with revocation between",
			run: func(t *testing.T, _ *store.Store, receiver *filing.ViewReceiver) {
				ref := "mandate-between"
				accepted := f4bMandateEvent(t, "evt-accepted", filing.EventTypeMandateAccepted,
					"mandate_accepted", ref, 2, inboxInstant, f4bAcceptedFields(ref))
				if err := receiver.Receive(t.Context(), filing.Destination, accepted); err != nil {
					t.Fatalf("receive accepted: %v", err)
				}
				fields := f4bAcceptedFields(ref)
				fields["state"] = "revoked"
				revoked := f4bMandateEvent(t, "evt-revoked", filing.EventTypeMandateRevoked,
					"mandate_revoked", ref, 3, inboxInstant.Add(time.Hour), fields)
				if err := receiver.Receive(t.Context(), filing.Destination, revoked); err != nil {
					t.Fatalf("receive revoked: %v", err)
				}
				if err := receiver.Receive(t.Context(), filing.Destination, accepted); err != nil {
					t.Fatalf("receive duplicate accepted: %v", err)
				}
			},
			state: "revoked",
			scope: []string{"file_return:paye", "file_return:vat", "read_obligations:paye", "read_obligations:vat"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := openFilingTestStore(t)
			c := clock.NewFixedClock(inboxInstant)
			projector := filing.NewViewProjector(nil, c)
			receiver := filing.NewViewReceiver(filing.NewInbox(st, c, filing.WithInboxApply(projector.Apply)))
			tc.run(t, st, receiver)
			ref := "mandate-accepted"
			if tc.name == "revoked before accepted settles revoked" {
				ref = "mandate-revoked-first"
			}
			if tc.name == "accepted twice with revocation between" {
				ref = "mandate-between"
			}
			if got := fieldCount(t, st, `SELECT count(*) FROM mandate_view WHERE mandate_reference = $1`, ref); got != 1 {
				t.Fatalf("mandate rows = %d, want 1", got)
			}
			if state := f4bMandateState(t, st, ref); state != tc.state {
				t.Fatalf("state = %q, want %q", state, tc.state)
			}
			if got := f4bScopeRows(t, st, ref); !slices.Equal(got, tc.scope) {
				t.Fatalf("scope = %v, want %v", got, tc.scope)
			}
		})
	}
}

func fieldCount(t *testing.T, st *store.Store, query string, args ...any) int {
	t.Helper()
	var n int
	if err := st.QueryRow(t.Context(), query, args...).Scan(&n); err != nil {
		t.Fatalf("count %q: %v", query, err)
	}
	return n
}

func f4bMandateState(t *testing.T, st *store.Store, ref string) string {
	t.Helper()
	var state string
	if err := st.QueryRow(t.Context(),
		`SELECT state FROM mandate_view WHERE mandate_reference = $1`, ref).Scan(&state); err != nil {
		t.Fatalf("read mandate state %s: %v", ref, err)
	}
	return state
}

func f4bScopeRows(t *testing.T, st *store.Store, ref string) []string {
	t.Helper()
	rows, err := st.Query(t.Context(),
		`SELECT action, tax_type FROM mandate_view_scope
		 WHERE mandate_reference = $1 ORDER BY action, tax_type`, ref)
	if err != nil {
		t.Fatalf("read mandate scope rows: %v", err)
	}
	defer rows.Close()
	out := make([]string, 0)
	for rows.Next() {
		var action, taxType string
		if err := rows.Scan(&action, &taxType); err != nil {
			t.Fatalf("scan mandate scope row: %v", err)
		}
		out = append(out, action+":"+taxType)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate mandate scope rows: %v", err)
	}
	return out
}

func TestF4bMandateRefusalsLeaveViewUnchanged(t *testing.T) {
	t.Parallel()
	st := openFilingTestStore(t)
	c := clock.NewFixedClock(inboxInstant)
	projector := filing.NewViewProjector(nil, c)
	receiver := filing.NewViewReceiver(filing.NewInbox(st, c, filing.WithInboxApply(projector.Apply)))
	const good = "mandate-good"
	if err := receiver.Receive(t.Context(), filing.Destination,
		f4bMandateEvent(t, "evt-good", filing.EventTypeMandateAccepted, "mandate_accepted",
			good, 2, inboxInstant, f4bAcceptedFields(good))); err != nil {
		t.Fatalf("receive good mandate: %v", err)
	}
	badFields := func(mutate func(map[string]any)) map[string]any {
		fields := f4bAcceptedFields("mandate-bad")
		mutate(fields)
		return fields
	}
	cases := []struct {
		name  string
		event func() filing.Event
	}{
		{
			name: "missing scope",
			event: func() filing.Event {
				fields := badFields(func(m map[string]any) { delete(m, "client_reference") })
				return f4bMandateEvent(t, "evt-bad-1", filing.EventTypeMandateAccepted,
					"mandate_accepted", "mandate-bad", 2, inboxInstant, fields)
			},
		},
		{
			name: "invalid dates",
			event: func() filing.Event {
				fields := badFields(func(m map[string]any) {
					m["valid_from"] = "2026-12-02"
					m["valid_until"] = "2026-12-01"
				})
				return f4bMandateEvent(t, "evt-bad-2", filing.EventTypeMandateAccepted,
					"mandate_accepted", "mandate-bad", 2, inboxInstant, fields)
			},
		},
		{
			name: "target mismatch",
			event: func() filing.Event {
				fields := badFields(func(m map[string]any) { m["target"] = "mandate-other" })
				return f4bMandateEvent(t, "evt-bad-3", filing.EventTypeMandateAccepted,
					"mandate_accepted", "mandate-bad", 2, inboxInstant, fields)
			},
		},
		{
			name: "role missing representative",
			event: func() filing.Event {
				event := f4bRoleEvent(t, "evt-bad-4", filing.EventTypeRepresentativeRoleSuspended,
					"representative_role_suspended", "agent-rep", 2, inboxInstant,
					"taxpayer-rep", "principal-rep", "suspended")
				var payload map[string]any
				if err := json.Unmarshal(event.Data, &payload); err != nil {
					t.Fatalf("decode role payload: %v", err)
				}
				delete(payload, "representative_principal")
				event.Data = inboxPayload(t, payload)
				return event
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := receiver.Receive(t.Context(), filing.Destination, tc.event()); err == nil {
				t.Fatal("malformed mandate event was accepted")
			}
			if got := fieldCount(t, st, `SELECT count(*) FROM mandate_view`); got != 1 {
				t.Fatalf("mandate rows after refusal = %d, want 1", got)
			}
			if state := f4bMandateState(t, st, good); state != "accepted" {
				t.Fatalf("existing mandate state after refusal = %q, want accepted", state)
			}
			if got := f4bScopeRows(t, st, "mandate-bad"); len(got) != 0 {
				t.Fatalf("refused mandate left scope rows %v", got)
			}
		})
	}
	if filing.IsMandateEventType("io.civiclevy.registry.mandate_offered") {
		t.Fatal("unsubscribed mandate event reported subscribed")
	}
}

func TestF4bMandateSnapshotErrorsRollBackDelivery(t *testing.T) {
	t.Parallel()
	st := openFilingTestStore(t)
	c := clock.NewFixedClock(inboxInstant)
	source := &f4bMandateSource{
		singleErr: map[string]error{"mandate-fail": errors.New("snapshot unavailable")},
		allErr:    errors.New("snapshots unavailable"),
	}
	projector := filing.NewViewProjector(nil, c).SetMandateSnapshotSource(source)
	receiver := filing.NewViewReceiver(filing.NewInbox(st, c, filing.WithInboxApply(projector.Apply)))
	const ref = "mandate-fail"
	if err := receiver.Receive(t.Context(), filing.Destination,
		f4bMandateEvent(t, "evt-fail-1", filing.EventTypeMandateAccepted, "mandate_accepted",
			ref, 2, inboxInstant, f4bAcceptedFields(ref))); err == nil {
		t.Fatal("mandate snapshot error was swallowed")
	}
	if got := fieldCount(t, st, `SELECT count(*) FROM mandate_view`); got != 0 {
		t.Fatalf("mandate rows after snapshot error = %d, want 0", got)
	}
	if err := receiver.Receive(t.Context(), filing.Destination,
		f4bRoleEvent(t, "evt-fail-2", filing.EventTypeRepresentativeRoleSuspended,
			"representative_role_suspended", "agent-rep", 2, inboxInstant,
			"taxpayer-rep", "principal-rep", "suspended")); err == nil {
		t.Fatal("mandate snapshots error was swallowed")
	}
	if got := fieldCount(t, st, `SELECT count(*) FROM inbox_event`); got != 0 {
		t.Fatalf("inbox rows after snapshot errors = %d, want 0", got)
	}
}

func TestF4bMandateScopeTrimsAndDeduplicates(t *testing.T) {
	t.Parallel()
	st := openFilingTestStore(t)
	c := clock.NewFixedClock(inboxInstant)
	projector := filing.NewViewProjector(nil, c)
	receiver := filing.NewViewReceiver(filing.NewInbox(st, c, filing.WithInboxApply(projector.Apply)))
	const ref = "mandate-trim"
	fields := f4bAcceptedFields(ref)
	fields["actions"] = []string{" file_return ", "file_return", "file_vat_return", "", "   "}
	fields["tax_types"] = []string{" vat ", "vat", "", "  "}
	event := f4bMandateEvent(t, "evt-trim", filing.EventTypeMandateAccepted,
		"mandate_accepted", ref, 2, time.Time{}, fields)
	if err := receiver.Receive(t.Context(), filing.Destination, event); err != nil {
		t.Fatalf("receive trimmed mandate: %v", err)
	}
	if got := f4bScopeRows(t, st, ref); !slices.Equal(got, []string{"file_return:vat"}) {
		t.Fatalf("trimmed scope rows = %v, want [file_return:vat]", got)
	}
	var updatedAt time.Time
	if err := st.QueryRow(t.Context(),
		`SELECT updated_at FROM mandate_view WHERE mandate_reference = $1`, ref).
		Scan(&updatedAt); err != nil || !updatedAt.Equal(inboxInstant) {
		t.Fatalf("mandate updated_at = %s, %v; want %s", updatedAt, err, inboxInstant)
	}
}
