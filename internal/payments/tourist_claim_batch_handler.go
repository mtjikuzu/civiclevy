package payments

import (
	"context"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

const (
	touristClaimBatchUploadLimit    int64 = 4 << 20
	touristClaimBatchUploadOverhead int64 = 64 << 10
	touristClaimBatchFieldName            = "file"
)

var touristClaimBatchAccess = httproute.Access{
	Roles:     []string{RolePaymentsOfficer, RoleRefundOfficer, RoleRefundOperator},
	Ownership: accessNone, Office: accessNone, RequiresPrincipal: true,
	Description: "Payments officers, refund officers and refund operators may upload and read tourist claim batches.",
}

type touristClaimBatchHandler struct {
	svc      *TouristClaimBatchService
	db       *Store
	pack     *countrypack.Pack
	clock    clock.Clock
	registry RegistryFacts
	writer   *audit.Writer
}

// NewTouristClaimBatchHandler exposes a claim file upload and its status read.
func NewTouristClaimBatchHandler(db *Store, pack *countrypack.Pack, c clock.Clock,
	registry RegistryFacts,
) http.Handler {
	h := touristClaimBatchHandler{
		svc: NewTouristClaimBatchService(TouristClaimBatchDeps{
			Store: db, Pack: pack, Clock: c, Registry: registry,
		}),
		db: db, pack: pack, clock: c, registry: registry, writer: audit.NewWriter(c),
	}
	mux := httproute.NewMux()
	mux.Handle(TouristClaimBatchesPath, h.authorize(http.MethodPost, h.create),
		httproute.POST(touristClaimBatchAccess))
	mux.Handle(TouristClaimBatchPath, h.authorize(http.MethodGet, h.get),
		httproute.GET(touristClaimBatchAccess))
	return mux
}

func (h touristClaimBatchHandler) authorize(method string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != method {
			w.Header().Set("Allow", method)
			api.WriteProblem(w, r, api.Problem{Status: http.StatusMethodNotAllowed})
			return
		}
		actor, ok := auth.PrincipalFrom(r.Context())
		if !ok || actor.ID == "" {
			api.WriteErrorProblem(w, r, domain.ErrUnauthorized)
			return
		}
		if h.db == nil || h.clock == nil || h.pack == nil || h.registry == nil {
			api.WriteErrorProblem(w, r, domain.ErrUnavailable)
			return
		}
		if !slices.ContainsFunc(touristClaimBatchAccess.Roles, func(role string) bool {
			return actor.HasRole(auth.Role(role))
		}) {
			h.refuse(w, r, domain.NewForbidden(domain.ReasonRoleMissing, "/roles",
				touristClaimBatchAccess.Description))
			return
		}
		next(w, r)
	}
}

func (h touristClaimBatchHandler) create(w http.ResponseWriter, r *http.Request) {
	actor, _ := auth.PrincipalFrom(r.Context())
	if err := refuseExpiredOperatorForPrincipal(r.Context(), h.db, h.pack, h.clock.Now(), actor.ID); err != nil {
		h.refuse(w, r, err)
		return
	}
	upload, err := readTouristClaimBatchUpload(w, r)
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	view, err := h.svc.Accept(r.Context(), actor, api.RequestID(r.Context()), upload)
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	w.Header().Set("Location", view.StatusLink)
	writePaymentJSON(w, http.StatusAccepted, view)
	ctx := context.WithoutCancel(r.Context())
	go func() { _ = h.svc.ProcessPending(ctx) }()
}

func (h touristClaimBatchHandler) get(w http.ResponseWriter, r *http.Request) {
	actor, _ := auth.PrincipalFrom(r.Context())
	view, err := h.svc.Get(r.Context(), actor, r.PathValue("batch"))
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	writePaymentJSON(w, http.StatusOK, view)
}

func (h touristClaimBatchHandler) refuse(w http.ResponseWriter, r *http.Request, err error) {
	fields, ok := paymentRefusalFields(err)
	if !ok {
		writePaymentError(w, r, err)
		return
	}
	event := touristClaimBatchAuditEvent(r, fields[0].Reason)
	auditErr := h.db.WithTx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if r.Method == http.MethodGet {
			return h.writer.RecordReadDenied(ctx, tx, event)
		}
		return h.writer.RecordActionFailed(ctx, tx, event)
	})
	if auditErr != nil {
		api.WriteErrorProblem(w, r, auditErr)
		return
	}
	writePaymentError(w, r, err)
}

func touristClaimBatchAuditEvent(r *http.Request, reason string) audit.Event {
	actor, _ := auth.PrincipalFrom(r.Context())
	target := touristClaimBatchKind
	if r.Method == http.MethodGet && r.PathValue("batch") != "" {
		target = r.PathValue("batch")
	}
	return audit.Event{
		Actor: actor.ID, Office: string(actor.Office), Channel: audit.ChannelStaff,
		Correlation: api.RequestID(r.Context()), TargetKind: touristClaimBatchKind,
		Target: target, Purpose: touristClaimBatchKind, Reason: reason,
	}
}

func readTouristClaimBatchUpload(w http.ResponseWriter, r *http.Request) (TouristClaimBatchUpload, error) {
	var upload TouristClaimBatchUpload
	r.Body = http.MaxBytesReader(w, r.Body, touristClaimBatchUploadLimit+touristClaimBatchUploadOverhead)
	reader, err := r.MultipartReader()
	if err != nil {
		return upload, touristClaimBatchFileIssue()
	}
	seen := false
	for {
		part, nextErr := reader.NextPart()
		if errors.Is(nextErr, io.EOF) {
			break
		}
		if nextErr != nil {
			return upload, batchUploadReadError(nextErr)
		}
		readErr := readTouristClaimBatchPart(part, &upload, &seen)
		_ = part.Close()
		if readErr != nil {
			return TouristClaimBatchUpload{}, readErr
		}
	}
	if !seen {
		return upload, touristClaimBatchFileIssue()
	}
	return upload, nil
}

func readTouristClaimBatchPart(part *multipart.Part, upload *TouristClaimBatchUpload,
	seen *bool,
) error {
	if part.FormName() != touristClaimBatchFieldName || *seen {
		_, _ = io.Copy(io.Discard, part)
		return nil
	}
	*seen = true
	upload.FileName = part.FileName()
	upload.ContentType = part.Header.Get("Content-Type")
	data, err := io.ReadAll(io.LimitReader(part, touristClaimBatchUploadLimit+1))
	if err != nil {
		return batchUploadReadError(err)
	}
	if int64(len(data)) > touristClaimBatchUploadLimit {
		return api.ErrBodyTooLarge
	}
	upload.Content = data
	return nil
}

func batchUploadReadError(err error) error {
	if isBatchUploadTooLarge(err) {
		return api.ErrBodyTooLarge
	}
	return touristClaimBatchFileIssue()
}

func isBatchUploadTooLarge(err error) bool {
	var maxErr *http.MaxBytesError
	return errors.As(err, &maxErr)
}
