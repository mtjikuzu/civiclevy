package registration

import (
	"bytes"
	"crypto/rand"
	_ "embed"
	"html/template"
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

func (h handler) riskReviewRoutes(mux *httproute.Mux) {
	mux.Handle("/api/v1/registrations/{id}/risk-assessments", h.handleRiskReview, httproute.GET(httproute.Access{
		Roles: []string{accessRoleSupervisor}, Ownership: accessOwnershipStaffSameOffice, Office: accessOfficeApplication, RequiresPrincipal: true,
		Description: "Supervisors may review scores within their current office, district and segment assignment.",
	}))
}

//go:embed risk_review.html
var riskReviewHTML string

var riskPage = template.Must(template.New("review").Funcs(template.FuncMap{"fact": riskFactLabel}).Parse(riskReviewHTML))

func riskFactLabel(factor string) string {
	switch factor {
	case "shared_bank_reference":
		return "Shared bank reference"
	case "shared_physical_address":
		return "Shared physical address"
	case "repeat_debtor_director":
		return "Liquidated debtors linked to one director"
	case "disqualified_director":
		return "Disqualified director"
	case "high_risk_owner":
		return "High-risk beneficial owner"
	case "young_owner":
		return "Youngest controlling owner (years)"
	case "rapid_vat_entry":
		return "VAT entry in a refund sector (days since incorporation)"
	case "new_importer_expected_refund":
		return "New importer expecting a refund"
	case "possible_shell_company":
		return "Possible shell company"
	default:
		return factor
	}
}

func (h handler) handleRiskReview(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	actor, ok := principalFrom(w, r)
	if !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	rows, err := h.svc.reviewRisk(r.Context(), actor, r.PathValue("id"), api.RequestID(r.Context()))
	if err != nil {
		writeError(w, r, err)
		return
	}
	if r.URL.Query().Get("format") != "html" {
		writeJSON(w, rows)
		return
	}
	var page bytes.Buffer
	nonce := rand.Text()
	if err := riskPage.Execute(&page, struct {
		Nonce   string
		Reviews []riskReview
	}{nonce, rows}); err != nil {
		writeError(w, r, err)
		return
	}
	w.Header().Set(headerContentType, "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'nonce-"+nonce+"'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
	_, _ = page.WriteTo(w)
}
