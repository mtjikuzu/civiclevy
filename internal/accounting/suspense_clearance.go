package accounting

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	suspenseClearanceKind = "suspense_clearance"
	clearancePendingState = "clearance_pending"
	suspenseClearedState  = "cleared"
	suspenseUnallocated   = "unallocated"

	clearanceRequestedAction = "suspense_clearance_requested"
	clearanceReleasedAction  = "suspense_clearance_released"
	receiptAppliedAction     = "receipt_applied"
	itemClearedAction        = "suspense_cleared"
	suspenseStatePointer     = "/state"
	receiptTargetKind        = "receipt"
)

// SuspenseClearancesPath saves a clearance draft for one suspense item.
const SuspenseClearancesPath = SuspenseItemPath + "/clearances"

// SuspenseCleared reports a suspense item cleared to a taxpayer account.
type SuspenseCleared struct {
	PaymentReply
	SuspenseReference string `json:"suspense_reference"`
	AccountReference  string `json:"account_reference"`
	JournalReference  string `json:"journal_reference"`
}

type suspenseClearance struct {
	Suspense string `json:"suspense_reference"`
	Account  string `json:"account_reference"`
}

type suspensePosting struct {
	service *Service
	tx      pgx.Tx
	action  RequestAction
	payload suspenseClearance
}

type suspenseItemRow struct {
	id        int64
	reference string
	receiptID int64
	amount    int64
	valueOn   string
	state     string
	revision  int
}

type suspenseAccount struct {
	id                  int64
	reference, taxpayer string
	taxType             string
}

type clearanceCompletion struct {
	item             suspenseItemRow
	acct             suspenseAccount
	creditID         int64
	receiptReference string
	receiptRevision  int
	clearedRevision  int
}

func accountUnknownIssue() error {
	return requestIssues{{Pointer: "/account_reference", Reason: "account_unknown", Detail: "Choose an existing taxpayer account in your office."}}
}

func suspenseNotUnallocated() error {
	return domain.NewConflict(domain.ReasonSuspenseNotUnallocated, suspenseStatePointer, "Only an unallocated suspense item can be cleared.")
}

func loadSuspenseForClearance(ctx context.Context, tx pgx.Tx, ref string, lock bool) (suspenseItemRow, error) {
	var item suspenseItemRow
	query := `SELECT id, suspense_reference, receipt_id, amount_minor, value_on::text, state, revision
		FROM suspense_item WHERE suspense_reference=$1`
	if lock {
		query += ` FOR UPDATE`
	}
	err := tx.QueryRow(ctx, query, ref).Scan(&item.id, &item.reference, &item.receiptID, &item.amount,
		&item.valueOn, &item.state, &item.revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return item, domain.ErrNotFound
	}
	return item, err
}

func (s *Requests) findSuspenseAccount(ctx context.Context, tx pgx.Tx, ref string, office auth.Office) (suspenseAccount, bool, error) {
	var a suspenseAccount
	if ref == "" {
		return a, false, nil
	}
	err := tx.QueryRow(ctx, `SELECT a.id,a.account_reference,a.taxpayer_reference,a.tax_type
		FROM taxpayer_account a
		JOIN registration_view v USING(registration_reference,taxpayer_reference,tax_type)
		WHERE a.account_reference=$1 AND a.currency=$2 AND v.office=$3 FOR SHARE OF v`,
		ref, s.pack.Currency, office).Scan(&a.id, &a.reference, &a.taxpayer, &a.taxType)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, false, nil
	}
	if err != nil {
		return a, false, err
	}
	return a, true, nil
}

func (s *Requests) suspenseAccount(ctx context.Context, tx pgx.Tx, ref string, office auth.Office) (suspenseAccount, error) {
	a, ok, err := s.findSuspenseAccount(ctx, tx, ref, office)
	if err != nil {
		return a, err
	}
	if !ok {
		return a, accountUnknownIssue()
	}
	return a, nil
}

func (s *Requests) suspenseClearanceHTTP(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Account   string `json:"account_reference"`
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
	actor, _ := auth.PrincipalFrom(r.Context())
	c := routeChange(r, actor, suspenseClearanceKind)
	c.reference, c.revision = body.Reference, body.Revision
	result, err := s.suspenseClearances.save(r.Context(), c, Draft[suspenseClearance]{
		Payload: suspenseClearance{Suspense: c.suspense, Account: body.Account},
	})
	result.Payload = nil
	writeRequestResult(w, r, result, err)
}

func (s *Requests) suspenseClearanceDraft(ctx context.Context, tx pgx.Tx, c *requestChange) (Request, error) {
	var payload suspenseClearance
	if c.payload != nil {
		if err := json.Unmarshal(c.payload, &payload); err != nil {
			return Request{}, err
		}
	}
	payload.Suspense = c.suspense
	item, err := loadSuspenseForClearance(ctx, tx, payload.Suspense, false)
	if err != nil {
		return Request{}, err
	}
	if c.payload == nil {
		return Request{Kind: suspenseClearanceKind}, nil
	}
	var taxpayer string
	acct, ok, err := s.findSuspenseAccount(ctx, tx, payload.Account, c.actor.Office)
	if err != nil {
		return Request{}, err
	}
	if ok {
		taxpayer = acct.taxpayer
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return Request{}, err
	}
	c.payload, c.amount = raw, item.amount
	current := Request{Kind: suspenseClearanceKind, Taxpayer: taxpayer}
	if c.reference == "" {
		return current, nil
	}
	r, err := s.getRequest(ctx, tx, c.actor, c.reference, makeRequest)
	if err != nil {
		return Request{}, err
	}
	var saved suspenseClearance
	if r.Kind != suspenseClearanceKind || json.Unmarshal(r.Payload, &saved) != nil || saved.Suspense != payload.Suspense {
		return Request{}, domain.ErrNotFound
	}
	return r, nil
}

func clearanceItemGuard(item suspenseItemRow, requestState string) error {
	if item.state == suspenseUnallocated {
		return nil
	}
	if item.state == clearancePendingState && requestState == sentBackState {
		return nil
	}
	return suspenseNotUnallocated()
}

func (s *Requests) validateSuspenseClearance(ctx context.Context, tx pgx.Tx, action RequestAction, c suspenseClearance) error {
	item, err := loadSuspenseForClearance(ctx, tx, c.Suspense, true)
	if err != nil {
		return err
	}
	if _, err := s.suspenseAccount(ctx, tx, c.Account, action.Actor.Office); err != nil {
		return err
	}
	if !s.matchesAmount(item.amount, action.Request.Amount) {
		return requestIssues{{Pointer: amountPointer, Reason: string(domain.CodeInvalid), Detail: "The clearance amount must match the suspense item."}}
	}
	return clearanceItemGuard(item, action.Request.State)
}

func (s *Requests) submitSuspenseClearance(ctx context.Context, tx pgx.Tx, action RequestAction, c suspenseClearance) error {
	acct, err := s.suspenseAccount(ctx, tx, c.Account, action.Actor.Office)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE request SET taxpayer_reference=$2 WHERE id=$1`, action.Request.ID, acct.taxpayer); err != nil {
		return err
	}
	item, err := loadSuspenseForClearance(ctx, tx, c.Suspense, true)
	if err != nil {
		return err
	}
	if err := clearanceItemGuard(item, action.Request.State); err != nil {
		return err
	}
	if item.state == clearancePendingState {
		return nil
	}
	var revision int
	err = tx.QueryRow(ctx, `UPDATE suspense_item SET state=$2, revision=revision+1
		WHERE id=$1 AND state=$3 RETURNING revision`, item.id, clearancePendingState, suspenseUnallocated).Scan(&revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return suspenseNotUnallocated()
	}
	if err != nil {
		return err
	}
	return audit.NewWriter(s.clock).WriteLocalHistory(ctx, tx, audit.HistoryRecord{
		Target: item.reference, TargetKind: suspenseKind, Action: clearanceRequestedAction,
		PreviousRevision: item.revision, TargetRevision: revision,
		PreviousState: suspenseUnallocated, NextState: clearancePendingState,
		Actor: action.Actor.ID, Office: string(action.Actor.Office), Channel: requestChannel(action.Actor),
		CorrelationReference: action.Correlation, BasisReference: action.Request.Reference,
		Outcome: audit.OutcomeSuccess,
	})
}

func (s *Requests) releaseSuspenseClearance(ctx context.Context, tx pgx.Tx, action RequestAction, c suspenseClearance) error {
	item, err := loadSuspenseForClearance(ctx, tx, c.Suspense, true)
	if errors.Is(err, domain.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if item.state != clearancePendingState {
		return nil
	}
	var revision int
	err = tx.QueryRow(ctx, `UPDATE suspense_item SET state=$2, revision=revision+1
		WHERE id=$1 AND state=$3 RETURNING revision`, item.id, suspenseUnallocated, clearancePendingState).Scan(&revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return audit.NewWriter(s.clock).WriteLocalHistory(ctx, tx, audit.HistoryRecord{
		Target: item.reference, TargetKind: suspenseKind, Action: clearanceReleasedAction,
		PreviousRevision: item.revision, TargetRevision: revision,
		PreviousState: clearancePendingState, NextState: suspenseUnallocated,
		Actor: action.Actor.ID, Office: string(action.Actor.Office), Channel: requestChannel(action.Actor),
		CorrelationReference: action.Correlation, BasisReference: action.Request.Reference,
		Outcome: audit.OutcomeSuccess,
	})
}

func (s *Service) postSuspenseClearance(ctx context.Context, tx pgx.Tx, action RequestAction, c suspenseClearance) error {
	return s.DispatchMovement(ctx, MovementInstruction{Kind: suspenseClearanceKind, Source: accountingSource,
		suspense: &suspensePosting{service: s, tx: tx, action: action, payload: c}})
}

func (s *Requests) validateClearancePost(ctx context.Context, tx pgx.Tx, action RequestAction, payload suspenseClearance) (suspenseItemRow, suspenseAccount, error) {
	item, err := loadSuspenseForClearance(ctx, tx, payload.Suspense, true)
	if err != nil {
		return item, suspenseAccount{}, err
	}
	if item.state != clearancePendingState {
		return item, suspenseAccount{}, suspenseNotUnallocated()
	}
	acct, err := s.suspenseAccount(ctx, tx, payload.Account, action.Actor.Office)
	if err != nil {
		return item, acct, err
	}
	if action.Request.Taxpayer != "" && action.Request.Taxpayer != acct.taxpayer {
		return item, acct, accountUnknownIssue()
	}
	if !s.matchesAmount(item.amount, action.Request.Amount) {
		return item, acct, requestIssues{{Pointer: amountPointer, Reason: string(domain.CodeInvalid), Detail: "The clearance amount must match the suspense item."}}
	}
	return item, acct, nil
}

func loadSuspenseReceipt(ctx context.Context, tx pgx.Tx, receiptID int64) (string, int, error) {
	var reference string
	var revision int
	err := tx.QueryRow(ctx, `SELECT receipt_reference, revision FROM receipt
		WHERE id=$1 AND state='suspense' AND credit_id IS NULL FOR UPDATE`,
		receiptID).Scan(&reference, &revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", 0, domain.NewConflict(domain.ReasonInvalidState, suspenseStatePointer, "The suspense receipt is no longer held.")
	}
	return reference, revision, err
}

func (s *Requests) applySuspenseClearance(ctx context.Context, in MovementInstruction) error {
	post := in.suspense
	if post == nil {
		return domain.ErrMalformedPayload
	}
	tx, action, payload := post.tx, post.action, post.payload
	item, acct, err := s.validateClearancePost(ctx, tx, action, payload)
	if err != nil {
		return err
	}
	receiptReference, receiptRevision, err := loadSuspenseReceipt(ctx, tx, item.receiptID)
	if err != nil {
		return err
	}
	var creditID int64
	err = tx.QueryRow(ctx, `INSERT INTO credit (account_id, origin, origin_reference, effective_on)
		VALUES ($1,'suspense_clearance',$2,$3::text::date) RETURNING id`,
		acct.id, item.reference, item.valueOn).Scan(&creditID)
	if err != nil {
		return err
	}
	amount, err := domain.NewMoney(s.pack.Currency, s.pack.FractionalDigits, item.amount)
	if err != nil {
		return err
	}
	request := action.Request
	entry := postingEntry{
		MovementInstruction: in,
		BusinessReference:   request.Reference,
		EffectiveOn:         item.valueOn,
		Parts: []postingPart{{
			Amount: amount, TaxType: acct.taxType,
			Credit: postingTarget{AccountID: acct.id, CreditID: creditID},
		}},
	}
	poster := journalPoster{service: post.service, pack: s.pack, clock: clock.NewFixedClock(s.clock.Now())}
	j, err := poster.postJournal(ctx, tx, journalRequest{
		Actor: action.Actor.ID, Office: string(action.Actor.Office), Correlation: action.Correlation,
		Voucher: request.VoucherNumber, Entries: []postingEntry{entry}, AllocateCredits: true,
	})
	if err != nil {
		return err
	}
	return s.finishSuspenseClearance(ctx, tx, j, action, clearanceCompletion{
		item: item, acct: acct, creditID: creditID,
		receiptReference: receiptReference, receiptRevision: receiptRevision,
	})
}

func (s *Requests) finishSuspenseClearance(ctx context.Context, tx pgx.Tx, j postedJournal, action RequestAction, done clearanceCompletion) error {
	tag, err := tx.Exec(ctx, `UPDATE receipt SET state='applied', credit_id=$2, revision=revision+1
		WHERE id=$1 AND state='suspense' AND credit_id IS NULL`, done.item.receiptID, done.creditID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return domain.NewConflict(domain.ReasonInvalidState, suspenseStatePointer, "The suspense receipt is no longer held.")
	}
	err = tx.QueryRow(ctx, `UPDATE suspense_item SET state=$2, revision=revision+1
		WHERE id=$1 AND state=$3 RETURNING revision`, done.item.id, suspenseClearedState, clearancePendingState).Scan(&done.clearedRevision)
	if errors.Is(err, pgx.ErrNoRows) {
		return suspenseNotUnallocated()
	}
	if err != nil {
		return err
	}
	if err := s.recordSuspenseClearanceHistory(ctx, tx, j, action, done); err != nil {
		return err
	}
	if err := s.queueSuspenseRecalculation(ctx, tx, j, done.item.valueOn); err != nil {
		return err
	}
	if err := s.publishSuspenseCleared(ctx, tx, j, done.item, done.acct, done.clearedRevision); err != nil {
		return err
	}
	return publishPaymentAllocated(ctx, tx, j, done.creditID, s.pack)
}

func (s *Requests) recordSuspenseClearanceHistory(ctx context.Context, tx pgx.Tx, j postedJournal, action RequestAction, done clearanceCompletion) error {
	writer := audit.NewWriter(clock.NewFixedClock(j.RecordedAt))
	if err := writer.WriteLocalHistory(ctx, tx, audit.HistoryRecord{
		Target: done.receiptReference, TargetKind: receiptTargetKind, Action: receiptAppliedAction,
		PreviousRevision: done.receiptRevision, TargetRevision: done.receiptRevision + 1,
		PreviousState: "suspense", NextState: receiptApplied,
		Actor: action.Actor.ID, Office: string(action.Actor.Office), Channel: requestChannel(action.Actor),
		CorrelationReference: action.Correlation, BasisReference: j.Reference, Outcome: audit.OutcomeSuccess,
	}); err != nil {
		return err
	}
	return writer.WriteLocalHistory(ctx, tx, audit.HistoryRecord{
		Target: done.item.reference, TargetKind: suspenseKind, Action: itemClearedAction,
		PreviousRevision: done.item.revision, TargetRevision: done.clearedRevision,
		PreviousState: clearancePendingState, NextState: suspenseClearedState,
		Actor: action.Actor.ID, Office: string(action.Actor.Office), Channel: requestChannel(action.Actor),
		CorrelationReference: action.Correlation, BasisReference: j.Reference, Outcome: audit.OutcomeSuccess,
	})
}

func (s *Requests) queueSuspenseRecalculation(ctx context.Context, tx pgx.Tx, j postedJournal, fromDay string) error {
	_, err := tx.Exec(ctx, `INSERT INTO recalculation (liability_id, from_day, cause, queued_at)
		SELECT DISTINCT a.liability_id, $2::text::date, 'suspense_clearance', $3::timestamptz
		FROM allocation a JOIN ledger_entry e ON e.id=a.entry_id
		WHERE e.journal_id=$1
		  AND EXISTS (SELECT FROM charge c WHERE c.liability_id=a.liability_id AND c.covers_to >= $2::text::date)
		  AND NOT EXISTS (SELECT FROM recalculation r WHERE r.liability_id=a.liability_id AND r.done_at IS NULL)`,
		j.ID, fromDay, j.RecordedAt)
	return err
}

func (s *Requests) publishSuspenseCleared(ctx context.Context, tx pgx.Tx, j postedJournal, item suspenseItemRow, acct suspenseAccount, revision int) error {
	var sequence int
	if err := tx.QueryRow(ctx, `SELECT nextval('outbox_sequence_seq')`).Scan(&sequence); err != nil {
		return err
	}
	data := SuspenseCleared{
		PaymentReply:      PaymentReply{PayloadSchema: domain.VersionOne("SuspenseCleared")},
		SuspenseReference: item.reference,
		AccountReference:  acct.reference,
		JournalReference:  j.Reference,
	}
	return appendPostingEvents(ctx, tx, []accountingEvent[SuspenseCleared]{{
		SpecVersion: cloudEventsVersion, Source: accountingSource,
		Type: "io.civiclevy.accounting.suspense_cleared",
		ID:   "suspense-cleared:" + item.reference, Subject: item.reference,
		Revision: revision, Sequence: sequence, Time: j.RecordedAt, Data: data,
	}})
}
