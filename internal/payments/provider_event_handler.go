package payments

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

var providerCallbackAccess = httproute.Access{
	Ownership:         accessNone,
	Office:            accessNone,
	RequiresPrincipal: false,
	Description:       "Anonymous signed callback route for payment providers configured in the active country pack; the path names the provider and the request must carry a fresh valid signature.",
}

type providerCallbackHandler struct {
	service *PaymentService
	secrets map[string]string
}

// NewProviderCallbackHandler exposes the public signed callback route. Secrets
// maps each configured provider to its signing secret from deployment settings.
func NewProviderCallbackHandler(db *Store, pack *countrypack.Pack, c clock.Clock,
	secrets map[string]string,
) http.Handler {
	if c == nil {
		c = clock.RealClock{}
	}
	h := providerCallbackHandler{
		service: NewPaymentService(PaymentDeps{Store: db, Pack: pack, Clock: c}),
		secrets: cloneProviderSecrets(secrets),
	}
	mux := httproute.NewMux()
	mux.Handle(ProviderCallbacksPath, h.serve, httproute.POST(providerCallbackAccess))
	mux.HandleUnattended("/", func(w http.ResponseWriter, r *http.Request) {
		api.WriteErrorProblem(w, r, domain.ErrNotFound)
	})
	return mux
}

func cloneProviderSecrets(secrets map[string]string) map[string]string {
	if len(secrets) == 0 {
		return nil
	}
	out := make(map[string]string, len(secrets))
	for provider, secret := range secrets {
		out[provider] = secret
	}
	return out
}

func (h providerCallbackHandler) serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		api.WriteProblem(w, r, api.Problem{
			Status: http.StatusMethodNotAllowed, Title: http.StatusText(http.StatusMethodNotAllowed),
			Instance: api.RequestID(r.Context()),
		})
		return
	}
	provider := r.PathValue("provider")
	if h.service.pack == nil {
		api.WriteErrorProblem(w, r, domain.ErrUnavailable)
		return
	}
	if !h.service.pack.HasPaymentProvider(provider) {
		api.WriteErrorProblem(w, r, domain.ErrNotFound)
		return
	}
	if h.service.store == nil {
		api.WriteErrorProblem(w, r, domain.ErrUnavailable)
		return
	}
	body, err := readCallbackBody(r)
	if err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	signedAt, err := h.authenticate(provider, r, body)
	if err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	parsed, err := parseProviderCallback(body, h.service.pack)
	if err != nil {
		writeProviderCallbackError(w, r, err)
		return
	}
	receipt, err := recordProviderEvent(r.Context(), h.service, providerEvent{
		parsedProviderCallback: parsed,
		Provider:               provider,
		ContentSHA256:          callbackContentSHA256(parsed.CanonicalBody),
		Signature:              r.Header.Get(CallbackSignatureHeader),
		SignedAt:               signedAt,
		ReceivedAt:             h.service.clock.Now().UTC().Truncate(time.Microsecond),
	})
	if err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(receipt)
}

func (h providerCallbackHandler) authenticate(provider string, r *http.Request, body []byte) (time.Time, error) {
	timestamp := r.Header.Get(CallbackTimestampHeader)
	signature := r.Header.Get(CallbackSignatureHeader)
	signedAt, err := parseCallbackTimestamp(timestamp)
	secret := h.secrets[provider]
	if secret == "" || err != nil ||
		!verifyCallbackSignature([]byte(secret), timestamp, signature, body) {
		return time.Time{}, domain.NewForbidden(domain.ReasonSignatureInvalid, callbackSignaturePointer,
			"The callback signature is missing or invalid.")
	}
	now := h.service.clock.Now().UTC()
	if !callbackTimestampFresh(signedAt, now, h.service.pack.CallbackWindow()) {
		return time.Time{}, domain.NewForbidden(domain.ReasonCallbackReplayed, callbackTimestampPointer,
			"The callback timestamp is outside the allowed window.")
	}
	return signedAt, nil
}

func readCallbackBody(r *http.Request) ([]byte, error) {
	reader := http.MaxBytesReader(nil, r.Body, api.MaxRequestBytes)
	body, err := io.ReadAll(reader)
	if err == nil {
		return body, nil
	}
	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) {
		return nil, api.ErrBodyTooLarge
	}
	return nil, domain.ErrBadRequest
}

func writeProviderCallbackError(w http.ResponseWriter, r *http.Request, err error) {
	var validation *callbackValidationError
	if errors.As(err, &validation) {
		api.WriteProblem(w, r, api.Problem{
			Status: http.StatusUnprocessableEntity, Title: http.StatusText(http.StatusUnprocessableEntity),
			Detail: api.SafeDetail(http.StatusUnprocessableEntity), Instance: api.RequestID(r.Context()),
			Errors: validation.Issues,
		})
		return
	}
	api.WriteErrorProblem(w, r, err)
}
