package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

func TestRegistrationPageUsesPublicChoicesAndProtectsDrafts(t *testing.T) {
	t.Parallel()
	c := clock.NewFixedClock(time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC))
	pack, err := countrypack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	pack.Subtypes[0].Label = "Example </script><script>unsafe"
	handler := New(c, nil, nil, auth.NewSyntheticResolver(nil), RegistrationPage(pack))
	page := httptest.NewRecorder()
	handler.ServeHTTP(page, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/register", nil))
	body := page.Body.String()
	if page.Code != http.StatusOK || page.Header().Get("Cache-Control") != "no-store" || !strings.Contains(page.Header().Get("Content-Security-Policy"), "script-src 'nonce-") {
		t.Fatalf("page headers %d %v", page.Code, page.Header())
	}
	for _, value := range []string{pack.Subtypes[0].Code, pack.Languages[0].Label, pack.Evidence.Types[0], "role=\"alert\"", "<main>"} {
		if !strings.Contains(body, value) {
			t.Errorf("missing %q", value)
		}
	}
	if strings.Contains(body, pack.Subtypes[0].Label) || strings.Contains(body, "sizeBounds") {
		t.Fatal("unsafe label or private rules in page")
	}
	drafts := httptest.NewRecorder()
	handler.ServeHTTP(drafts, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/parties/drafts/other", nil))
	if drafts.Code != http.StatusUnauthorized {
		t.Fatalf("draft status = %d", drafts.Code)
	}
}

func TestRegistrationPageUsesConfiguredDigitalVATDeadlineAndDomesticRequirements(t *testing.T) {
	t.Parallel()
	c := clock.NewFixedClock(time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC))
	pack, err := countrypack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	pack.Processing.DigitalVatDeadlineHours = 72
	pack.DigitalVATDomesticRequirements = []string{"address", "bank", "fiscal_representative"}
	page := httptest.NewRecorder()
	handler := New(c, nil, nil, auth.NewSyntheticResolver(nil), RegistrationPage(pack))
	handler.ServeHTTP(page, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/register", nil))
	body := page.Body.String()
	for _, text := range []string{"72 hours", `["address","bank","fiscal_representative"]`, "applicant evidence", "legal advice"} {
		if !strings.Contains(body, text) {
			t.Errorf("missing %q in rendered portal", text)
		}
	}
}
