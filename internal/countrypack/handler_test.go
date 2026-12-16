package countrypack

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestHandlerServesPublicChoices proves the read-only endpoint returns the
// active edition and enabled choices.
func TestHandlerServesPublicChoices(t *testing.T) {
	t.Parallel()

	pack, err := Load(validPackBytes(t), testClock())
	if err != nil {
		t.Fatalf("Load valid pack = %v, want nil", err)
	}
	h := NewHandler(pack)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/pack", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", ct)
	}

	var pc PublicChoices
	if err := json.Unmarshal(rec.Body.Bytes(), &pc); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if pc.Edition != "EXAMPLE-1" {
		t.Fatalf("edition = %q, want EXAMPLE-1", pc.Edition)
	}
	if len(pc.Sectors) == 0 || len(pc.LegalForms) == 0 || len(pc.TaxTypes) == 0 {
		t.Fatalf("public choices are incomplete: %+v", pc)
	}
}

// TestHandlerRejectsOtherMethods proves only GET and HEAD are read-only.
func TestHandlerRejectsOtherMethods(t *testing.T) {
	t.Parallel()

	pack, err := Load(validPackBytes(t), testClock())
	if err != nil {
		t.Fatalf("Load valid pack = %v, want nil", err)
	}
	h := NewHandler(pack)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/pack", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusMethodNotAllowed)
	}
	if allow := rec.Header().Get("Allow"); allow != "GET, HEAD" {
		t.Fatalf("Allow = %q, want GET, HEAD", allow)
	}
}

// TestHandlerHeadHasNoBody proves HEAD answers headers only.
func TestHandlerHeadHasNoBody(t *testing.T) {
	t.Parallel()

	pack, err := Load(validPackBytes(t), testClock())
	if err != nil {
		t.Fatalf("Load valid pack = %v, want nil", err)
	}
	h := NewHandler(pack)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodHead, "/api/v1/pack", http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("HEAD body = %q, want empty", rec.Body.String())
	}
}
