package credential

import (
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// StatusHandler serves only the shared revocation list, never individual records.
func (s *Signer) StatusHandler(db store.DBTX, c clock.Clock) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			api.WriteProblem(w, r, api.Problem{Status: http.StatusMethodNotAllowed})
			return
		}
		compact, err := s.StatusList(r.Context(), db, c.Now())
		if err != nil {
			api.WriteProblem(w, r, api.Problem{Status: http.StatusServiceUnavailable})
			return
		}
		w.Header().Set("Content-Type", "application/vc+jwt")
		_, _ = w.Write([]byte(compact))
	})
}
