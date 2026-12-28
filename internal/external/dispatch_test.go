package external_test

import (
	"context"
	"errors"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/external"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

type receiver struct {
	calls  int
	fields map[string]string
}

func (r *receiver) Receive(_ context.Context, _ string, fields map[string]string) error {
	r.calls++
	r.fields = fields
	return nil
}

func example(t *testing.T) *countrypack.Pack {
	t.Helper()
	p, err := testpack.Default(clock.NewFixedClock(time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func request(g countrypack.Grant) external.Request {
	r := external.Request{Actor: "service", Office: "A", Correlation: "attempt-1", Recipient: g.Recipient,
		Instrument: g.Instrument, Purpose: g.Purpose, Fields: make(map[string]string)}
	for _, f := range g.Fields {
		r.Fields[f] = "synthetic"
	}
	return r
}

func TestDispatchSharingBasis(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, reason string
		change       func(*external.Request, *countrypack.Grant)
	}{
		{"exact match at inclusive start", "", nil},
		{"one extra field", "field_not_permitted", func(r *external.Request, _ *countrypack.Grant) { r.Fields["bank_token"] = "secret" }},
		{"expired at exclusive end", "expired", func(_ *external.Request, g *countrypack.Grant) {
			g.ValidUntil = "2026-01-01"
			g.ValidFrom = "2025-01-01"
		}},
		{"wrong purpose", "purpose_mismatch", func(r *external.Request, _ *countrypack.Grant) { r.Purpose += " " }},
		{"wrong recipient", "recipient_mismatch", func(r *external.Request, _ *countrypack.Grant) { r.Recipient = "bank" }},
		{"unknown instrument", "unknown_instrument", func(r *external.Request, _ *countrypack.Grant) { r.Instrument = "missing" }},
		{"revoked", "disabled", func(_ *external.Request, g *countrypack.Grant) { g.Enabled = false }},
		{"not yet valid", "not_yet_valid", func(_ *external.Request, g *countrypack.Grant) { g.ValidFrom = "2026-01-02" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := storetest.NewRegistry(t)
			p := example(t)
			r := request(p.Grants[0])
			if tc.change != nil {
				tc.change(&r, &p.Grants[0])
			}
			at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			fake := &receiver{}
			d := external.NewDispatcher(s, clock.NewFixedClock(at), func() *countrypack.Pack { return p }, map[string]external.Receiver{r.Recipient: fake})
			err := d.Dispatch(t.Context(), r)
			outcome, basis := assertDispatchOutcome(t, tc.reason, err, r, fake, p)
			assertDispatchHistory(t, s, r, tc.reason, outcome, basis, at)
		})
	}
}

func assertDispatchOutcome(t *testing.T, reason string, err error, r external.Request, fake *receiver, p *countrypack.Pack) (string, string) {
	t.Helper()
	if reason == "" {
		if err != nil || fake.calls != 1 || !maps.Equal(fake.fields, r.Fields) {
			t.Fatalf("dispatch: %v, receiver: %+v", err, fake)
		}
		return "allowed", p.Edition + "/" + p.Grants[0].Instrument
	}
	var denied *external.Denied
	if !errors.As(err, &denied) || denied.Reason != reason || fake.calls != 0 {
		t.Fatalf("dispatch: %v, calls: %d", err, fake.calls)
	}
	return "withheld", r.Instrument
}

func assertDispatchHistory(t *testing.T, s *store.Store, r external.Request, reason, outcome, basis string, at time.Time) {
	t.Helper()
	rows, err := audit.ReadHistory(t.Context(), s, "exchange:"+r.Recipient)
	if err != nil || len(rows) != 1 {
		t.Fatalf("history: %+v, %v", rows, err)
	}
	h := rows[0]
	if h.Outcome != outcome || h.BasisReference != basis || h.Purpose != r.Purpose || h.Reason != reason ||
		h.CorrelationReference != r.Correlation || !h.RecordedAt.Equal(at) || !slices.Equal(h.ChangedFields, slices.Sorted(maps.Keys(r.Fields))) ||
		h.Actor != string(r.Actor) || h.Office != r.Office || h.Action != "exchange_dispatch" {
		t.Fatalf("unexpected dispatch history: %+v", h)
	}
}
