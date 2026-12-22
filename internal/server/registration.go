package server

import (
	"crypto/rand"
	_ "embed"
	"html/template"
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/micro"
)

//go:embed registration.html
var registrationHTML string

// RegistrationPage serves a public form shell. All applicant data goes
// through the authenticated JSON routes, including on resume.
func RegistrationPage(pack *countrypack.Pack) Option {
	page := template.Must(template.New("registration").Parse(registrationHTML))
	roles := make(map[string][]string)
	for form, rule := range pack.OwnershipByForm {
		roles[form] = append(append([]string{}, rule.Roles...), rule.Officers...)
	}
	registration := WithPublicRoute("GET /register", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		nonce := rand.Text()
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'; connect-src 'self' blob:; script-src 'nonce-"+nonce+"'; style-src 'nonce-"+nonce+"'")
		_ = page.Execute(w, struct {
			Nonce   string
			Choices countrypack.PublicChoices
			Pack    *countrypack.Pack
			Roles   map[string][]string
		}{nonce, pack.Public(), pack, roles})
	}))
	return func(s *Server) {
		registration(s)
		micro := microAdapter{backend: s, fields: micro.Fields(pack)}
		for _, path := range []string{"/register/micro", ussdPath} {
			WithPublicRoute("GET "+path, micro)(s)
			WithPublicRoute("POST "+path, micro)(s)
		}
	}
}
