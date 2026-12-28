package accounting

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/approval"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	approveRequest = "approve_accounting_request"
	sentBackState  = "sent_back"
	approvedState  = "approved"
	completedState = "completed"
	rejectedState  = "rejected"
	makeRequest    = "make_accounting_request"
	requestTarget  = "accounting_request"
	amountPointer  = "/amount"
	draftState     = "draft"
	pendingState   = "pending_approval"
	cancelledState = "cancelled"
)

// Request is an officer journal. Only a detail read includes the kind's payload.
type Request struct {
	ID            int64              `json:"id"`
	Reference     string             `json:"request_reference"`
	VoucherNumber string             `json:"voucher_number,omitempty"`
	Kind          string             `json:"kind"`
	State         string             `json:"state"`
	Taxpayer      string             `json:"taxpayer_reference,omitempty"`
	Reason        string             `json:"reason,omitempty"`
	Payload       json.RawMessage    `json:"payload,omitempty"`
	Amount        string             `json:"amount"`
	Maker         domain.PrincipalID `json:"maker"`
	Revision      int                `json:"revision"`
}

// RequestAction carries trusted facts from the locked request and the current officer.
type RequestAction struct {
	Request     Request
	Actor       auth.Principal
	Correlation string
}

// RequestKind binds both operations to the same payload type. Validation runs
// against the saved draft in the submission transaction. Posting is reserved
// for completion and is never invoked by submission.
type RequestKind[T any] struct {
	Name       string
	Permission string
	Validate   func(context.Context, pgx.Tx, RequestAction, T) error
	Post       func(context.Context, pgx.Tx, RequestAction, T) error
	// Submit moves a linked resource when the request enters approval.
	Submit func(context.Context, pgx.Tx, RequestAction, T) error
	// Release returns a linked resource when the request is rejected or cancelled.
	Release func(context.Context, pgx.Tx, RequestAction, T) error
	// VoucherType selects the pack key when a kind has several series.
	VoucherType func(T) (string, error)
	// Approval selects the schedule when the pack routes approval by payload
	// instead of a single accounting.approvals entry.
	Approval func(T) (approval.Review, error)
}

// Draft is supplied by the kind's own route. Its taxpayer is fixed at creation.
type Draft[T any] struct {
	Taxpayer    string
	AmountMinor int64
	Payload     T
}

// Drafts gives a kind's routes access to their own typed drafts only.
type Drafts[T any] struct {
	service *Requests
	kind    string
}

type requestRules = RequestKind[json.RawMessage]

func withPayload[T any](handle func(context.Context, pgx.Tx, RequestAction, T) error) func(context.Context, pgx.Tx, RequestAction, json.RawMessage) error {
	return func(ctx context.Context, tx pgx.Tx, action RequestAction, raw json.RawMessage) error {
		var payload T
		if err := json.Unmarshal(raw, &payload); err != nil {
			return err
		}
		return handle(ctx, tx, action, payload)
	}
}

// Requests owns the shared work queue and lifecycle, with no generic draft route.
type Requests struct {
	store              *Store
	pack               *countrypack.Pack
	clock              clock.Clock
	kinds              map[string]requestRules
	adjustments        *Drafts[adjustment]
	reallocations      *Drafts[creditReallocation]
	penalties          *Drafts[penaltyImposition]
	waivers            *Drafts[waiver]
	writeOffs          *Drafts[writeOff]
	reinstatements     *Drafts[writeOff]
	ledgerVouchers     *Drafts[ledgerVoucher]
	suspenseClearances *Drafts[suspenseClearance]
	reversals          *Drafts[reversal]
	movements          *Service

	extensionAuthority   ExtensionAuthority
	publishProblemClosed problemClosedPublisher
}

// NewRequests starts with no enabled kinds.
func NewRequests(st *Store, pack *countrypack.Pack, c clock.Clock) *Requests {
	return &Requests{store: st, pack: pack, clock: c, kinds: make(map[string]requestRules)}
}

// RegisterRequestKind is called once per kind at startup.
func RegisterRequestKind[T any](s *Requests, k RequestKind[T]) (*Drafts[T], error) {
	if err := k.check(s); err != nil {
		return nil, err
	}
	s.kinds[k.Name] = k.rules()
	return &Drafts[T]{service: s, kind: k.Name}, nil
}

func (k RequestKind[T]) check(s *Requests) error {
	if _, exists := s.kinds[k.Name]; exists || k.Name == "" || len(s.pack.Permissions[k.Permission]) == 0 || k.Validate == nil || k.Post == nil {
		return errors.New("invalid or duplicate accounting request kind")
	}
	if k.VoucherType == nil && s.pack.Accounting.Vouchers.Types[k.Name] == "" {
		return errors.New("missing voucher type for accounting request kind")
	}
	if k.Approval == nil {
		_, err := s.pack.AccountingApproval(k.Name)
		return err
	}
	return nil
}

func (k RequestKind[T]) rules() requestRules {
	rules := requestRules{
		Name: k.Name, Permission: k.Permission,
		Validate: withPayload(k.Validate), Post: withPayload(k.Post),
	}
	if k.Approval != nil {
		rules.Approval = func(raw json.RawMessage) (approval.Review, error) {
			var payload T
			if err := json.Unmarshal(raw, &payload); err != nil {
				return approval.Review{}, err
			}
			return k.Approval(payload)
		}
	}
	if k.Submit != nil {
		rules.Submit = withPayload(k.Submit)
	}
	if k.Release != nil {
		rules.Release = withPayload(k.Release)
	}
	if k.VoucherType != nil {
		rules.VoucherType = func(raw json.RawMessage) (string, error) {
			var payload T
			if err := json.Unmarshal(raw, &payload); err != nil {
				return "", err
			}
			return k.VoucherType(payload)
		}
	}
	return rules
}

type requestChange struct {
	actor       auth.Principal
	correlation string
	reference   string
	revision    int
	next        string
	kind        string
	yearEnd     *string
	account     string
	liability   string
	writeOff    string
	suspense    string
	journal     string
	taxpayer    string
	amount      int64
	payload     json.RawMessage
	schedule    *pinnedApproval
	decision    string
	reason      string
}

// Create saves an incomplete draft without requiring submission validation.
func (d *Drafts[T]) Create(ctx context.Context, p auth.Principal, correlation string, draft Draft[T]) (Request, error) {
	return d.save(ctx, requestChange{actor: p, correlation: correlation}, draft)
}

// Edit replaces a draft's payload and amount at the expected revision.
func (d *Drafts[T]) Edit(ctx context.Context, p auth.Principal, correlation, ref string, revision int, draft Draft[T]) (Request, error) {
	if ref == "" {
		return Request{}, domain.ErrNotFound
	}
	return d.save(ctx, requestChange{actor: p, correlation: correlation, reference: ref, revision: revision}, draft)
}

func (d *Drafts[T]) save(ctx context.Context, c requestChange, draft Draft[T]) (Request, error) {
	raw, err := json.Marshal(draft.Payload)
	if err != nil {
		return Request{}, err
	}
	c.kind, c.next = d.kind, draftState
	c.taxpayer, c.amount, c.payload = draft.Taxpayer, draft.AmountMinor, raw
	return d.service.change(ctx, c)
}

// transition returns the history action for the requested change. Editing
// changes a revision without moving the draft to a different state.
func (r Request) transition(next string, revision int) (string, error) {
	if r.Revision != revision {
		return "", revisionConflict()
	}
	type move struct{ from, to string }
	switch (move{r.State, next}) {
	case move{"", draftState}:
		return "request_created", nil
	case move{draftState, draftState}, move{sentBackState, sentBackState}:
		return "request_edited", nil
	case move{draftState, pendingState}, move{sentBackState, pendingState}:
		return "request_submitted", nil
	case move{draftState, cancelledState}, move{sentBackState, cancelledState}:
		return "request_cancelled", nil
	case move{pendingState, pendingState}:
		return "request_vote_recorded", nil
	case move{pendingState, sentBackState}:
		return "request_sent_back", nil
	case move{pendingState, rejectedState}:
		return "request_rejected", nil
	case move{pendingState, approvedState}:
		return "request_approved", nil
	case move{approvedState, completedState}:
		return "request_completed", nil
	}
	return "", domain.NewConflict(domain.ReasonInvalidState, "/state", "The request cannot be changed in this state.")
}

func revisionConflict() error {
	return domain.NewConflict(domain.ReasonRevisionConflict, "/revision", "Read the current request before retrying.")
}

func (r Request) editable() bool { return r.State == draftState || r.State == sentBackState }
