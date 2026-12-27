package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/wiring"
)

// Use the deployed schema and chart without starting delivery or schedulers.
func importAccounting(ctx context.Context, getenv func(string) string, out io.Writer) error {
	url := getenv("DATABASE_URL")
	if url == "" {
		return errors.New("DATABASE_URL is required")
	}
	stores, err := openConfiguredStores(ctx, url, getenv)
	if err != nil {
		return err
	}
	defer stores.Close()
	c := clock.RealClock{}
	pack, err := countrypack.Default(c)
	if err != nil {
		return err
	}
	run, err := wiring.RunAccountingImport(ctx, stores, pack, c)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(run)
}
