// Package demo drives a running CivicLevy service through one guided
// walkthrough over its real HTTP API: a fictional taxpayer registers, takes on
// VAT, files a return, pays it and closes. Everything it reads and writes is
// synthetic, and it needs a service started with synthetic principals, the
// simulated Payments sender and a demonstration clock.
//
// Nothing here is a second implementation of the service. Each step is one or
// two ordinary API calls, and the walkthrough checks the answers it prints.
package demo

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

// Default pacing for waits on background work between modules.
const (
	defaultTimeout = 30 * time.Second
	defaultPoll    = 100 * time.Millisecond
	clientTimeout  = 30 * time.Second
)

// The synthetic principals the walkthrough acts as. They are the fictional
// fixtures of the demo resolver, not credentials.
const (
	asApplicant  = "applicant-1"
	asChecker    = "checker-a"
	asMaker      = "maker-a"
	asAccounting = "accounting-a"
	asService    = "service"
)

// The two demonstration dates. The service starts on the first; the walkthrough
// moves the demo clock to the second once the VAT period has closed.
var (
	registrationInstant = time.Date(2026, time.December, 15, 12, 0, 0, 0, time.UTC)
	filingInstant       = time.Date(2027, time.January, 5, 9, 0, 0, 0, time.UTC)
)

// Options configures one walkthrough.
type Options struct {
	// BaseURL is the service address, such as http://127.0.0.1:8080.
	BaseURL string
	// SetClock moves the service's demonstration clock to an instant. The
	// service reads that clock from a file, so only something next to it can
	// move time; the HTTP API has no way to.
	SetClock func(ctx context.Context, instant time.Time) error
	// Out receives the narration. Nil discards it.
	Out io.Writer
	// Client overrides the HTTP client, which otherwise has a 30 second timeout.
	Client *http.Client
	// Timeout bounds each wait for background work. Zero means 30 seconds.
	Timeout time.Duration
	// Poll is the interval between checks in a wait. Zero means 100 ms.
	Poll time.Duration
}

// walk carries the walkthrough's connection and what earlier steps learned.
type walk struct {
	baseURL  string
	setClock func(context.Context, time.Time) error
	client   *http.Client
	out      io.Writer
	timeout  time.Duration
	poll     time.Duration

	step int

	currency   string
	tin        string
	taxpayer   string
	vat        string
	obligation string
	dueDate    string
}

// stepCount is the number of numbered steps Run narrates.
const stepCount = 9

// Run walks the whole journey and returns the first step that fails, with the
// request that failed. It prints one plain-language block per step.
func Run(ctx context.Context, opts Options) error {
	if opts.BaseURL == "" || opts.SetClock == nil {
		return errors.New("demo walkthrough needs a service address and a way to set the demonstration clock")
	}
	w := &walk{
		baseURL: opts.BaseURL, setClock: opts.SetClock, client: opts.Client, out: opts.Out,
		timeout: opts.Timeout, poll: opts.Poll,
	}
	if w.client == nil {
		w.client = &http.Client{
			Timeout:       clientTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}
	if w.out == nil {
		w.out = io.Discard
	}
	if w.timeout <= 0 {
		w.timeout = defaultTimeout
	}
	if w.poll <= 0 {
		w.poll = defaultPoll
	}

	w.say("CivicLevy demo walkthrough")
	w.say("Republic of Example: a fictional country. Every person, number and amount below is synthetic.")
	w.say("LOCAL EVALUATION ONLY. This setup signs anyone in as a fictional officer. Never use it with real data.")

	steps := []struct {
		title string
		run   func(context.Context) error
	}{
		{"Check the service is ready", w.checkReady},
		{"Register a taxpayer and approve the registration", w.registerTaxpayer},
		{"Activate VAT", w.activateVAT},
		{"Let the VAT period close", w.openObligation},
		{"File the VAT return", w.fileReturn},
		{"Read the ledger balance", w.readBalanceBeforePayment},
		{"Record a payment", w.recordPayment},
		{"Close the registration", w.closeRegistration},
		{"Check the public record", w.checkPublicRecord},
	}
	for _, s := range steps {
		w.step++
		w.say("")
		w.say("Step %d of %d: %s", w.step, stepCount, s.title)
		if err := s.run(ctx); err != nil {
			return fmt.Errorf("step %d (%s): %w", w.step, s.title, err)
		}
	}
	w.say("")
	w.say("Walkthrough complete: every step succeeded.")
	return nil
}

// say writes one line of narration.
func (w *walk) say(format string, args ...any) {
	_, _ = fmt.Fprintf(w.out, format+"\n", args...)
}

// fact writes one detail line under the current step. An empty label continues
// the line above it.
func (w *walk) fact(label, format string, args ...any) {
	if label != "" {
		label += ":"
	}
	_, _ = fmt.Fprintf(w.out, "  %-22s %s\n", label, fmt.Sprintf(format, args...))
}

// expect fails the step when a value the walkthrough relies on is not what the
// service should have answered.
func expect(what, got, want string) error {
	if got != want {
		return fmt.Errorf("%s is %q, want %q", what, got, want)
	}
	return nil
}
