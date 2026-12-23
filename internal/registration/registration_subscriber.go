package registration

import (
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

// LocalRegistrationSubscriber simulates ordered delivery for one registration
// and business day. The caller serializes delivery and snapshot completion.
// Approved details are invalidations: fetch protected values through v1, never
// distribute the declarations themselves through the general outbox.
type LocalRegistrationSubscriber struct {
	Reference, Day string
	ReadAt         func(time.Time) (Snapshot, error)

	view     Snapshot
	buffered []outbox.Event
	required int
	recorded time.Time
}

// Eligibility fails closed during bootstrap and after any missing declaration.
func (s *LocalRegistrationSubscriber) Eligibility() string {
	if s.view.DatedFacts == nil || s.required != 0 {
		return snapshotMissingEvidence
	}
	return s.view.Eligibility
}

// Install completes a scoped snapshot read. A stale or incomplete result
// cannot clear a gap, even if the missed event arrives in the meantime.
func (s *LocalRegistrationSubscriber) Install(v Snapshot) error {
	if err := s.replace(v); err != nil {
		return err
	}
	pending := s.buffered
	s.buffered = nil
	for i, e := range pending {
		if err := s.apply(e); err != nil {
			s.buffered = pending[i:]
			return err
		}
	}
	return nil
}

func (s *LocalRegistrationSubscriber) replace(v Snapshot) error {
	if s.view.DatedFacts != nil && v.DatedFacts != nil && v.DetailsVersion < s.view.DetailsVersion {
		return domain.NewConflict(domain.ReasonStaleRevision, "/details_version", "registration snapshot is stale")
	}
	if v.RegistrationReference != s.Reference || v.Date != s.Day || v.DatedFacts == nil ||
		v.Eligibility == snapshotMissingEvidence || v.DetailsVersion < max(1, s.required) ||
		v.Cutoff.Before(s.recorded) || v.Cutoff.Before(s.view.Cutoff) {
		return domain.NewConflict(domain.ReasonInvalidState, "/snapshot", "registration snapshot does not match the subscription")
	}
	s.view = v
	s.required = 0
	return nil
}

// Receive buffers facts until the initial read completes. Version is the
// idempotency key within this registration's approved declaration stream.
func (s *LocalRegistrationSubscriber) Receive(e outbox.Event) error {
	d, err := e.CanonicalData()
	if err != nil {
		return err
	}
	if d.SchemaVersion != 1 || d.Action != "details_approved" || e.Subject != s.Reference ||
		d.Target != s.Reference || d.RegistrationReference != s.Reference || d.OrderingKey != s.Reference ||
		!validDetailChange(d.DetailChange) {
		return domain.ErrMalformedPayload
	}
	if d.DetailChange.EffectiveDate > s.Day {
		return nil
	}
	if s.view.DatedFacts == nil {
		s.buffered = append(s.buffered, e)
		return nil
	}
	return s.apply(e)
}

func validDetailChange(c *outbox.DetailChange) bool {
	return c != nil && validDay(c.EffectiveDate) && c.Version > 1 && c.CorrectsVersion == c.Version-1
}

func (s *LocalRegistrationSubscriber) apply(e outbox.Event) error {
	c := e.Data.DetailChange
	if c.Version <= s.view.DetailsVersion {
		return nil
	}
	gap := s.required != 0 || c.CorrectsVersion != s.view.DetailsVersion
	s.required = max(s.required, c.Version)
	at := e.Time.Truncate(time.Microsecond)
	if at.After(s.recorded) {
		s.recorded = at
	}
	if gap || s.ReadAt == nil {
		return nil
	}
	v, err := s.ReadAt(at)
	if err != nil {
		return err
	}
	return s.replace(v)
}
