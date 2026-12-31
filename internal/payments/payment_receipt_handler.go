package payments

import (
	"errors"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

const (
	paymentReceiptCacheControl = "Cache-Control"
	paymentReceiptNoStore      = "no-store"
)

var paymentReceiptReadAccess = httproute.Access{
	Roles: paymentStaffRoles, Ownership: accessNone, Office: accessNone,
	RequiresPrincipal: true,
	Description:       "Payments staff roles read a payment receipt and its document.",
}

var paymentReceiptCopyAccess = httproute.Access{
	Roles: []string{RolePaymentsOfficer}, Ownership: accessNone, Office: accessNone,
	RequiresPrincipal: true,
	Description:       "A payments officer issues a numbered copy of an issued payment receipt with a reason code from the pack. A missing or blank reason answers 422 reason_required at /reason and an unknown reason answers 422 reason_code_unknown at /reason.",
}

var paymentReceiptVerificationAccess = httproute.Access{
	Ownership: accessNone, Office: accessNone, RequiresPrincipal: false,
	Description: "Anonymous public payment receipt verification under the pack's public lookup rate limits; returns only the signed receipt facts and the payment's current state.",
}

type paymentReceiptHandler struct {
	svc *PaymentReceiptService
}

// NewPaymentReceiptHandler exposes receipt reads and public verification.
func NewPaymentReceiptHandler(svc *PaymentReceiptService) http.Handler {
	h := paymentReceiptHandler{svc: svc}
	mux := httproute.NewMux()
	mux.Handle(PaymentReceiptPath, h.handleRead, httproute.GET(paymentReceiptReadAccess))
	mux.Handle(PaymentReceiptCopiesPath, h.handleCopy, httproute.POST(paymentReceiptCopyAccess))
	mux.Handle(PaymentReceiptVerificationPath, h.handleVerify, httproute.GET(paymentReceiptVerificationAccess))
	mux.HandleUnattended("/", func(w http.ResponseWriter, r *http.Request) {
		api.WriteErrorProblem(w, r, domain.ErrNotFound)
	})
	return mux
}

func (h paymentReceiptHandler) handleRead(w http.ResponseWriter, r *http.Request) {
	w.Header().Set(paymentReceiptCacheControl, paymentReceiptNoStore)
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		api.WriteProblem(w, r, api.Problem{Status: http.StatusMethodNotAllowed})
		return
	}
	actor, ok := paymentPrincipal(w, r)
	if !ok {
		return
	}
	if acceptsPaymentReceiptPDF(r.Header.Get("Accept")) {
		h.writeReadDocument(w, r, actor)
		return
	}
	view, err := h.svc.Read(r.Context(), actor, api.RequestID(r.Context()), r.PathValue("receipt"))
	if err != nil {
		writePaymentError(w, r, err)
		return
	}
	writePaymentJSON(w, http.StatusOK, view)
}

func (h paymentReceiptHandler) writeReadDocument(w http.ResponseWriter, r *http.Request,
	actor auth.Principal,
) {
	pdf, view, err := h.svc.Document(r.Context(), actor, api.RequestID(r.Context()),
		r.PathValue("receipt"))
	if err != nil {
		writePaymentError(w, r, err)
		return
	}
	w.Header().Set("Vary", "Accept")
	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("Content-Disposition", `attachment; filename="`+view.Number+`.pdf"`)
	_, _ = w.Write(pdf)
}

func (h paymentReceiptHandler) handleCopy(w http.ResponseWriter, r *http.Request) {
	w.Header().Set(paymentReceiptCacheControl, paymentReceiptNoStore)
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		api.WriteProblem(w, r, api.Problem{Status: http.StatusMethodNotAllowed})
		return
	}
	actor, ok := paymentPrincipal(w, r)
	if !ok {
		return
	}
	var req PaymentReceiptCopyRequest
	if err := api.DecodeJSON(r, &req); err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	view, err := h.svc.IssueCopy(r.Context(), actor, api.RequestID(r.Context()),
		r.PathValue("receipt"), req)
	if err != nil {
		writePaymentError(w, r, err)
		return
	}
	writePaymentJSON(w, http.StatusOK, view)
}

func (h paymentReceiptHandler) handleVerify(w http.ResponseWriter, r *http.Request) {
	w.Header().Set(paymentReceiptCacheControl, paymentReceiptNoStore)
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writePaymentReceiptProblem(w, r, http.StatusMethodNotAllowed)
		return
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		writePaymentJSON(w, http.StatusOK, PaymentReceiptVerification{})
		return
	}
	view, retry, err := h.svc.Verify(r.Context(),
		paymentReceiptClientHost(r.RemoteAddr), r.PathValue("receipt"), query["document_sha256"])
	switch {
	case retry > 0:
		w.Header().Set("Retry-After", strconv.Itoa(int((retry+time.Second-1)/time.Second)))
		writePaymentReceiptProblem(w, r, http.StatusTooManyRequests)
	case errors.Is(err, domain.ErrNotFound):
		writePaymentReceiptProblem(w, r, http.StatusNotFound)
	case err != nil:
		writePaymentReceiptProblem(w, r, http.StatusServiceUnavailable)
	default:
		writePaymentJSON(w, http.StatusOK, view)
	}
}

func acceptsPaymentReceiptPDF(header string) bool {
	for _, value := range strings.Split(header, ",") {
		mediaType, params, err := mime.ParseMediaType(strings.TrimSpace(value))
		if err != nil || mediaType != "application/pdf" {
			continue
		}
		if q, ok := params["q"]; ok {
			quality, err := strconv.ParseFloat(q, 64)
			if err != nil || quality <= 0 {
				continue
			}
		}
		return true
	}
	return false
}

func paymentReceiptClientHost(remoteAddr string) string {
	client, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return remoteAddr
	}
	return client
}

func writePaymentReceiptProblem(w http.ResponseWriter, r *http.Request, status int) {
	detail := api.SafeDetail(status)
	switch status {
	case http.StatusMethodNotAllowed:
		detail = "method not allowed"
	case http.StatusTooManyRequests:
		detail = "too many requests"
	}
	api.WriteProblem(w, r, api.Problem{
		Type: api.TypeBlank, Title: http.StatusText(status), Status: status,
		Detail: detail, Instance: api.RequestID(r.Context()),
	})
}
