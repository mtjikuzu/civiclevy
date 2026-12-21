package external_test

import (
	"errors"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/external"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func TestEveryRecipientRechecksCurrentAuthority(t *testing.T) {
	t.Parallel()
	p := example(t)
	for i, g := range p.Grants {
		t.Run(g.Recipient, func(t *testing.T) {
			t.Parallel()
			s := storetest.New(t)
			c := clock.NewFixedClock(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC))
			current := p
			fake := &receiver{}
			d := external.NewDispatcher(s, c, func() *countrypack.Pack { return current }, map[string]external.Receiver{g.Recipient: fake})
			r := request(g)
			r.Fields = map[string]string{g.Fields[0]: "synthetic"}
			if err := d.Dispatch(t.Context(), r); err != nil || fake.calls != 1 {
				t.Fatalf("permitted subset: %v, calls %d", err, fake.calls)
			}

			// The same queued request must not retain its earlier authority,
			// even when a replacement covers the same purpose and fields.
			setCurrent := func(next *countrypack.Pack) { current = next }
			assertReplacementAuthority(t, s, d, r, g, i, fake, setCurrent)
		})
	}
}

func assertReplacementAuthority(t *testing.T, s *store.Store, d *external.Dispatcher, r external.Request, g countrypack.Grant, i int, fake *receiver, setCurrent func(*countrypack.Pack)) {
	t.Helper()
	updated := example(t)
	updated.Grants[i].ValidUntil = "2027-01-01"
	replacement := g
	replacement.ValidFrom, replacement.Instrument = "2027-01-01", "replacement"
	updated.Grants = append(updated.Grants, replacement)
	setCurrent(updated)
	assertWithheld(t, d, r, "expired")
	r.Instrument = replacement.Instrument
	r.Fields["private_notes"] = "secret"
	assertWithheld(t, d, r, "field_not_permitted")
	if fake.calls != 1 {
		t.Fatalf("withheld calls reached receiver: %d", fake.calls)
	}
	delete(r.Fields, "private_notes")
	if err := d.Dispatch(t.Context(), r); err != nil || fake.calls != 2 {
		t.Fatalf("replacement grant: %v, calls %d", err, fake.calls)
	}
	h, err := audit.ReadHistory(t.Context(), s, "exchange:"+g.Recipient)
	if err != nil || len(h) != 4 || h[1].Reason != "expired" || h[2].Reason != "field_not_permitted" || h[3].BasisReference != updated.Edition+"/replacement" {
		t.Fatalf("attempt history: %+v, %v", h, err)
	}
}

func assertWithheld(t *testing.T, d *external.Dispatcher, r external.Request, reason string) {
	t.Helper()
	err := d.Dispatch(t.Context(), r)
	var denied *external.Denied
	if !errors.As(err, &denied) || denied.Reason != reason {
		t.Fatalf("dispatch: %v, want withholding for %s", err, reason)
	}
}

func TestDispatchFailsClosed(t *testing.T) {
	t.Parallel()
	s := storetest.New(t)
	p := example(t)
	c := clock.NewFixedClock(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC))
	r := request(p.Grants[0])
	fake := &receiver{}
	d := external.NewDispatcher(s, c, func() *countrypack.Pack { return p }, map[string]external.Receiver{r.Recipient: fake})
	other := p.Grants[0]
	other.Instrument = "overlapping"
	p.Grants = append(p.Grants, other)
	assertWithheld(t, d, r, "ambiguous")
	p = example(t)
	p.Grants[0].ValidUntil = "invalid"
	assertWithheld(t, d, r, "invalid_dates")
	p = nil
	assertWithheld(t, d, r, "unknown_instrument")
	p = example(t)
	if _, err := s.Exec(t.Context(), "ALTER TABLE history_record RENAME TO unavailable_history"); err != nil {
		t.Fatal(err)
	}
	if err := d.Dispatch(t.Context(), r); err == nil || fake.calls != 0 {
		t.Fatalf("dispatch with unavailable history: %v, calls %d", err, fake.calls)
	}
}
