package payments

import (
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

const (
	payoutStatusFileUploadLimit    int64 = 16 << 20
	payoutStatusFileUploadOverhead int64 = 64 << 10
	payoutStatusFilePartName             = "file"
)

type payoutStatusFileHandler struct {
	svc    *PayoutStatusService
	access httproute.Access
}

// NewPayoutStatusFileHandler exposes loading of bank payout status files.
func NewPayoutStatusFileHandler(svc *PayoutStatusService) http.Handler {
	access := httproute.Access{
		Roles: payoutStatusFileRoles(svc), Ownership: accessNone, Office: accessNone,
		RequiresPrincipal: true, Description: payoutStatusFileAccessDescription,
	}
	h := payoutStatusFileHandler{svc: svc, access: access}
	mux := httproute.NewMux()
	mux.Handle(PayoutStatusFilesPath, h.guard(http.MethodPost, h.load), httproute.POST(access))
	mux.HandleUnattended("/", func(w http.ResponseWriter, r *http.Request) {
		api.WriteErrorProblem(w, r, domain.ErrNotFound)
	})
	return mux
}

func payoutStatusFileRoles(svc *PayoutStatusService) []string {
	if svc == nil {
		return nil
	}
	return svc.releasePayoutRoles()
}

func (h payoutStatusFileHandler) guard(method string,
	next func(http.ResponseWriter, *http.Request, auth.Principal),
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(refundCacheControl, refundCacheControlNoStore)
		actor, _ := auth.PrincipalFrom(r.Context())
		switch {
		case r.Method != method:
			w.Header().Set("Allow", method)
			api.WriteProblem(w, r, api.Problem{Status: http.StatusMethodNotAllowed})
		case actor.ID == "":
			api.WriteErrorProblem(w, r, domain.ErrUnauthorized)
		case h.svc.available() != nil:
			api.WriteErrorProblem(w, r, domain.ErrUnavailable)
		case !h.svc.permitted(actor):
			err := domain.NewForbidden(domain.ReasonRoleMissing, payoutBatchRolesPointer,
				h.access.Description)
			api.WriteErrorProblem(w, r, err)
		default:
			next(w, r, actor)
		}
	}
}

func (h payoutStatusFileHandler) load(w http.ResponseWriter, r *http.Request,
	actor auth.Principal,
) {
	content, err := readPayoutStatusFileUpload(w, r)
	if err != nil {
		writePaymentError(w, r, err)
		return
	}
	file, err := h.svc.Load(r.Context(), actor, api.RequestID(r.Context()), content)
	if err != nil {
		writePaymentError(w, r, err)
		return
	}
	writePaymentJSON(w, http.StatusCreated, file)
}

func readPayoutStatusFileUpload(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	r.Body = http.MaxBytesReader(w, r.Body, payoutStatusFileUploadLimit+payoutStatusFileUploadOverhead)
	contentType := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	if strings.HasPrefix(contentType, "multipart/") {
		return readMultipartPayoutStatusFile(r)
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, payoutStatusFileUploadLimit+1))
	if err != nil {
		return nil, payoutStatusUploadReadError(err)
	}
	if int64(len(data)) > payoutStatusFileUploadLimit {
		return nil, api.ErrBodyTooLarge
	}
	return data, nil
}

func readMultipartPayoutStatusFile(r *http.Request) ([]byte, error) {
	reader, err := r.MultipartReader()
	if err != nil {
		return nil, payoutStatusFileIssue(domain.ReasonStatusFileMalformed)
	}
	var content []byte
	seen := false
	for {
		part, nextErr := reader.NextPart()
		if errors.Is(nextErr, io.EOF) {
			break
		}
		if nextErr != nil {
			return nil, payoutStatusUploadReadError(nextErr)
		}
		readErr := readPayoutStatusFilePart(part, &content, &seen)
		_ = part.Close()
		if readErr != nil {
			return nil, readErr
		}
	}
	if !seen {
		return nil, payoutStatusFileIssue(domain.ReasonStatusFileMalformed)
	}
	return content, nil
}

func readPayoutStatusFilePart(part *multipart.Part, content *[]byte, seen *bool) error {
	if part.FormName() != payoutStatusFilePartName || *seen {
		_, err := io.Copy(io.Discard, io.LimitReader(part, payoutStatusFileUploadLimit+1))
		return payoutStatusUploadReadError(err)
	}
	*seen = true
	data, err := io.ReadAll(io.LimitReader(part, payoutStatusFileUploadLimit+1))
	if err != nil {
		return payoutStatusUploadReadError(err)
	}
	if int64(len(data)) > payoutStatusFileUploadLimit {
		return api.ErrBodyTooLarge
	}
	*content = data
	return nil
}

func payoutStatusUploadReadError(err error) error {
	if err == nil {
		return nil
	}
	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) {
		return api.ErrBodyTooLarge
	}
	return payoutStatusFileIssue(domain.ReasonStatusFileMalformed)
}
