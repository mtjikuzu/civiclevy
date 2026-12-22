package server

import (
	"crypto/rand"
	_ "embed"
	"html/template"
	"net/http"
)

//go:embed lookup.html
var lookupHTML string

// LookupPage serves an anonymous form. Only the public validity API sees the number.
func LookupPage() Option {
	page := template.Must(template.New("lookup").Parse(lookupHTML))
	return WithPublicRoute("GET /lookup", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		nonce := rand.Text()
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'; connect-src 'self'; script-src 'nonce-"+nonce+"'; style-src 'nonce-"+nonce+"'")
		_ = page.Execute(w, nonce)
	}))
}
