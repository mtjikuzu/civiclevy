package party

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io/fs"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/external"
)

const (
	companyRecipient = "company"
	companyPurpose   = "verify organisation"
)

// CompanyCheck describes the lookup for this exact draft revision.
type CompanyCheck struct {
	Correlation string                 `json:"correlation"`
	Outcome     string                 `json:"outcome"`
	Facts       *external.CompanyFacts `json:"facts,omitempty"`
}

type companyAttempt struct {
	actor       domain.PrincipalID
	correlation string
	attempt     int
	recordedAt  time.Time
	retryAt     *time.Time
}

// SetCompanyRegistry enables local company checks before the service starts.
func (s *Service) SetCompanyRegistry(files fs.FS) { s.companyRegistry = files }

func (s *Service) refreshDraft(ctx context.Context, tx pgx.Tx, d *Draft, actor domain.PrincipalID, gleif bool) error {
	if err := s.refreshEntity(ctx, tx, *d, gleif); err != nil {
		return err
	}
	if s.companyRegistry == nil || d.Kind != kindOrganisation || d.Profile.CompanyNumber == nil || d.Purpose == PurposeProfileAmendment {
		return nil
	}
	return s.checkCompany(ctx, tx, d, companyAttempt{actor: actor, correlation: rand.Text(), attempt: 1})
}

func (s *Service) lookupCompany(ctx context.Context, d *Draft, a companyAttempt) (*external.CompanyFacts, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Duration(s.pack.Checks.CompanyEntrySeconds)*time.Second)
	defer cancel()
	receiver := &external.LocalCompany{Files: s.companyRegistry, Today: s.clock.Now().UTC()}
	dispatcher := external.NewDispatcher(s.store, s.clock, func() *countrypack.Pack { return s.pack }, map[string]external.Receiver{companyRecipient: receiver})
	req := external.Request{
		Actor: a.actor, Office: d.Office, Correlation: a.correlation,
		Recipient: companyRecipient, Purpose: companyPurpose,
		Fields: map[string]string{"company_number": *d.Profile.CompanyNumber},
	}
	for _, g := range s.pack.Grants {
		if g.Recipient == companyRecipient && g.Purpose == companyPurpose {
			req.Instrument = g.Instrument
			break
		}
	}
	if err := dispatcher.Dispatch(ctx, req); err != nil {
		return nil, err
	}
	return receiver.Facts, ctx.Err()
}

func matchesCompany(p Profile, f *external.CompanyFacts) bool {
	return f != nil &&
		(p.RegisteredName == nil || *p.RegisteredName == f.LegalName) &&
		(p.IncorporationDate == nil || *p.IncorporationDate == f.IncorporationDate)
}

func (s *Service) checkCompany(ctx context.Context, tx pgx.Tx, d *Draft, a companyAttempt) error {
	facts, err := s.lookupCompany(ctx, d, a)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	a.recordedAt = s.clock.Now().UTC()
	check := &CompanyCheck{Correlation: a.correlation}
	var sealed []byte
	switch {
	case errors.As(err, new(*external.Denied)):
		check.Outcome = "blocked"
	case err != nil:
		check.Outcome = "unavailable"
		if a.attempt <= len(s.pack.Checks.RetryDelaySeconds) {
			check.Outcome = "pending"
			due := a.recordedAt.Add(time.Duration(s.pack.Checks.RetryDelaySeconds[a.attempt-1]) * time.Second)
			a.retryAt = &due
		}
	case !matchesCompany(d.Profile, facts):
		check.Outcome = "unverified"
	default:
		check.Outcome = "verified"
		check.Facts = facts
		raw, err := json.Marshal(facts)
		if err != nil {
			return err
		}
		sealed, err = s.ownershipKey.Seal(raw)
		if err != nil {
			return err
		}
	}
	d.CompanyCheck = check
	return insertCompanyAttempt(ctx, tx, d, a, s.pack.Edition, sealed)
}

// RetryCompanyEntry processes one due attempt per poll. The original revision
// remains the only possible destination, even if capture continues during I/O.
func (s *Service) RetryCompanyEntry(ctx context.Context) error {
	if s.companyRegistry == nil {
		return nil
	}
	return s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		ref, rev, a, err := dueCompanyAttempt(ctx, tx, s.clock.Now().UTC())
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		d, found, err := loadDraft(ctx, tx, ref, false)
		if err != nil || !found || d.Revision != rev || d.State != string(StateDraft) {
			return err
		}
		return s.checkCompany(ctx, tx, &d, a)
	})
}
