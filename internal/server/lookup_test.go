package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
)

func TestAnonymousLookupPage(t *testing.T) {
	t.Parallel()
	handler := New(clock.RealClock{}, nil, nil, auth.NewSyntheticResolver(nil), LookupPage())
	page := httptest.NewRecorder()
	handler.ServeHTTP(page, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/lookup", nil))
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "/api/v1/public/validity") {
		t.Fatal("missing public form")
	}
	if page.Header().Get("Cache-Control") != "no-store" || !strings.Contains(page.Header().Get("Content-Security-Policy"), "script-src 'nonce-") {
		t.Fatal("missing page protections")
	}
}
