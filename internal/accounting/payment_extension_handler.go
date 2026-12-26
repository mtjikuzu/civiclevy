package accounting

import (
	"net/http"
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

// PaymentExtensionsPath accepts a request for one assessed liability.
const PaymentExtensionsPath = "/api/v1/liabilities/{liability}/payment-extensions"

func (s *Requests) extensionPolicy() httproute.Access {
	return httproute.Access{
		Roles:     append([]string{string(auth.RoleApplicant)}, s.pack.Permissions[makeRequest]...),
		Ownership: "owner_or_agent", Office: staffScope, RequiresPrincipal: true,
		Description: "The taxpayer, an agent with a current request_extension mandate for this tax type, or an accounting officer in the account office may request more time to pay.",
	}
}

func (s *Requests) extensionHTTP(w http.ResponseWriter, r *http.Request) {
	var body struct {
		extensionForm
		Reference string `json:"request_reference"`
		Revision  int    `json:"revision"`
	}
	if err := api.DecodeJSON(r, &body); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	if body.Revision < 0 || (body.Reference == "") != (body.Revision == 0) {
		invalidRequestNumber(w, r, "/revision")
		return
	}
	actor, _ := auth.PrincipalFrom(r.Context())
	c := routeChange(r, actor, extensionKind)
	c.reference, c.revision = body.Reference, body.Revision
	body.Reason = strings.TrimSpace(body.Reason)
	result, err := s.requestExtension(r.Context(), c, body.extensionForm)
	writeRequestResult(w, r, result, err)
}
