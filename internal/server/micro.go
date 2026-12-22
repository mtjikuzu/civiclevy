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
	"github.com/mtjikuzu/civiclevy/internal/micro"
)

const (
	contentTypeHeader = "Content-Type"
	ussdPath          = "/register/ussd"
	draftPath         = "/api/v1/parties/drafts"
)

//go:embed micro.html
var microHTML string

var microPage = template.Must(template.New("micro").Parse(microHTML))
var draftID = regexp.MustCompile(`^draft-[a-z2-7]+$`)

type microAdapter struct {
	backend http.Handler
	fields  []micro.Field
}

type microDraft struct {
	Reference, Kind, Purpose, State, Source string
	Revision                                int
	Profile                                 map[string]any
}

type microScreen struct {
	Token, Key, Reference, Error, Nonce string
	Revision, Step, Total               int
	Field                               micro.Field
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

func (s microScreen) Declaration() string { return micro.Declaration }

func (s microScreen) prompt() string {
	if s.Submitted {
		return "END Submitted " + s.Reference
	}
	if s.Reference == "" {
		return "CON Micro trader\n" + micro.Declaration + "\nSession " + s.Key + "\n" + s.Error
	}
	text := "CON " + s.Reference + " " + strconv.Itoa(s.Revision) + "\n"
	if s.Error != "" {
		text += s.Error + "\n"
	}
	if s.Field.Key == "" {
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
	return m.call(r, s, http.MethodPost, draftPath, "micro-create-"+key, micro.NewDraft(), d)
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
	s.Field = micro.Field{}
	for i, f := range m.fields {
		if f.Target(d.Profile)[f.Key] == nil {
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
	target := s.Field.Target(d.Profile)
	answer := strings.TrimSpace(r.PostForm.Get("answer"))
	if target == nil || answer == "" || s.Field.Key == "" {
		s.Error = "Check your answer."
		return
	}
	target[s.Field.Key] = answer
	if s.Field.Key == micro.EmployeeCount {
		n, err := strconv.Atoi(answer)
		if err != nil {
			s.Error = "Enter a whole number."
			return
		}
		target[s.Field.Key] = n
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
	if err != nil || s.Field.Key != "" || r.PostForm.Get("answer") != "1" {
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
