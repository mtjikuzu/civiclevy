package accounting

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// LedgerVouchersPath creates or corrects a private general ledger draft.
const LedgerVouchersPath = "/api/v1/ledger-vouchers"

func (s *Requests) voucherHTTP(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ledgerVoucher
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
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id := api.RequestID(ctx)
	draft, err := body.draft(s.pack)
	if err != nil {
		writeRequestResult(w, r, nil, s.refuse(ctx, requestChange{actor: p, correlation: id}, err))
		return
	}
	var result Request
	if body.Reference == "" {
		result, err = s.ledgerVouchers.Create(ctx, p, id, draft)
	} else {
		result, err = s.ledgerVouchers.Edit(ctx, p, id, body.Reference, body.Revision, draft)
	}
	result.Payload = nil
	writeRequestResult(w, r, result, err)
}

// A draft's office is known only after creation. Check the saved reference
// before replaying the response to a maker whose scope may have changed.
func (s *Requests) replayVoucher(ctx context.Context, body []byte) ([]byte, error) {
	var summary Request
	if err := json.Unmarshal(body, &summary); err != nil {
		return nil, err
	}
	p, _ := auth.PrincipalFrom(ctx)
	err := s.checkReplayAccess(ctx, requestChange{actor: p, reference: summary.Reference, kind: ledgerVoucherKind, next: draftState, correlation: api.RequestID(ctx)})
	if errors.Is(err, domain.ErrNotFound) {
		return nil, domain.ErrForbidden
	}
	return body, err
}
