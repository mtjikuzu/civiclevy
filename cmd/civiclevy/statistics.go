package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/statistics"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// Read the existing schema without starting schedulers or applying migrations.
func exportStatistics(ctx context.Context, getenv func(string) string, out io.Writer) error {
	url := envOr(getenv, "DATABASE_URL", "")
	if url == "" {
		return errors.New("DATABASE_URL is required")
	}
	c := clock.RealClock{}
	pack, err := countrypack.Default(c)
	if err != nil {
		return err
	}
	st, err := store.New(ctx, url)
	if err != nil {
		return err
	}
	defer st.Close()
	report, err := statistics.NewService(st, pack, c).Export(ctx)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(report)
}
