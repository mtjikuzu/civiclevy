// Command civiclevy-rehearse measures Payments scale and latency targets
// against a seeded, disposable database copy. It is an operator rehearsal
// tool and is not part of CI.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
)

const (
	commandName = "civiclevy-rehearse"

	flagDatabaseURL      = "database-url"
	flagSchema           = "schema"
	flagProvider         = "provider"
	flagLookupSamples    = "lookup-samples"
	flagCallbackSamples  = "callback-samples"
	flagRiskSamples      = "risk-samples"
	flagStatementLines   = "statement-lines"
	flagPayoutCount      = "payout-instructions"
	defaultLookupSamples = 200
	defaultCallbackCount = 200
	defaultRiskSamples   = 1000
	defaultStatements    = 100000
	defaultPayoutCount   = 25000
)

// Rehearsal targets. They are recorded in docs/payments.md beside the last
// measured result.
const (
	targetReferenceLookup = 200 * time.Millisecond
	targetCallbackAck     = 500 * time.Millisecond
	targetRiskScore       = 50 * time.Millisecond
	targetStatement       = 5 * time.Minute
	targetPayoutBuild     = 60 * time.Second
)

type config struct {
	DatabaseURL        string
	SchemaPath         string
	Provider           string
	CallbackSecrets    string
	LookupSamples      int
	CallbackSamples    int
	RiskSamples        int
	StatementLines     int
	PayoutInstructions int
}

type dependencies struct {
	validateSchema schemaValidator
	clock          clock.Clock
}

type measurement struct {
	Name     string
	Measured string
	Target   string
	Passed   bool
}

func main() {
	os.Exit(start(context.Background(), os.Args[1:], os.Stdout, os.Stderr, os.Getenv, dependencies{}))
}

func start(ctx context.Context, args []string, stdout, stderr io.Writer,
	getenv func(string) string, deps dependencies,
) int {
	cfg, err := parseConfig(args, getenv)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, commandName+":", err)
		return 1
	}
	measures, err := runRehearsal(ctx, cfg, deps)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, commandName+":", err)
		return 1
	}
	renderMeasures(stdout, measures)
	if !allPassed(measures) {
		_, _ = fmt.Fprintln(stderr, commandName+": one or more rehearsal targets were missed")
		return 1
	}
	return 0
}

func parseConfig(args []string, getenv func(string) string) (config, error) {
	flags := flag.NewFlagSet(commandName, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var cfg config
	flags.StringVar(&cfg.DatabaseURL, flagDatabaseURL, envValue(getenv, "DATABASE_URL"),
		"PostgreSQL URL for an isolated, migrated and seeded copy")
	flags.StringVar(&cfg.SchemaPath, flagSchema, "", "path to the operator's ISO 20022 schema file")
	flags.StringVar(&cfg.Provider, flagProvider, "", "payment provider code for callbacks")
	flags.IntVar(&cfg.LookupSamples, flagLookupSamples, defaultLookupSamples, "reference lookup samples")
	flags.IntVar(&cfg.CallbackSamples, flagCallbackSamples, defaultCallbackCount, "callback acknowledgement samples")
	flags.IntVar(&cfg.RiskSamples, flagRiskSamples, defaultRiskSamples, "risk scoring samples")
	flags.IntVar(&cfg.StatementLines, flagStatementLines, defaultStatements, "statement lines to load and match")
	flags.IntVar(&cfg.PayoutInstructions, flagPayoutCount, defaultPayoutCount, "payout instructions to build")
	if err := flags.Parse(args); err != nil {
		return config{}, err
	}
	cfg.CallbackSecrets = envValue(getenv, providerCallbackKeysEnv)
	if flags.NArg() != 0 {
		return config{}, errors.New("unexpected positional arguments")
	}
	if err := cfg.validate(); err != nil {
		return config{}, err
	}
	return cfg, nil
}

func envValue(getenv func(string) string, key string) string {
	if getenv == nil {
		return ""
	}
	return getenv(key)
}

func (c config) validate() error {
	switch {
	case c.DatabaseURL == "":
		return errors.New("a database URL is required through -" + flagDatabaseURL + " or DATABASE_URL")
	case c.SchemaPath == "":
		return errors.New("an ISO 20022 schema file is required through -" + flagSchema)
	case c.LookupSamples < 1 || c.CallbackSamples < 1 || c.RiskSamples < 1:
		return errors.New("sample counts must be positive")
	case c.StatementLines < 1 || c.PayoutInstructions < 1:
		return errors.New("statement and payout counts must be positive")
	}
	return nil
}

func renderMeasures(w io.Writer, measures []measurement) {
	for _, item := range measures {
		status := "FAIL"
		if item.Passed {
			status = "PASS"
		}
		_, _ = fmt.Fprintf(w, "%-24s %-42s target %-24s %s\n",
			item.Name, item.Measured, item.Target, status)
	}
}

func allPassed(measures []measurement) bool {
	for _, item := range measures {
		if !item.Passed {
			return false
		}
	}
	return len(measures) > 0
}
