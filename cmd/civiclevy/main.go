// Command civiclevy runs the CivicLevy HTTP service.
package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/server"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func main() {
	addr := envOr("CIVICLEVY_ADDR", ":8080")

	var ready server.ReadinessChecker = server.ReadinessFunc(func(context.Context) error {
		return errors.New("DATABASE_URL is not set")
	})

	if dbURL := os.Getenv("DATABASE_URL"); dbURL != "" {
		st, err := store.New(context.Background(), dbURL)
		if err != nil {
			log.Fatalf("configure database: %v", err)
		}
		defer st.Close()

		if err := st.Init(context.Background()); err != nil {
			log.Printf("database initialisation failed; readiness will stay unavailable: %v", err)
		}
		ready = st
	}

	handler := server.New(clock.RealClock{}, ready, log.Default())
	log.Printf("civiclevy listening on %s", addr)
	if err := http.ListenAndServe(addr, handler); err != nil {
		log.Fatalf("serve: %v", err)
	}
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
