// Package e2e holds the section 6 registry end-to-end journey suite. The
// runner records every required capability R1 through R14, withholds overall
// success when a required capability is missing, skipped or failed, and accepts
// an injected journey list so those reporting rules can be proven in tests.
package e2e

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// Capability names one required registry capability in the journey suite.
type Capability string

// The required capabilities R1 through R14.
const (
	R1  Capability = "R1"
	R2  Capability = "R2"
	R3  Capability = "R3"
	R4  Capability = "R4"
	R5  Capability = "R5"
	R6  Capability = "R6"
	R7  Capability = "R7"
	R8  Capability = "R8"
	R9  Capability = "R9"
	R10 Capability = "R10"
	R11 Capability = "R11"
	R12 Capability = "R12"
	R13 Capability = "R13"
	R14 Capability = "R14"
)

// requiredCapabilities is the explicit, ordered capability list. Nothing in
// the runner depends on map iteration order.
var requiredCapabilities = [...]Capability{
	R1, R2, R3, R4, R5, R6, R7, R8, R9, R10, R11, R12, R13, R14,
}

// RequiredCapabilities returns a copy of the required R1 through R14 list in
// order.
func RequiredCapabilities() []Capability {
	out := make([]Capability, len(requiredCapabilities))
	copy(out, requiredCapabilities[:])
	return out
}

// ErrSkipped marks a journey that reported itself skipped. A skipped required
// capability is a suite failure, never a pass.
var ErrSkipped = errors.New("journey skipped")

// Status is the recorded outcome of one capability in a run.
type Status string

// Recorded capability outcomes.
const (
	StatusPassed      Status = "executed_passed"
	StatusFailed      Status = "executed_failed"
	StatusSkipped     Status = "skipped"
	StatusNotExecuted Status = "not_executed"
)

// Journey is one runnable scenario for a capability.
type Journey struct {
	Capability Capability
	Name       string
	Run        func(context.Context) error
}

// CapabilityResult records what happened to one journey or required
// capability during a run.
type CapabilityResult struct {
	Capability Capability
	Name       string
	Status     Status
	Err        error
}

// Result is the deterministic set of outcomes collected by one run.
type Result struct {
	Required []Capability
	Results  []CapabilityResult
}

// Success reports whether the run succeeded. Every required capability must
// have been executed and passed, no journey may have failed, and an empty
// capability set is always a failure.
func (r Result) Success() bool {
	if len(r.Required) == 0 || len(r.Results) == 0 || hasFailedResult(r.Results) {
		return false
	}
	for _, capability := range r.Required {
		if !requiredCapabilityPassed(r.Results, capability) {
			return false
		}
	}
	return true
}

func hasFailedResult(results []CapabilityResult) bool {
	for _, result := range results {
		if result.Status == StatusFailed {
			return true
		}
	}
	return false
}

func requiredCapabilityPassed(results []CapabilityResult, capability Capability) bool {
	found := false
	for _, result := range results {
		if result.Capability != capability {
			continue
		}
		found = true
		if result.Status != StatusPassed {
			return false
		}
	}
	return found
}

// FailingCapabilities lists every capability that prevents overall success,
// in result order followed by required-list order for absent capabilities.
func (r Result) FailingCapabilities() []Capability {
	out := make([]Capability, 0)
	for _, result := range r.Results {
		if resultPreventsSuccess(result, r.Required) {
			appendCapabilityUnique(&out, result.Capability)
		}
	}
	for _, capability := range r.Required {
		if !resultCapabilityPresent(r.Results, capability) {
			appendCapabilityUnique(&out, capability)
		}
	}
	return out
}

func resultPreventsSuccess(result CapabilityResult, required []Capability) bool {
	if result.Status == StatusFailed {
		return true
	}
	return result.Status != StatusPassed && containsCapability(required, result.Capability)
}

func appendCapabilityUnique(out *[]Capability, capability Capability) {
	for _, existing := range *out {
		if existing == capability {
			return
		}
	}
	*out = append(*out, capability)
}

func resultCapabilityPresent(results []CapabilityResult, capability Capability) bool {
	for _, result := range results {
		if result.Capability == capability {
			return true
		}
	}
	return false
}

func containsCapability(capabilities []Capability, want Capability) bool {
	for _, capability := range capabilities {
		if capability == want {
			return true
		}
	}
	return false
}

// FormatReport renders the deterministic run report. It names every failed,
// skipped or missing capability and withholds overall success when the run is
// not a success, including when the capability set is empty.
func FormatReport(r Result) string {
	var b strings.Builder
	b.WriteString("civiclevy registry journey report\n")
	if len(r.Results) == 0 {
		b.WriteString("capabilities: none\n")
	}
	for _, result := range r.Results {
		fmt.Fprintf(&b, "%s %s: %s", result.Capability, result.Name, result.Status)
		if result.Err != nil {
			fmt.Fprintf(&b, ": %v", result.Err)
		}
		b.WriteByte('\n')
	}
	if r.Success() {
		b.WriteString("overall: success\n")
		return b.String()
	}
	b.WriteString("overall: FAILURE (success withheld)")
	if len(r.Required) == 0 && len(r.Results) == 0 {
		b.WriteString("; no capabilities were executed")
	}
	if failing := r.FailingCapabilities(); len(failing) > 0 {
		names := make([]string, len(failing))
		for i, capability := range failing {
			names[i] = string(capability)
		}
		b.WriteString("; failed capabilities: " + strings.Join(names, ", "))
	}
	b.WriteByte('\n')
	return b.String()
}

// Runner executes an explicit journey list against required capabilities.
type Runner struct {
	Required []Capability
	Journeys []Journey
}

// NewRunner constructs a Runner with copied capability and journey lists.
func NewRunner(required []Capability, journeys []Journey) *Runner {
	return &Runner{
		Required: append([]Capability(nil), required...),
		Journeys: append([]Journey(nil), journeys...),
	}
}

// DefaultRunner builds a Runner over the required R1 through R14 list and the
// supplied journeys.
func DefaultRunner(journeys []Journey) *Runner {
	return NewRunner(RequiredCapabilities(), journeys)
}

// Run executes journeys in their explicit slice order, converts a panic or a
// skipped marker into a recorded outcome and appends not_executed results for
// required capabilities that have no registered journey.
func (r *Runner) Run(ctx context.Context) Result {
	result := Result{Required: append([]Capability(nil), r.Required...)}
	for _, journey := range r.Journeys {
		result.Results = append(result.Results, runJourney(ctx, journey))
	}
	for _, capability := range r.Required {
		found := false
		for _, recorded := range result.Results {
			if recorded.Capability == capability {
				found = true
				break
			}
		}
		if !found {
			result.Results = append(result.Results, CapabilityResult{
				Capability: capability,
				Name:       "required capability",
				Status:     StatusNotExecuted,
				Err:        fmt.Errorf("required capability %s was not executed", capability),
			})
		}
	}
	return result
}

func runJourney(ctx context.Context, journey Journey) (result CapabilityResult) {
	result = CapabilityResult{Capability: journey.Capability, Name: journey.Name}
	if journey.Run == nil {
		result.Status = StatusFailed
		result.Err = fmt.Errorf("journey %s has no run function", journey.Capability)
		return result
	}
	defer func() {
		if recovered := recover(); recovered != nil {
			result.Status = StatusFailed
			result.Err = fmt.Errorf("journey %s panicked: %v", journey.Capability, recovered)
		}
	}()
	err := journey.Run(ctx)
	switch {
	case err == nil:
		result.Status = StatusPassed
	case errors.Is(err, ErrSkipped):
		result.Status = StatusSkipped
		result.Err = err
	default:
		result.Status = StatusFailed
		result.Err = err
	}
	return result
}
