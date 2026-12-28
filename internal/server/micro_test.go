package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/micro"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

const (
	testReference = "draft-abc"
	microPath     = "/register/micro"
)

func serveMicro(t *testing.T, m microAdapter, path string, form url.Values, want string) {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	m.ServeHTTP(rec, req)
	if rec.Header().Get("Cache-Control") != "no-store" || !strings.Contains(rec.Body.String(), want) {
		t.Fatalf("want %q in %s", want, rec.Body)
	}
}

func TestMicroScreensUseDraftRevisionAndIdempotentConfirmation(t *testing.T) {
	t.Parallel()
	c := clock.NewFixedClock(time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC))
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	pack.Contact.Required = countrypack.ContactBoth
	draft := microDraft{Reference: testReference, Kind: "individual", Purpose: "full", Source: "self_service", State: "draft", Revision: 1}
	backend := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(auth.SyntheticPrincipalHeader) != "test" {
			t.Fatal("missing principal")
		}
		switch r.Method + " " + r.URL.Path {
		case "POST " + draftPath:
			if r.Header.Get("Idempotency-Key") != "micro-create-example" {
				t.Fatal("missing session key")
			}
			if err := json.NewDecoder(r.Body).Decode(&draft); err != nil {
				t.Fatal(err)
			}
		case "GET " + draftPath + "/" + testReference:
		case "PUT " + draftPath + "/" + testReference:
			if err := json.NewDecoder(r.Body).Decode(&draft); err != nil {
				t.Fatal(err)
			}
			draft.Revision++
		case "POST /api/v1/registrations/" + testReference + "/submit":
			if r.Header.Get("Idempotency-Key") != "micro-submit-draft-abc-2" {
				t.Fatal("wrong submission key")
			}
		default:
			t.Fatal(r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode(draft)
	})
	m := microAdapter{backend: backend, fields: micro.Fields(pack)}
	form := url.Values{"token": {"test"}, "key": {"example"}}
	serveMicro(t, m, microPath, form, "Given names")
	form.Set("reference", testReference)
	form.Set("revision", "1")
	serveMicro(t, m, ussdPath, form, "Check your answer")
	form.Set("answer", "Ada")
	serveMicro(t, m, microPath, form, "Family name")
	serveMicro(t, m, ussdPath, form, "Draft changed")
	for _, f := range m.fields {
		f.Target(draft.Profile)[f.Key] = "value"
	}
	delete(draft.Profile, "primary_sector")
	form.Del("revision")
	serveMicro(t, m, ussdPath, form, pack.Sectors[0].Label)
	draft.Profile["primary_sector"] = pack.Sectors[0].Code
	delete(draft.Profile, micro.EmployeeCount)
	form.Set("revision", "2")
	serveMicro(t, m, ussdPath, form, "Enter a whole number")
	draft.Profile[micro.EmployeeCount] = 0
	form.Del("revision")
	serveMicro(t, m, ussdPath, form, "Enter 1 to submit")
	form.Set("action", "submit")
	form.Set("revision", "2")
	serveMicro(t, m, ussdPath, form, "Confirm your answers")
	form.Set("answer", "1")
	serveMicro(t, m, ussdPath, form, "END Submitted "+testReference)
}

func TestMicroInvalidRequestsAndSafeErrors(t *testing.T) {
	t.Parallel()
	m := microAdapter{backend: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		api.WriteProblem(w, r, api.Problem{Status: http.StatusUnprocessableEntity, Errors: []api.FieldError{{Detail: "Check <name>"}}})
	})}
	form := url.Values{}
	serveMicro(t, m, ussdPath, form, "Resume with your draft reference")
	form.Set("reference", "../other")
	serveMicro(t, m, microPath, form, "Enter a valid draft reference")
	form.Set("reference", testReference)
	serveMicro(t, m, microPath, form, "Check &lt;name&gt;")
	form.Set("answer", strings.Repeat("a", 5000))
	serveMicro(t, m, microPath, form, "Bad Request")
}
