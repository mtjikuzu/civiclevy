package filing

import (
	"errors"
	"io"
	"mime/multipart"
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
)

const (
	maxMultipartOverhead = 64 << 10
	maxFormFieldBytes    = 128
)

// multipartUpload is one decoded file upload with its named text fields.
// File content is capped by the pack's upload limit; exceeding the envelope
// is reported as tooLarge so callers answer file_too_large rather than a
// generic bad request.
type multipartUpload struct {
	fields      map[string]string
	fileName    string
	contentType string
	content     []byte
	tooLarge    bool
	missingFile bool
}

func readMultipartUpload(w http.ResponseWriter, r *http.Request, limit int64,
	names ...string) (multipartUpload, error) {
	upload := multipartUpload{fields: make(map[string]string, len(names))}
	envelope := int64(api.MaxRequestBytes)
	if limit > 0 {
		envelope = limit
	}
	r.Body = http.MaxBytesReader(w, r.Body, envelope+maxMultipartOverhead)
	reader, err := r.MultipartReader()
	if err != nil {
		return upload, &ReturnValidationError{Issues: []api.FieldError{
			fileFormatIssue("request must be multipart/form-data with named fields and a file part")}}
	}
	known := make(map[string]bool, len(names))
	for _, name := range names {
		known[name] = true
	}
	seenFields := make(map[string]bool, len(names))
	seenFile := false
	for {
		part, nextErr := reader.NextPart()
		if errors.Is(nextErr, io.EOF) {
			break
		}
		if nextErr != nil {
			return uploadPartError(upload, nextErr)
		}
		readMultipartPart(part, &upload, known, seenFields, &seenFile, limit)
		_ = part.Close()
	}
	upload.missingFile = !seenFile && !upload.tooLarge
	return upload, nil
}

func uploadPartError(upload multipartUpload, err error) (multipartUpload, error) {
	if isMaxBytesError(err) {
		upload.tooLarge = true
		return upload, nil
	}
	return upload, &ReturnValidationError{Issues: []api.FieldError{
		fileFormatIssue("multipart request could not be read")}}
}

func readMultipartPart(part *multipart.Part, upload *multipartUpload,
	known, seenFields map[string]bool, seenFile *bool, limit int64,
) {
	name := part.FormName()
	switch {
	case known[name]:
		readUploadFieldPart(part, upload, name, seenFields)
	case name == "file":
		readUploadFilePart(part, upload, seenFile, limit)
	default:
		_, _ = io.Copy(io.Discard, part)
	}
}

func readUploadFieldPart(part io.Reader, upload *multipartUpload, name string,
	seen map[string]bool,
) {
	data, err := io.ReadAll(io.LimitReader(part, maxFormFieldBytes))
	if err != nil || seen[name] {
		return
	}
	upload.fields[name] = string(data)
	seen[name] = true
}

func readUploadFilePart(part *multipart.Part, upload *multipartUpload,
	seen *bool, limit int64,
) {
	readLimit := int64(api.MaxRequestBytes) + 1
	if limit > 0 {
		readLimit = limit + 1
	}
	data, err := io.ReadAll(io.LimitReader(part, readLimit))
	if err != nil {
		if isMaxBytesError(err) {
			upload.tooLarge = true
		}
		return
	}
	if limit > 0 && int64(len(data)) > limit {
		upload.tooLarge = true
		return
	}
	if !*seen {
		upload.fileName = part.FileName()
		upload.contentType = part.Header.Get("Content-Type")
		upload.content = data
		*seen = true
	}
}

func isMaxBytesError(err error) bool {
	var maxErr *http.MaxBytesError
	return errors.As(err, &maxErr)
}
