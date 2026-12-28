package accounting

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

const (
	problemKind            = "problem_payment"
	problemDecisionPointer = "/decision"
	problemReported        = "reported"
	problemVerified        = "verified"
	problemReversed        = "reversed"
	problemClosed          = "closed"
)

type problemPayment struct {
	paymentcontract.Problem
	Reference     string             `json:"problem_reference"`
	Receipt       string             `json:"receipt_reference"`
	ReportedBy    domain.PrincipalID `json:"reported_by"`
	DecidedBy     domain.PrincipalID `json:"decided_by,omitempty"`
	State         string             `json:"state"`
	Revision      int                `json:"revision"`
	Reason        string             `json:"reason,omitempty"`
	Evidence      string             `json:"evidence,omitempty"`
	ClosedBy      domain.PrincipalID `json:"closed_by,omitempty"`
	AuditReferral bool               `json:"audit_referral"`
	reversed      bool
	payment       string
}

type problemDecision struct {
	Revision int    `json:"revision"`
	Decision string `json:"decision"`
	Reason   string `json:"reason"`
	Evidence string `json:"evidence"`
}

func alreadyReversed() error {
	return domain.NewConflict("receipt_already_reversed", "/receipt_reference", "The receipt has already been reversed.")
}

func (p problemPayment) decide(actor domain.PrincipalID, d problemDecision) (problemPayment, error) {
	switch {
	case actor == p.ReportedBy:
		return p, domain.NewForbidden("reporter_is_verifier", problemDecisionPointer, "A different officer must review the report.")
	case d.Revision < 1:
		return p, requestIssues{{Pointer: "/revision", Reason: string(domain.CodeInvalid), Detail: "Supply a positive revision."}}
	case p.Revision != d.Revision:
		return p, revisionConflict()
	case p.State != problemReported && (d.Decision != "close" || !p.canClose()):
		return p, domain.NewConflict(domain.ReasonInvalidState, "/state", "This decision is unavailable in the current state.")
	}
	p.Reason = strings.TrimSpace(d.Reason)
	switch d.Decision {
	case "verify":
		if p.reversed {
			return p, alreadyReversed()
		}
		p.DecidedBy, p.State = actor, problemVerified
		return p, nil
	case "close":
		return p.close(actor, strings.TrimSpace(d.Evidence))
	default:
		return p, requestIssues{{Pointer: problemDecisionPointer, Reason: string(domain.CodeInvalid), Detail: "Choose verify or close."}}
	}
}

func (p problemPayment) record(ctx context.Context, tx pgx.Tx, c clock.Clock, event audit.Event, previous string) error {
	return audit.NewWriter(c).WriteLocalHistory(ctx, tx, audit.HistoryRecord{
		TargetKind: problemKind, Target: p.Reference, PreviousRevision: p.Revision - 1, TargetRevision: p.Revision,
		PreviousState: previous, NextState: p.State, Action: problemKind + "_" + p.State,
		Actor: event.Actor, Office: event.Office, Channel: event.Channel, CorrelationReference: event.Correlation,
		BasisReference: p.Receipt, Reason: p.Reason, Outcome: audit.OutcomeSuccess,
	})
}

func openProblem(ctx context.Context, tx pgx.Tx, c clock.Clock, event audit.Event, r problemReceipt,
	report paymentcontract.Problem,
) (problemPayment, bool, error) {
	p := problemPayment{Problem: report, Receipt: r.reference, payment: r.payment, ReportedBy: event.Actor}
	if r.reversed {
		return p, false, alreadyReversed()
	}
	created, err := p.insert(ctx, tx, r.id)
	if err != nil || !created {
		return p, false, err
	}
	return p, true, p.record(ctx, tx, c, event, "")
}

// ProblemReceiver consumes validated Payments reports without posting a movement.
type ProblemReceiver struct {
	Store          *Store
	Clock          clock.Clock
	PublishApplied publishInstructionApplied
}

// Receive matches the sender's payment reference to its original receipt.
func (s ProblemReceiver) Receive(ctx context.Context, id string, in *paymentcontract.PaymentProblemReported) error {
	if id == "" || in == nil || !paymentcontract.Valid(in) {
		return domain.ErrMalformedPayload
	}
	if s.Store == nil || s.Clock == nil || s.PublishApplied == nil {
		return domain.ErrUnavailable
	}
	event := audit.Event{Actor: paymentcontract.Source, Channel: audit.ChannelService, Correlation: id}
	return s.Store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		r, err := receiptForEvidence(ctx, tx, in.PaymentReference)
		if err != nil {
			return err
		}
		p, created, err := openProblem(ctx, tx, s.Clock, event, r, in.Problem)
		if err != nil || !created {
			return err
		}
		applied, err := BuildInstructionApplied("payment_problem_reported", p.Reference, in.PaymentReference)
		if err != nil {
			return err
		}
		return s.PublishApplied(ctx, tx, s.Clock.Now(), applied)
	})
}

type problemChange struct {
	actor       auth.Principal
	correlation string
	receipt     string
	reference   string
	report      paymentcontract.Problem
	decision    problemDecision
}

func (s *Requests) changeProblem(ctx context.Context, in problemChange) (problemPayment, error) {
	event := requestEvent(in.actor, in.correlation, "report_problem")
	event.TargetKind, event.Target = problemKind, problemKind
	if in.reference != "" {
		event.Purpose = "review_problem"
	}
	var result problemPayment
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := s.authorizeProblem(in.actor, in.reference != ""); err != nil {
			return err
		}
		var err error
		if in.reference == "" {
			result, err = s.reportProblem(ctx, tx, event, in)
		} else {
			result, err = s.reviewProblem(ctx, tx, event, in)
		}
		return err
	})
	if err != nil {
		return problemPayment{}, s.recordRefusal(ctx, event, err)
	}
	return result, nil
}

func (s *Requests) authorizeProblem(actor auth.Principal, review bool) error {
	if review && hasAccountRole(actor, s.pack.Permissions[approveRequest]) {
		return s.authorize(actor, approveRequest)
	}
	return s.authorize(actor, makeRequest)
}

func (s *Requests) reportProblem(ctx context.Context, tx pgx.Tx, event audit.Event, in problemChange) (problemPayment, error) {
	var issues requestIssues
	for _, issue := range in.report.Issues() {
		issues = append(issues, api.FieldError{Pointer: issue.Pointer, Reason: issue.Reason, Detail: "Supply a recognised payment class and source party."})
	}
	if len(issues) > 0 {
		return problemPayment{}, issues
	}
	r, err := receiptForReport(ctx, tx, in.receipt, in.actor.Office)
	if err != nil {
		return problemPayment{}, err
	}
	p, _, err := openProblem(ctx, tx, s.clock, event, r, in.report)
	return p, err
}

func (s *Requests) reviewProblem(ctx context.Context, tx pgx.Tx, event audit.Event, in problemChange) (problemPayment, error) {
	current, err := readProblem(ctx, tx, in.reference, in.actor.Office)
	if err != nil {
		return current, err
	}
	p, err := current.decide(in.actor.ID, in.decision)
	if err != nil {
		return p, err
	}
	if err := p.saveDecision(ctx, tx, current.State); err != nil {
		return p, err
	}
	if err := p.record(ctx, tx, s.clock, event, current.State); err != nil {
		return p, err
	}
	if p.State == problemClosed {
		if err := s.publishClosedProblem(ctx, tx, p); err != nil {
			return p, err
		}
		return p, nil
	}
	if !p.requiresReversal() {
		return p, nil
	}
	err = s.movements.DispatchMovement(ctx, MovementInstruction{
		Kind: paymentReversalKind, Source: paymentcontract.Source,
		paymentReversal: &paymentReversalPosting{tx: tx, event: event, problem: p},
	})
	if err != nil {
		return p, err
	}
	if err := p.markReversed(ctx, tx); err != nil {
		return p, err
	}
	return p, p.record(ctx, tx, s.clock, event, problemVerified)
}

// SetProblemClosedPublisher publishes the closure answer to Payments once wired.
func (s *Requests) SetProblemClosedPublisher(publish func(context.Context, pgx.Tx, time.Time, PaymentProblemClosed) error) {
	s.publishProblemClosed = publish
}

func (s *Requests) publishClosedProblem(ctx context.Context, tx pgx.Tx, p problemPayment) error {
	if s.publishProblemClosed == nil {
		return nil
	}
	closed, err := BuildPaymentProblemClosed(p.payment, p.Reference, p.closedOutcome())
	if err != nil {
		return err
	}
	return s.publishProblemClosed(ctx, tx, s.clock.Now(), closed)
}

func (p problemPayment) closedOutcome() string {
	if p.reversed {
		return ProblemClosedReversed
	}
	return ProblemClosedNoReversal
}

func (p problemPayment) requiresReversal() bool {
	return p.State == problemVerified && p.SourceParty == "taxpayer" &&
		(p.Class == "dishonoured" || p.Class == "fraudulent")
}

func (p problemPayment) canClose() bool {
	return p.State == problemReversed || (p.State == problemVerified && p.Class != "written_back" && !p.requiresReversal())
}

func (p problemPayment) close(actor domain.PrincipalID, evidence string) (problemPayment, error) {
	if p.Reason == "" {
		return p, requestIssues{missingReason("Explain why the report is closed.")}
	}
	if p.AuditReferral && actor == p.DecidedBy {
		return p, domain.NewForbidden("verifier_is_closer", problemDecisionPointer, "Another officer must record the referral outcome.")
	}
	if (p.Class == "unclaimed" || p.Class == "fraudulent") && evidence == "" {
		return p, requestIssues{{Pointer: "/evidence", Reason: "evidence_required", Detail: "Supply custody evidence or the outcome of the fraud referral."}}
	}
	if p.State == problemReported {
		p.DecidedBy = actor
	} else {
		p.ClosedBy = actor
	}
	p.Evidence, p.State = evidence, problemClosed
	return p, nil
}
