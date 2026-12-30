package payments

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
)

// normalizeEvidenceSHA256 returns a trimmed lowercase SHA-256 digest when raw
// is a 64-digit hexadecimal string.
func normalizeEvidenceSHA256(raw string) (string, bool) {
	evidence := strings.ToLower(strings.TrimSpace(raw))
	decoded, err := hex.DecodeString(evidence)
	return evidence, err == nil && len(decoded) == sha256.Size
}

type fieldValidationError struct {
	Issues []api.FieldError
}

func (e *fieldValidationError) Error() string {
	return "validation failed"
}

func newFieldValidationError(issues ...api.FieldError) error {
	if len(issues) == 0 {
		return nil
	}
	return &fieldValidationError{Issues: issues}
}

func writeValidationError(w http.ResponseWriter, r *http.Request, err error) bool {
	var validation *fieldValidationError
	if !errors.As(err, &validation) {
		return false
	}
	api.WriteProblem(w, r, api.Problem{
		Type: api.TypeBlank, Title: http.StatusText(http.StatusUnprocessableEntity),
		Status: http.StatusUnprocessableEntity, Detail: api.SafeDetail(http.StatusUnprocessableEntity),
		Instance: api.RequestID(r.Context()), Errors: validation.Issues,
	})
	return true
}

func writePaymentError(w http.ResponseWriter, r *http.Request, err error) {
	if writeValidationError(w, r, err) {
		return
	}
	api.WriteErrorProblem(w, r, err)
}

func paymentRefusalFields(err error) ([]api.FieldError, bool) {
	if fields, ok := api.ConflictFields(err); ok {
		return fields, true
	}
	var validation *fieldValidationError
	if errors.As(err, &validation) {
		return validation.Issues, true
	}
	return nil, false
}

func writePaymentJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func paymentPrincipal(w http.ResponseWriter, r *http.Request) (auth.Principal, bool) {
	actor, ok := auth.PrincipalFrom(r.Context())
	if !ok {
		api.WriteProblem(w, r, api.Problem{
			Type: api.TypeBlank, Title: http.StatusText(http.StatusUnauthorized),
			Status: http.StatusUnauthorized, Detail: api.SafeDetail(http.StatusUnauthorized),
			Instance: api.RequestID(r.Context()),
		})
		return auth.Principal{}, false
	}
	return actor, true
}

func writePayoutError(w http.ResponseWriter, r *http.Request, err error) {
	writePaymentError(w, r, err)
}

func writePayoutJSON(w http.ResponseWriter, status int, body any) {
	writePaymentJSON(w, status, body)
}

func payoutAccountPrincipal(w http.ResponseWriter, r *http.Request) (auth.Principal, bool) {
	return paymentPrincipal(w, r)
}
