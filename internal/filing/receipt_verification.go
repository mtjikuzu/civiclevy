package filing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
	"github.com/mtjikuzu/civiclevy/internal/publiclimit"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// ReceiptVerificationPath is the anonymous public receipt check.
const ReceiptVerificationPath = "/api/v1/filing-receipts/{reference}/verification"

// Receipt statuses served by public verification.
const (
	ReceiptStatusValid   = "valid"
	ReceiptStatusRevoked = "revoked"
)

const (
	receiptReferencePrefix      = "receipt-"
	receiptReferenceMinDigits   = 6
	returnVersionStateRejected  = "rejected"
	returnVersionStateCancelled = "cancelled"
)

// ReceiptVerificationView is the public projection of one filing receipt: its
// signed filing facts and status, with no taxpayer name or money amounts.
type ReceiptVerificationView struct {
	Reference         string    `json:"reference"`
	Status            string    `json:"status"`
	TaxpayerReference string    `json:"taxpayer_reference"`
	ReturnType        string    `json:"return_type"`
	PeriodStart       string    `json:"period_start"`
	PeriodEnd         string    `json:"period_end"`
	Version           int       `json:"version"`
	Digest            string    `json:"digest"`
	FiledAt           time.Time `json:"filed_at"`
	FiledOn           string    `json:"filed_on"`
}

var receiptVerificationAccess = httproute.Access{
	Ownership:         "none",
	Office:            "none",
	RequiresPrincipal: false,
	Description:       "Anonymous public receipt verification under the pack's public lookup rate limits; returns only signed filing facts and status.",
}

// ReceiptVerificationService checks one receipt reference under the registry's
// public per-client and overall rolling limits.
type ReceiptVerificationService struct {
	store  *store.Store
	pack   *countrypack.Pack
	clock  clock.Clock
	window publiclimit.Window
}

// NewReceiptVerificationService builds the public receipt check over a Filing
// store and the active country pack.
func NewReceiptVerificationService(st *store.Store, pack *countrypack.Pack, c clock.Clock) *ReceiptVerificationService {
	if c == nil {
		c = clock.RealClock{}
	}
	return &ReceiptVerificationService{store: st, pack: pack, clock: c}
}

// NewReceiptVerificationHandler serves the anonymous receipt verification
// route.
func NewReceiptVerificationHandler(st *store.Store, pack *countrypack.Pack, c clock.Clock) http.Handler {
	s := NewReceiptVerificationService(st, pack, c)
	mux := httproute.NewMux()
	mux.Handle(ReceiptVerificationPath, s.handle, httproute.GET(receiptVerificationAccess))
	mux.HandleUnattended("/", writeReceiptVerificationNotFound)
	return mux
}

func (s *ReceiptVerificationService) handle(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeReceiptVerificationProblem(w, r, http.StatusMethodNotAllowed)
		return
	}
	view, retry, err := s.Verify(r.Context(), receiptClientHost(r.RemoteAddr),
		r.PathValue("reference"))
	switch {
	case retry > 0:
		w.Header().Set("Retry-After", strconv.Itoa(int((retry+time.Second-1)/time.Second)))
		writeReceiptVerificationProblem(w, r, http.StatusTooManyRequests)
	case errors.Is(err, domain.ErrNotFound):
		writeReceiptVerificationNotFound(w, r)
	case err != nil:
		writeReceiptVerificationProblem(w, r, http.StatusServiceUnavailable)
	default:
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(view)
	}
}

// Verify checks one receipt reference for the named client. The rate limit
// runs before reference validation and retrieval so malformed and unknown
// references have the same refused path and all attempts count.
func (s *ReceiptVerificationService) Verify(ctx context.Context, client, reference string,
) (ReceiptVerificationView, time.Duration, error) {
	if s == nil || s.store == nil || s.pack == nil {
		return ReceiptVerificationView{}, 0, errors.New("filing receipt verification unavailable")
	}
	now := s.clock.Now().UTC()
	if retry := s.window.Admit(client, now, s.pack.PublicLookup); retry > 0 {
		return ReceiptVerificationView{}, retry, nil
	}
	if !validReceiptReference(reference) {
		return ReceiptVerificationView{}, 0, domain.ErrNotFound
	}
	var view ReceiptVerificationView
	var state string
	var revokedAt bool
	err := s.store.QueryRow(ctx,
		`SELECT rc.reference, rc.digest, rv.version_no, rv.filed_at, rv.filed_on,
		        rv.state, tr.return_type, o.period_start, o.period_end,
		        COALESCE(rg.taxpayer_reference, ''), rc.revoked_at IS NOT NULL
		 FROM filing_receipt rc
		 JOIN return_version rv
		   ON rv."return" = rc."return" AND rv.version_no = rc.version_no
		 JOIN tax_return tr ON tr.reference = rc."return"
		 JOIN obligation o ON o.reference = tr.obligation
		 LEFT JOIN registration_view rg
		   ON rg.registration_reference = tr.registration_reference
		 WHERE rc.reference = $1`, reference).
		Scan(&view.Reference, &view.Digest, &view.Version, &view.FiledAt,
			&view.FiledOn, &state, &view.ReturnType, &view.PeriodStart,
			&view.PeriodEnd, &view.TaxpayerReference, &revokedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return ReceiptVerificationView{}, 0, domain.ErrNotFound
	}
	if err != nil {
		return ReceiptVerificationView{}, 0, fmt.Errorf("verify filing receipt %s: %w", reference, err)
	}
	view.FiledAt = view.FiledAt.UTC()
	view.Status = ReceiptStatusValid
	if receiptRevoked(revokedAt, state) {
		view.Status = ReceiptStatusRevoked
	}
	return view, 0, nil
}

func validReceiptReference(reference string) bool {
	digits, ok := strings.CutPrefix(reference, receiptReferencePrefix)
	if !ok || len(digits) < receiptReferenceMinDigits {
		return false
	}
	for _, c := range digits {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func receiptRevoked(revokedAt bool, state string) bool {
	return revokedAt || state == returnVersionStateRejected ||
		state == ReturnStateWithdrawn || state == returnVersionStateCancelled
}

func receiptClientHost(remoteAddr string) string {
	client, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return remoteAddr
	}
	return client
}

func writeReceiptVerificationNotFound(w http.ResponseWriter, r *http.Request) {
	writeReceiptVerificationProblem(w, r, http.StatusNotFound)
}

func writeReceiptVerificationProblem(w http.ResponseWriter, r *http.Request, status int) {
	detail := api.SafeDetail(status)
	switch status {
	case http.StatusMethodNotAllowed:
		detail = "method not allowed"
	case http.StatusTooManyRequests:
		detail = "too many requests"
	}
	api.WriteProblem(w, r, api.Problem{
		Type:     api.TypeBlank,
		Title:    http.StatusText(status),
		Status:   status,
		Detail:   detail,
		Instance: api.RequestID(r.Context()),
	})
}
