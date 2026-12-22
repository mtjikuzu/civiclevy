package credential

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func publicRead(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			api.WriteProblem(w, r, api.Problem{Status: http.StatusMethodNotAllowed})
			return
		}
		next.ServeHTTP(w, r)
	})
}

// StatusHandler serves only the shared revocation list, never individual records.
func (s *Signer) StatusHandler(db store.DBTX, c clock.Clock) http.Handler {
	return publicRead(func(w http.ResponseWriter, r *http.Request) {
		compact, err := s.StatusList(r.Context(), db, c.Now())
		if err != nil {
			api.WriteProblem(w, r, api.Problem{Status: http.StatusServiceUnavailable})
			return
		}
		w.Header().Set("Content-Type", "application/vc+jwt")
		_, _ = w.Write([]byte(compact))
	})
}

// VerificationHandler returns signature validity, currency and any lapse.
func (s *Signer) VerificationHandler(db store.DBTX, c clock.Clock) http.Handler {
	return publicRead(func(w http.ResponseWriter, r *http.Request) {
		result, err := s.verifySerial(r.Context(), db, r.PathValue("serial"), c.Now())
		if errors.Is(err, pgx.ErrNoRows) {
			api.WriteProblem(w, r, api.Problem{Status: http.StatusNotFound})
			return
		}
		if err != nil {
			api.WriteProblem(w, r, api.Problem{Status: http.StatusServiceUnavailable})
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodHead {
			_ = json.NewEncoder(w).Encode(result)
		}
	})
}
