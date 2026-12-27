package e2e

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/demo"
	"github.com/mtjikuzu/civiclevy/internal/simulated/payments"
)

// TestDemoWalkthroughRunsToTheEnd runs the guided walkthrough that `make demo`
// runs, unchanged, against the production build with the dispatcher running in
// the background. It is the CI proof that the demo still works: a taxpayer
// registers, takes on VAT, files, pays and closes through the HTTP API alone.
// The clock is the one thing the walkthrough cannot move over HTTP, so the
// harness's mutable clock stands in for the demo clock file.
func TestDemoWalkthroughRunsToTheEnd(t *testing.T) {
	t.Parallel()
	clk := newMutableClock(testInstant)
	env := map[string]string{payments.ModeEnv: payments.ModeSimulated}
	a := startAppWithClock(t, newTestDatabase(t, "demo-walkthrough").url, nil, deliveryBackground, env, clk)

	var out bytes.Buffer
	err := demo.Run(t.Context(), demo.Options{
		BaseURL:  a.baseURL,
		SetClock: func(_ context.Context, at time.Time) error { clk.Set(at); return nil },
		Out:      &out,
		Timeout:  30 * time.Second,
		Poll:     20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("demo walkthrough = %v\n%s", err, out.String())
	}
	for _, want := range []string{
		"Step 9 of 9",
		"Net tax due:           15000.00 example",
		"posted (the ledger has recorded the liability)",
		"0.00 example owed, 0.00 still to fall due",
		"is deregistered from 2027-01-05",
		"Walkthrough complete: every step succeeded.",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("walkthrough narration lacks %q:\n%s", want, out.String())
		}
	}
	if got := readJSONString(t, a.store, `SELECT status FROM taxpayer`); got != "deregistered" {
		t.Fatalf("taxpayer status after the walkthrough = %q, want deregistered", got)
	}
}
