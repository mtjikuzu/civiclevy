package registration

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// SharedContact lists only current holders visible to this checker.
type SharedContact struct {
	Kind    string   `json:"kind"`
	Value   string   `json:"value"`
	Parties []string `json:"parties"`
}

// SharedContacts applies office and field scope before grouping contacts.
func (s *Service) SharedContacts(ctx context.Context, actor auth.Principal, requestID string) ([]SharedContact, error) {
	email := !actor.HasFieldScope() || actor.FieldScoped("/profile/contact/email")
	phone := !actor.HasFieldScope() || actor.FieldScoped("/profile/contact/phone")
	var out []SharedContact
	var denied error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		const target = "shared-contacts"
		in := auditReadInput{office: string(actor.Office), requestID: requestID, purpose: audit.PurposeReadSearch, targetKind: target, target: target, reason: "shared_contacts_read"}
		if actor.ID == "" || !actor.HasRole(auth.RoleChecker) || !s.assignmentMatches(actor, in.office, "") || (!email && !phone) {
			denied = domain.ErrForbidden
			in.office = refusalOffice(actor)
			in.reason = refusalReasonForbidden
			return s.recordReadDenied(ctx, tx, actor, in)
		}
		segments := s.visibleSegments(actor)
		items, err := listSharedContacts(ctx, tx, in.office, email, phone, segments)
		if err != nil {
			return err
		}
		out = items
		return s.recordRead(ctx, tx, actor, in)
	})
	if err != nil {
		return nil, err
	}
	return out, denied
}

// A checker can approve an advisory-only hold directly. Blocking matches still
// need the existing independent resolution flow before the state can advance.
func checkReviewState(ctx context.Context, tx pgx.Tx, app Application, tierTwoReview bool) error {
	if app.escalatedBy != "" && app.State == StateHeld {
		app.Holds = removeHold(app.Holds, HoldSeniorReview)
		if len(app.Holds) == 0 {
			return nil
		}
	}
	if app.State == StateSubmitted || (app.State == StateHeld && tierTwoReview) {
		return nil
	}
	if app.State == StateHeld && len(app.Holds) == 1 && app.Holds[0] == HoldPossibleMatch {
		allowed, err := advisoryContactOnly(ctx, tx, app)
		if err != nil {
			return err
		}
		if allowed {
			return nil
		}
	}
	pointer, reason, detail := reviewStateConflict(app)
	return refuse(app.Reference, app.Office, domain.NewConflict(reason, pointer, detail))
}

func reviewStateConflict(app Application) (string, domain.Code, string) {
	if app.State == StateHeld && (containsHold(app.Holds, HoldPossibleMatch) || containsHold(app.Holds, HoldPossibleMatchConfirmed)) {
		return "/holds", domain.ReasonDuplicateHold, "application is held for duplicate review"
	}
	return pointerState, domain.ReasonApplicationStateRefused, "application state does not allow approval"
}
