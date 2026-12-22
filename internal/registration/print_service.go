package registration

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const printQueueTarget = "letter_print_queue"

type printRequest struct {
	Batch string `json:"batch_reference"`
}
type printItem struct {
	Reference string `json:"reference"`
	Family    string `json:"family"`
	Batch     string `json:"batch_reference,omitempty"`
}

func (s *Service) canPrint(actor auth.Principal) bool {
	return actor.ID != "" && actor.HasAnyRole(auth.RoleMaker, auth.RoleChecker, auth.RoleSupervisor) && s.validStaffOffice(actor)
}

func (s *Service) readLetters(ctx context.Context, actor auth.Principal, requestID, ref string) ([]printItem, []byte, error) {
	var items []printItem
	var pdf []byte
	var denied error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		in := auditReadInput{office: refusalOffice(actor), requestID: requestID, purpose: audit.PurposeReadSearch, targetKind: printQueueTarget, target: printQueueTarget, reason: "letter_queue_read"}
		if ref != "" {
			in.purpose = audit.PurposeReadDetail
			in.reason = "letter_download"
			in.target = "letter-" + ref
		}
		switch {
		case !s.canPrint(actor):
			denied = domain.ErrForbidden
		case ref == "":
			items, denied = pendingLetters(ctx, tx, in.office)
		default:
			pdf, denied = storedLetter(ctx, tx, in.office, ref)
		}
		if denied == nil {
			return s.recordRead(ctx, tx, actor, in)
		}
		if !errors.Is(denied, domain.ErrForbidden) && !errors.Is(denied, domain.ErrNotFound) {
			return denied
		}
		in.reason = refusalReason(denied)
		return s.recordReadDenied(ctx, tx, actor, in)
	})
	if err != nil {
		return nil, nil, err
	}
	return items, pdf, denied
}

func (s *Service) markPrinted(ctx context.Context, actor auth.Principal, requestID, ref, batch string) (printItem, error) {
	const purpose = "letter_printed"
	var item printItem
	var denied error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		office := refusalOffice(actor)
		batch = strings.TrimSpace(batch)
		var changed bool
		switch {
		case !s.canPrint(actor):
			denied = domain.ErrForbidden
		case batch == "":
			denied = validationError(issueList{{Pointer: "/batch_reference", Reason: "required", Detail: "Provide a print batch reference."}})
		default:
			item, changed, denied = printLetter(ctx, tx, office, ref, batch)
		}
		if denied != nil {
			if !isRefusal(denied) {
				return denied
			}
			return s.recordActionFailed(ctx, tx, actor, actionFailedInput{office: office, requestID: requestID, purpose: purpose, target: printQueueTarget, reason: refusalReason(denied)})
		}
		if !changed {
			return nil
		}
		return s.writeHistory(ctx, tx, historyInput{target: "letter-" + ref, revision: 2, action: purpose, actor: actor.ID, office: office, previous: "queued", next: "printed", changed: []string{"/batch_reference"}, purpose: purpose, channel: channelForActor(actor), requestID: requestID, metadata: map[string]any{"batch_reference": batch}})
	})
	if err != nil {
		return printItem{}, err
	}
	return item, denied
}
