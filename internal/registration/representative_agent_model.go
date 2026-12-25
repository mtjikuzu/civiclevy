package registration

import (
	"context"
	"crypto/rand"
	"strings"
	"sync"
	"time"
)

// Representative role vocabulary and history actions.
const (
	RepresentativeStateVerified    = "verified"
	ActionRepresentativeRegistered = "representative_registered"

	refusalTargetRepresentative = "representative-agent"
	representativePurpose       = "representative-agent"
	kindPointer                 = "/kind"
	practiceNumberPointer       = "/practice_number"
	reasonUnknownRepresentative = "unknown_kind"
	reasonPracticeCheckFailed   = "practice_check_failed"
	reasonPracticeInUse         = "practice_number_in_use"
)

// RepresentativeRegistrationRequest links one verified representative role to an
// active full taxpayer. PracticeNumber is required when the pack kind carries a
// licence format.
type RepresentativeRegistrationRequest struct {
	Kind           string `json:"kind"`
	PracticeNumber string `json:"practice_number,omitempty"`
}

// RepresentativeAgent is one representative role: verified at registration, then
// possibly suspended, reinstated or withdrawn. ClientCount stays at zero because
// registering a role grants no access to clients.
type RepresentativeAgent struct {
	Reference      string    `json:"reference"`
	Taxpayer       string    `json:"taxpayer"`
	TIN            string    `json:"tin"`
	Kind           string    `json:"kind"`
	PracticeNumber string    `json:"practice_number,omitempty"`
	State          string    `json:"state"`
	ClientCount    int       `json:"client_count"`
	PackVersion    string    `json:"pack_version"`
	Revision       int       `json:"revision"`
	CreatedAt      time.Time `json:"created_at"`

	principal string `json:"-"`
}

func representativeReference() string {
	return "representative-" + strings.ToLower(rand.Text())
}

// PracticeCheckAdapter simulates a professional practice-number check. It
// never contacts a live professional register.
type PracticeCheckAdapter interface {
	CheckPractice(ctx context.Context, kind, practiceNumber string) (bool, error)
}

// LocalPracticeCheckAdapter is the deterministic in-process practice-number
// simulator. Unknown numbers fail the check; tests seed explicit outcomes.
type LocalPracticeCheckAdapter struct {
	mu       sync.RWMutex
	verified map[string]bool
}

// NewLocalPracticeCheckAdapter constructs an empty practice-number simulator.
func NewLocalPracticeCheckAdapter() *LocalPracticeCheckAdapter {
	return &LocalPracticeCheckAdapter{verified: make(map[string]bool)}
}

func practiceCheckKey(kind, practiceNumber string) string {
	return strings.TrimSpace(kind) + "|" + strings.TrimSpace(practiceNumber)
}

// SeedVerified marks one practice number as matching its professional register.
func (a *LocalPracticeCheckAdapter) SeedVerified(kind, practiceNumber string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.verified[practiceCheckKey(kind, practiceNumber)] = true
}

// SeedFailed marks one practice number as failing the professional register check.
func (a *LocalPracticeCheckAdapter) SeedFailed(kind, practiceNumber string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.verified[practiceCheckKey(kind, practiceNumber)] = false
}

// CheckPractice reports the seeded outcome for the kind and practice number.
func (a *LocalPracticeCheckAdapter) CheckPractice(_ context.Context, kind, practiceNumber string) (bool, error) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.verified[practiceCheckKey(kind, practiceNumber)], nil
}
