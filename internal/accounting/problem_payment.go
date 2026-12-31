package accounting

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

const (
	problemKind               = "problem_payment"
	problemDecisionPointer    = "/decision"
	problemReported           = "reported"
	problemVerified           = "verified"
	problemReversed           = "reversed"
	problemClosed             = "closed"
	statementLineReferenceKey = "statement_line_reference"
	systemProblemVerifier     = domain.PrincipalID(accountingSource)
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
	// statementLineReference is the bank evidence that supports the report.
	statementLineReference string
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
	basis, metadata := p.Receipt, map[string]any(nil)
	if p.statementLineReference != "" {
		basis = p.statementLineReference
		metadata = map[string]any{statementLineReferenceKey: p.statementLineReference}
	}
	return audit.NewWriter(c).WriteLocalHistory(ctx, tx, audit.HistoryRecord{
		TargetKind: problemKind, Target: p.Reference, PreviousRevision: p.Revision - 1, TargetRevision: p.Revision,
		PreviousState: previous, NextState: p.State, Action: problemKind + "_" + p.State,
		Actor: event.Actor, Office: event.Office, Channel: event.Channel, CorrelationReference: event.Correlation,
		BasisReference: basis, Reason: p.Reason, Outcome: audit.OutcomeSuccess, Metadata: metadata,
	})
}

func openProblem(ctx context.Context, tx pgx.Tx, c clock.Clock, event audit.Event, r problemReceipt,
	report paymentcontract.Problem, lineReference string,
) (problemPayment, bool, error) {
	p := problemPayment{Problem: report, Receipt: r.reference, payment: r.payment, ReportedBy: event.Actor}
	p.statementLineReference = lineReference
	if r.reversed {
		return p, false, alreadyReversed()
	}
	created, err := p.insert(ctx, tx, r.id)
	if err != nil || !created {
		return p, false, err
	}
	return p, true, p.record(ctx, tx, c, event, "")
}

// ProblemReceiver consumes validated Payments reports. A bank-evidenced return
// verifies and reverses itself when the pack enables bank return verification.
type ProblemReceiver struct {
	Store          *Store
	Pack           *countrypack.Pack
	Movements      *Service
	Clock          clock.Clock
	PublishApplied publishInstructionApplied
}

// NewProblemReceiver builds a receiver with the reversal movements it needs to
// verify a bank-evidenced return without an officer.
func NewProblemReceiver(st *Store, pack *countrypack.Pack, c clock.Clock,
	publish func(context.Context, pgx.Tx, time.Time, InstructionApplied) error,
) (ProblemReceiver, error) {
	if st == nil || pack == nil || c == nil {
		return ProblemReceiver{}, domain.ErrUnavailable
	}
	requests := NewRequests(st, pack, c)
	movements, err := requests.officerService()
	if err != nil {
		return ProblemReceiver{}, err
	}
	requests.movements = movements
	return ProblemReceiver{Store: st, Pack: pack, Movements: movements, Clock: c,
		PublishApplied: publishInstructionApplied(publish)}, nil
}

type problemEvidenceLine struct {
	bankAccount  string
	amountMinor  int64
	returnReason string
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
		return s.receiveInTx(ctx, tx, id, event, in)
	})
}

func (s ProblemReceiver) receiveInTx(ctx context.Context, tx pgx.Tx, id string,
	event audit.Event, in *paymentcontract.PaymentProblemReported,
) error {
	r, err := receiptForEvidence(ctx, tx, in.PaymentReference)
	if err != nil {
		return err
	}
	if r.reversed {
		handled, err := evidenceProblemExists(ctx, tx, r.id, in.Class, in.SourceParty)
		if err != nil || handled {
			return err
		}
	}
	p, created, err := openProblem(ctx, tx, s.Clock, event, r, in.Problem, in.StatementLineReference)
	if err != nil || !created {
		return err
	}
	p, err = s.verifyReturn(ctx, tx, id, p, r, in)
	if err != nil {
		return err
	}
	applied, err := BuildInstructionApplied(paymentcontract.ActionPaymentProblemReported,
		p.Reference, in.PaymentReference)
	if err != nil {
		return err
	}
	return s.PublishApplied(ctx, tx, s.Clock.Now(), applied)
}

func (s ProblemReceiver) verifyReturn(ctx context.Context, tx pgx.Tx, id string,
	p problemPayment, r problemReceipt, in *paymentcontract.PaymentProblemReported,
) (problemPayment, error) {
	verified, err := s.returnVerifies(ctx, tx, r, in)
	if err != nil || !verified {
		return p, err
	}
	verifyEvent := audit.Event{Actor: systemProblemVerifier, Channel: audit.ChannelService,
		Correlation: id, Purpose: "bank_return_verified"}
	return s.verifyAndReverse(ctx, tx, p, verifyEvent)
}

func (s ProblemReceiver) returnVerifies(ctx context.Context, tx pgx.Tx,
	r problemReceipt, in *paymentcontract.PaymentProblemReported,
) (bool, error) {
	if !returnReportEligible(s.Pack, in) {
		return false, nil
	}
	line, found, err := statementLineForReturn(ctx, tx, in.StatementLineReference)
	if err != nil || !found {
		return false, err
	}
	expected, err := receiptEvidenceAmount(ctx, tx, r)
	if err != nil {
		return false, err
	}
	return returnLineVerifies(r.bankAccount, expected, line), nil
}

func returnReportEligible(pack *countrypack.Pack, in *paymentcontract.PaymentProblemReported) bool {
	return pack != nil && pack.Accounting.BankReconciliation.BankReturnVerifies &&
		in.SchemaVersion >= 2 && strings.TrimSpace(in.StatementLineReference) != "" &&
		in.Class == "dishonoured" && in.SourceParty == "taxpayer"
}

func parseStatementLineReference(raw string) (int64, bool) {
	id, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

func statementLineForReturn(ctx context.Context, tx pgx.Tx, reference string) (problemEvidenceLine, bool, error) {
	id, ok := parseStatementLineReference(reference)
	if !ok {
		return problemEvidenceLine{}, false, nil
	}
	var line problemEvidenceLine
	err := tx.QueryRow(ctx, `SELECT bank_account, amount_minor, return_reason_code
		FROM bank_statement_line WHERE id=$1`, id).
		Scan(&line.bankAccount, &line.amountMinor, &line.returnReason)
	if errors.Is(err, pgx.ErrNoRows) {
		return line, false, nil
	}
	return line, err == nil, err
}

func returnLineVerifies(bankAccount string, expected int64, line problemEvidenceLine) bool {
	return line.bankAccount == bankAccount && line.amountMinor < 0 &&
		strings.TrimSpace(line.returnReason) != "" && -line.amountMinor == expected
}

func receiptEvidenceAmount(ctx context.Context, tx pgx.Tx, r problemReceipt) (int64, error) {
	var bankReference string
	err := tx.QueryRow(ctx, `SELECT coalesce(cr.bank_reference,'')
		FROM ledger_line l
		JOIN receipt ref ON ref.entry_id=l.entry_id
		LEFT JOIN cash_reference cr ON cr.line_id=l.id
		WHERE ref.id=$1 AND l.side='debit' AND l.bank_account=$2
		ORDER BY l.id LIMIT 1`, r.id, r.bankAccount).Scan(&bankReference)
	if errors.Is(err, pgx.ErrNoRows) {
		return r.amountMinor, nil
	}
	if err != nil {
		return 0, err
	}
	if bankReference == "" {
		return r.amountMinor, nil
	}
	var total int64
	err = tx.QueryRow(ctx, `SELECT coalesce(sum(amount_minor),0)::bigint FROM (
		SELECT DISTINCT r2.id, r2.amount_minor
		FROM receipt r2
		JOIN ledger_line l2 ON l2.entry_id=r2.entry_id AND l2.side='debit' AND l2.bank_account=$2
		JOIN cash_reference cr2 ON cr2.line_id=l2.id
		WHERE cr2.bank_reference=$1
	) shared`, bankReference, r.bankAccount).Scan(&total)
	return total, err
}

func (s ProblemReceiver) verifyAndReverse(ctx context.Context, tx pgx.Tx,
	p problemPayment, event audit.Event,
) (problemPayment, error) {
	if s.Movements == nil {
		return p, domain.ErrUnavailable
	}
	p.DecidedBy, p.State = systemProblemVerifier, problemVerified
	if err := p.saveDecision(ctx, tx, problemReported); err != nil {
		return p, err
	}
	if err := p.record(ctx, tx, s.Clock, event, problemReported); err != nil {
		return p, err
	}
	err := s.Movements.DispatchMovement(ctx, MovementInstruction{
		Kind: paymentReversalKind, Source: paymentcontract.Source,
		paymentReversal: &paymentReversalPosting{tx: tx, event: event, problem: p},
	})
	if err != nil {
		return p, err
	}
	if err := p.markReversed(ctx, tx); err != nil {
		return p, err
	}
	return p, p.record(ctx, tx, s.Clock, event, problemVerified)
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
	p, _, err := openProblem(ctx, tx, s.clock, event, r, in.report, "")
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
