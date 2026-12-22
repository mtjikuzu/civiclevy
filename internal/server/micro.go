package server

import (
	"bytes"
	"crypto/rand"
	_ "embed"
	"encoding/json"
	"html/template"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

const (
	contentTypeHeader = "Content-Type"
	ussdPath          = "/register/ussd"
	draftPath         = "/api/v1/parties/drafts"
	declaration       = "Resident informal trader with a local identity card and physical address, no imports, exports or expected refund."
	employeeCount     = "employee_count"
	addressKey        = "addresses"
	home              = "HOME"
)

//go:embed micro.html
var microHTML string

var microPage = template.Must(template.New("micro").Parse(microHTML))
var draftID = regexp.MustCompile(`^draft-[a-z2-7]+$`)

type microAdapter struct {
	backend http.Handler
	fields  []microField
}

type microField struct {
	group, key  string
	Label, Type string
	Choices     []countrypack.Choice
}

func microFields(pack *countrypack.Pack) []microField {
	fields := []microField{
		{key: "given_names", Label: "Given names"},
		{key: "family_name", Label: "Family name"},
		{key: "birth_date", Label: "Birth date (YYYY-MM-DD)", Type: "date"},
		{group: "identity", key: "document_number", Label: "Identity card number"},
		{group: "evidence", key: "reference", Label: "Evidence reference"},
		{group: addressKey, key: "first_line", Label: "Street address"},
		{group: addressKey, key: "locality", Label: "Town or locality"},
	}
	format := pack.AddressFormats[home]
	for _, j := range pack.Jurisdictions {
		if j.Code == home && format.RequireRegion && len(j.Subdivisions) > 0 {
			region := microField{group: addressKey, key: "region", Label: "Region"}
			for _, sub := range j.Subdivisions {
				region.Choices = append(region.Choices, countrypack.Choice{Code: sub.Code, Label: sub.Name})
			}
			fields = append(fields, region)
		}
	}
	if format.Postcode.Length > 0 {
		fields = append(fields, microField{group: addressKey, key: "postal_code", Label: "Postal code"})
	}
	if pack.Contact.Required != countrypack.ContactEmail {
		fields = append(fields, microField{group: "contact", key: "phone", Label: "Phone with country code", Type: "tel"})
	}
	if pack.Contact.Required == countrypack.ContactBoth || pack.Contact.Required == countrypack.ContactEmail {
		fields = append(fields, microField{group: "contact", key: "email", Label: "Email address", Type: "email"})
	}
	return append(fields, microField{key: "primary_sector", Label: "Business sector", Choices: pack.Public().Sectors},
		microField{key: "annual_turnover", Label: "Annual turnover"}, microField{key: employeeCount, Label: "Number of employees", Type: "number"})
}

type microDraft struct {
	Reference, Kind, Purpose, State, Source string
	Revision                                int
	Profile                                 map[string]any
}

func newMicroDraft() map[string]any {
	return map[string]any{"kind": "individual", "purpose": "full", "profile": map[string]any{
		"economic_activity": true, "informal_activity": true, "import_intent": false, "export_intent": false, "expected_refund": "0",
		"residence_status": "resident", "residence_country": home,
		"identity": map[string]string{"document_kind": "card", "issuing_country": home},
		addressKey: []map[string]string{{"use": "physical", "country": home}},
	}}
}

// Only server-defined fields can be changed. Keep every other saved answer.
func (f microField) target(p map[string]any) map[string]any {
	switch f.group {
	case "":
		return p
	case addressKey:
		addresses, _ := p[addressKey].([]any)
		if len(addresses) != 1 {
			return nil
		}
		address, _ := addresses[0].(map[string]any)
		return address
	default:
		if p[f.group] == nil {
			p[f.group] = map[string]any{}
		}
		group, _ := p[f.group].(map[string]any)
		return group
	}
}

type microScreen struct {
	Token, Key, Reference, Error, Nonce string
	Revision, Step, Total               int
	Field                               microField
	Submitted                           bool
}

func (m microAdapter) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if err := r.ParseForm(); err != nil {
		api.WriteProblem(w, r, api.Problem{Status: http.StatusBadRequest})
		return
	}
	screen := microScreen{Token: strings.TrimSpace(r.PostForm.Get("token")), Key: rand.Text(), Total: len(m.fields), Nonce: rand.Text()}
	if r.Method == http.MethodPost {
		m.advance(r, &screen)
	}
	if r.URL.Path == ussdPath {
		w.Header().Set(contentTypeHeader, "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, screen.prompt())
		return
	}
	w.Header().Set(contentTypeHeader, "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'; style-src 'nonce-"+screen.Nonce+"'")
	_ = microPage.Execute(w, screen)
}

func (s microScreen) Declaration() string { return declaration }

func (s microScreen) prompt() string {
	if s.Submitted {
		return "END Submitted " + s.Reference
	}
	if s.Reference == "" {
		return "CON Micro trader\n" + declaration + "\nSession " + s.Key + "\n" + s.Error
	}
	text := "CON " + s.Reference + " " + strconv.Itoa(s.Revision) + "\n"
	if s.Error != "" {
		text += s.Error + "\n"
	}
	if s.Field.key == "" {
		return text + "Enter 1 to submit"
	}
	text += s.Field.Label
	for _, choice := range s.Field.Choices {
		text += "\n" + choice.Code + " " + choice.Label
	}
	return text
}

func (m microAdapter) open(r *http.Request, s *microScreen, d *microDraft) bool {
	ref := strings.TrimSpace(r.PostForm.Get("reference"))
	if ref != "" {
		if !draftID.MatchString(ref) {
			s.Error = "Enter a valid draft reference."
			return false
		}
		return m.call(r, s, http.MethodGet, draftPath+"/"+ref, "", nil, d)
	}
	key := r.PostForm.Get("key")
	if key == "" || r.PostForm.Has("revision") || r.PostForm.Has("action") {
		s.Error = "Resume with your draft reference."
		return false
	}
	return m.call(r, s, http.MethodPost, draftPath, "micro-create-"+key, newMicroDraft(), d)
}

func (m microAdapter) advance(r *http.Request, s *microScreen) {
	var d microDraft
	if !m.open(r, s, &d) {
		return
	}
	if d.Source != "self_service" || d.Kind != "individual" || d.Purpose != "full" || d.Profile["informal_activity"] != true {
		s.Error = "Use an individual micro trader reference."
		return
	}
	if r.PostForm.Get("action") == "submit" {
		m.submit(r, s, d)
		return
	}
	if d.State != "draft" {
		s.Error = "This draft is no longer open."
		return
	}
	m.next(s, d)
	if r.PostForm.Has("revision") {
		m.save(r, s, d)
	}
}

func (m microAdapter) next(s *microScreen, d microDraft) {
	s.Reference, s.Revision = d.Reference, d.Revision
	s.Field = microField{}
	for i, f := range m.fields {
		if f.target(d.Profile)[f.key] == nil {
			s.Field, s.Step = f, i+1
			return
		}
	}
}

func (m microAdapter) save(r *http.Request, s *microScreen, d microDraft) {
	if r.PostForm.Get("revision") != strconv.Itoa(d.Revision) {
		s.Error = "Draft changed. Check the current question."
		return
	}
	target := s.Field.target(d.Profile)
	answer := strings.TrimSpace(r.PostForm.Get("answer"))
	if target == nil || answer == "" || s.Field.key == "" {
		s.Error = "Check your answer."
		return
	}
	target[s.Field.key] = answer
	if s.Field.key == employeeCount {
		n, err := strconv.Atoi(answer)
		if err != nil {
			s.Error = "Enter a whole number."
			return
		}
		target[s.Field.key] = n
	}
	body := map[string]any{"revision": d.Revision, "profile": d.Profile}
	var saved microDraft
	if m.call(r, s, http.MethodPut, draftPath+"/"+d.Reference, "", body, &saved) {
		m.next(s, saved)
	}
}

func (m microAdapter) submit(r *http.Request, s *microScreen, d microDraft) {
	m.next(s, d)
	revision, err := strconv.Atoi(r.PostForm.Get("revision"))
	if err != nil || s.Field.key != "" || r.PostForm.Get("answer") != "1" {
		s.Error = "Confirm your answers before submitting."
		return
	}
	key := "micro-submit-" + d.Reference + "-" + strconv.Itoa(revision)
	var result microDraft
	if m.call(r, s, http.MethodPost, "/api/v1/registrations/"+d.Reference+"/submit", key, map[string]int{"revision": revision}, &result) {
		s.Reference = result.Reference
		s.Submitted = true
	}
}

// Dispatch only to the local authenticated API. No host, cookies or caller
// headers are forwarded. Both channels receive the same safe field errors.
func (m microAdapter) call(r *http.Request, s *microScreen, method, path, key string, body any, out *microDraft) bool {
	data, _ := json.Marshal(body)
	req := httptest.NewRequestWithContext(r.Context(), method, path, bytes.NewReader(data))
	req.Header.Set(auth.SyntheticPrincipalHeader, s.Token)
	req.Header.Set(requestIDHeader, api.RequestID(r.Context()))
	req.Header.Set(contentTypeHeader, "application/json")
	req.Header.Set("Idempotency-Key", key)
	rec := httptest.NewRecorder()
	m.backend.ServeHTTP(rec, req)
	if rec.Code >= 200 && rec.Code < 300 && json.Unmarshal(rec.Body.Bytes(), out) == nil {
		return true
	}
	var problem api.Problem
	_ = json.Unmarshal(rec.Body.Bytes(), &problem)
	s.Error = problem.Detail
	if len(problem.Errors) > 0 {
		s.Error = problem.Errors[0].Detail
	}
	if s.Error == "" {
		s.Error = "Could not continue. Try again."
	}
	return false
}
