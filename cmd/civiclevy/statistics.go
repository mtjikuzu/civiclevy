package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/protected"
	"github.com/mtjikuzu/civiclevy/internal/quality"
	"github.com/mtjikuzu/civiclevy/internal/statistics"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// Read the existing schema without starting schedulers or applying migrations.
func exportRegister(ctx context.Context, getenv func(string) string, out io.Writer, command string) error {
	url := envOr(getenv, "DATABASE_URL", "")
	if url == "" {
		return errors.New("DATABASE_URL is required")
	}
	c := clock.RealClock{}
	pack, err := countrypack.Default(c)
	if err != nil {
		return err
	}
	st, err := store.New(ctx, url, store.WithProfileKey(protected.ProfileKey([]byte(getenv("CIVICLEVY_PROTECTED_KEY")))))
	if err != nil {
		return err
	}
	defer st.Close()
	var report any
	if command == "register-quality" {
		report, err = quality.NewService(st, pack, audit.NewWriter(c)).Export(ctx)
	} else {
		report, err = statistics.NewService(st, pack, c).Export(ctx)
	}
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(report)
}
