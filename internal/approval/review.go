// Package approval checks ordered votes against a pinned review schedule.
// The owner verifies live authority, scope and revision before adding a vote
// and persists the votes and transition together.
package approval

import (
	"errors"
	"slices"
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Refusal reasons distinguish policy, routing, identity and ordering errors.
var (
	ErrSchedule    = errors.New("invalid approval schedule")
	ErrAmount      = errors.New("no approval route for amount")
	ErrParticipant = errors.New("missing or ineligible approval participant")
	ErrOrder       = errors.New("unexpected approval vote")
)

// Level requires Minimum distinct signers in the named role.
type Level struct {
	Role    string `json:"role"`
	Minimum int    `json:"minimum"`
}

// Band covers [From, Until). A nil Until leaves the last band open.
type Band struct {
	From  domain.Money
	Until *domain.Money
	Chain []Level
}

// Schedule contains either an explicit non-monetary chain or ascending bands.
type Schedule struct {
	Chain []Level
	Bands []Band
}

func validChain(chain []Level, roles []string) bool {
	for _, level := range chain {
		if level.Minimum < 1 || strings.TrimSpace(level.Role) == "" || !slices.Contains(roles, level.Role) {
			return false
		}
	}
	return len(chain) > 0
}

// Validate checks the entire schedule, including levels outside the chosen band.
func (s Schedule) Validate(roles []string) error {
	if s.Bands == nil {
		if !validChain(s.Chain, roles) {
			return ErrSchedule
		}
		return nil
	}
	if s.Chain != nil || len(s.Bands) == 0 {
		return ErrSchedule
	}
	for i, b := range s.Bands {
		if !validChain(b.Chain, roles) || !b.validBounds(s.Bands[0].From) {
			return ErrSchedule
		}
		if i > 0 && !s.Bands[i-1].endsBefore(b.From) {
			return ErrSchedule
		}
	}
	return nil
}

func (b Band) validBounds(unit domain.Money) bool {
	if _, err := b.From.Compare(unit); err != nil || b.From.MinorUnits() < 0 {
		return false
	}
	if b.Until == nil {
		return true
	}
	order, err := b.From.Compare(*b.Until)
	return err == nil && order < 0
}

func (b Band) endsBefore(amount domain.Money) bool {
	return b.Until != nil && b.Until.MinorUnits() <= amount.MinorUnits()
}

// Review holds the facts for a single submitted revision. Roles is the
// catalogue of recognised role codes, independent of the requested levels.
type Review struct {
	Schedule     Schedule
	Amount       *domain.Money
	Roles        []string
	Maker        domain.PrincipalID
	Contributors []domain.PrincipalID
}

// Chain selects the validated levels to pin for the submitted amount.
func (r Review) Chain() ([]Level, error) {
	if err := r.Schedule.Validate(r.Roles); err != nil {
		return nil, err
	}
	if r.Amount == nil && r.Schedule.Chain != nil {
		return r.Schedule.Chain, nil
	}
	if r.Amount == nil {
		return nil, ErrAmount
	}
	for _, b := range r.Schedule.Bands {
		order, err := r.Amount.Compare(b.From)
		if err == nil && order >= 0 && !b.endsBefore(*r.Amount) {
			return b.Chain, nil
		}
	}
	return nil, ErrAmount
}

// Vote records the verified role exercised by a signer on this revision.
type Vote struct {
	Signer domain.PrincipalID
	Role   string
}

// Progress reports the outstanding quorum at the next level.
type Progress struct {
	Complete  bool
	NextRole  string
	Remaining int
}

func missing(id domain.PrincipalID) bool {
	return strings.TrimSpace(id.String()) == ""
}

func (r Review) excludedSigners() (map[domain.PrincipalID]bool, error) {
	if missing(r.Maker) || slices.ContainsFunc(r.Contributors, missing) {
		return nil, ErrParticipant
	}
	excluded := map[domain.PrincipalID]bool{r.Maker: true}
	for _, id := range r.Contributors {
		excluded[id] = true
	}
	return excluded, nil
}

// Evaluate replays the entire ordered vote history including any proposed
// vote. A refusal returns no partial progress.
func (r Review) Evaluate(votes []Vote) (Progress, error) {
	chain, err := r.Chain()
	if err != nil {
		return Progress{}, err
	}
	excluded, err := r.excludedSigners()
	if err != nil {
		return Progress{}, err
	}
	remaining := chain[0].Minimum
	for _, v := range votes {
		if missing(v.Signer) || excluded[v.Signer] {
			return Progress{}, ErrParticipant
		}
		if len(chain) == 0 || v.Role != chain[0].Role {
			return Progress{}, ErrOrder
		}
		excluded[v.Signer] = true
		remaining--
		if remaining == 0 {
			chain = chain[1:]
			if len(chain) > 0 {
				remaining = chain[0].Minimum
			}
		}
	}
	if len(chain) == 0 {
		return Progress{Complete: true}, nil
	}
	return Progress{NextRole: chain[0].Role, Remaining: remaining}, nil
}
