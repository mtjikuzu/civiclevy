package taxpayer

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// ConsultationSigner signs only the public response and its lookup context.
type ConsultationSigner interface {
	SignConsultation(domain.Consultation) (string, error)
}

type validity struct {
	domain.PublicValidity
	AnswerTime string `json:"answer_time,omitempty"`
	Reference  string `json:"consultation_reference,omitempty"`
}

type lookupRow struct {
	parent, start, end, name, state, vatStart, vatEnd string
	business                                          bool
}

const (
	suspended    = "suspended"
	deregistered = "deregistered"
	inactive     = "inactive"
)

func (r lookupRow) project(vat bool, day string) domain.PublicValidity {
	status := r.parent
	if vat {
		status = r.vatStatus(day)
		r.start = r.vatStart
		if r.vatEnd != "" {
			r.end = r.vatEnd
		}
	}
	if status != StatusActive && status != suspended && status != deregistered {
		return domain.PublicValidity{Status: inactive}
	}
	out := domain.PublicValidity{Status: status, Valid: status == StatusActive}
	if r.business || vat {
		out.Name = r.name
		out.Effective = r.start
		if status == deregistered {
			out.Cessation = r.end
		}
	}
	return out
}

func (r lookupRow) vatStatus(day string) string {
	switch {
	case r.state == "closed" || (r.vatEnd != "" && r.vatEnd <= day):
		return deregistered
	case r.state != StatusActive && r.state != suspended, r.vatStart == "", r.vatStart > day:
		return inactive
	case r.parent != StatusActive:
		return r.parent
	default:
		return r.state
	}
}

type lookupWindow struct {
	mu       sync.Mutex
	accepted []lookupHit
}
type lookupHit struct {
	client string
	at     time.Time
}

// Store only admitted requests for the rolling minute, bounded by the
// overall limit even if every request comes from a different address.
func (w *lookupWindow) admit(client string, now time.Time, limits countrypack.PublicLookup) time.Duration {
	w.mu.Lock()
	defer w.mu.Unlock()
	cutoff := now.Add(-time.Minute)
	for len(w.accepted) > 0 && !w.accepted[0].at.After(cutoff) {
		w.accepted = w.accepted[1:]
	}
	count := 0

	for i := len(w.accepted) - 1; i >= 0; i-- {
		h := w.accepted[i]
		if h.client == client {
			count++
		}
		if count >= limits.PerClientPerMinute || len(w.accepted)-i >= limits.OverallPerMinute {
			return h.at.Add(time.Minute).Sub(now)
		}
	}

	w.accepted = append(w.accepted, lookupHit{client, now})
	return 0
}

func (s *Service) permitted(day string) bool {
	g, ok := s.pack.ValidityGrant()
	return ok && s.pack.PublicLookup.Enabled && g.Enabled && g.ValidFrom <= day && day < g.ValidUntil
}

var (
	errInvalidNumber = errors.New("invalid lookup number")
	errWithheld      = errors.New("lookup withheld")
)

func (s *Service) number(input string) (string, bool) {
	tin := s.rule.SearchTIN(input)
	if s.rule.ValidTIN(tin) {
		return tin, false
	}
	tax, ok := s.pack.TaxDefinition(countrypack.TaxTypeVAT)
	suffix, found := strings.CutPrefix(input, tax.FINPrefix+"-")
	if ok && tax.FINPrefix != "" && found && suffix != "" && strings.Trim(suffix, "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567") == "" {
		return input, true
	}
	return "", false
}

func (s *Service) lookup(ctx context.Context, client, input, id string, signer ConsultationSigner) (validity, time.Duration, error) {
	now := s.clock.Now().UTC()
	day := now.Format(time.DateOnly)
	event := audit.Event{
		Actor: "anonymous", Office: "public", Channel: audit.ChannelNone, Correlation: id,
		Target: "public_validity", TargetKind: "public_validity", Purpose: "validity",
	}
	if retry := s.window.admit(client, now, s.pack.PublicLookup); retry > 0 {
		event.Reason = "limited"
		return validity{}, retry, s.audit.RecordReadDenied(ctx, s.store, event)
	}
	number, vat := s.number(input)
	if number == "" {
		event.Reason = "invalid"
		return validity{}, 0, errors.Join(errInvalidNumber, s.audit.RecordReadDenied(ctx, s.store, event))
	}
	if !s.permitted(day) {
		event.Reason = "withheld"
		return validity{}, 0, errors.Join(errWithheld, s.audit.RecordReadDenied(ctx, s.store, event))
	}
	var out validity
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		row, err := lookupNumber(ctx, tx, number, vat)
		if err != nil {
			return err
		}
		out.PublicValidity = row.project(vat, day)
		if (row.business || vat) && out.Status != inactive {
			out.AnswerTime = now.Format(time.RFC3339Nano)
			out.Reference, err = signer.SignConsultation(domain.Consultation{Number: number, AnswerTime: out.AnswerTime, Result: out.PublicValidity})
			if err != nil {
				return err
			}
		}
		event.Reason = out.Status
		return s.audit.RecordRead(ctx, tx, event)
	})
	return out, 0, err
}
