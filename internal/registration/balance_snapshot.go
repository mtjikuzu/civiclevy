package registration

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	// BalanceSnapshotPath is the inbound route the simulated Accounting
	// module uses to post one registration's dated balance snapshot.
	BalanceSnapshotPath = "/api/v1/registrations/{registration_reference}/balance-snapshots"

	actionBalanceSnapshotRecorded = "balance_snapshot_recorded"
	reasonExceedsAvailable        = "exceeds_available_credit"
)

// BalanceSnapshotRequest is one dated balance snapshot from Accounting. The
// registration and tax type come from the path. Amount, kind and available
// credit are optional; when given they must agree with the components. NotYetDue
// is the assessed tax posted but not yet due and not yet settled; it is outside
// the debit until its due date and reads as zero when omitted.
type BalanceSnapshotRequest struct {
	Currency          string `json:"currency"`
	Cutoff            string `json:"cutoff"`
	SourceRevision    string `json:"source_revision"`
	Debit             string `json:"debit"`
	Credit            string `json:"credit"`
	ReservedCredit    string `json:"reserved_credit"`
	NotYetDue         string `json:"not_yet_due,omitempty"`
	ActivePlan        string `json:"active_plan,omitempty"`
	Amount            string `json:"amount,omitempty"`
	Kind              string `json:"kind,omitempty"`
	AvailableCredit   string `json:"available_credit,omitempty"`
	Unpaid            bool   `json:"unpaid,omitempty"`
	PaymentNoticeDate string `json:"payment_notice_date,omitempty"`
}

// RecordedBalanceSnapshot is a stored snapshot with its derived totals.
type RecordedBalanceSnapshot struct {
	TaxTypeBalance
	ReceivedAt time.Time `json:"received_at"`
}

type balanceSnapshotRow struct {
	RecordedBalanceSnapshot
	debit, credit, reserved, notYetDue int64
}

// RecordBalanceSnapshot stores one posted snapshot. Replaying a source
// revision with the same content returns the stored snapshot; changed content
// for that revision conflicts. Freshness is judged when a clearance reads it.
func (s *Service) RecordBalanceSnapshot(ctx context.Context, actor auth.Principal, requestID, registration string,
	req BalanceSnapshotRequest) (RecordedBalanceSnapshot, error) {
	if s.store == nil {
		return RecordedBalanceSnapshot{}, errors.New("record balance snapshot: store unavailable")
	}
	var out RecordedBalanceSnapshot
	var denied error
	err := s.store.WithTx(auth.WithPrincipal(ctx, actor), func(ctx context.Context, tx pgx.Tx) error {
		err := pgx.BeginFunc(ctx, tx, func(inner pgx.Tx) error {
			var err error
			out, err = s.recordBalanceSnapshotTx(ctx, inner, actor, requestID, registration, req)
			return err
		})
		if err == nil {
			return nil
		}
		if isRefusal(err) {
			err = refuse(refusalTargetTypeRegistration, refusalOffice(actor), unwrapRefusal(err))
		}
		return s.handleExecuteRefusal(ctx, tx, actor, requestID, actionBalanceSnapshotRecorded, err, &denied)
	})
	if err != nil {
		return RecordedBalanceSnapshot{}, err
	}
	return out, denied
}

func (s *Service) recordBalanceSnapshotTx(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID, registration string,
	req BalanceSnapshotRequest) (RecordedBalanceSnapshot, error) {
	if actor.ID == "" || !actor.HasRole(auth.RoleService) || !s.validStaffOffice(actor) {
		return RecordedBalanceSnapshot{}, domain.ErrForbidden
	}
	_, office, segment, err := snapshotScope(ctx, tx, registration)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !s.assignmentMatches(actor, office, segment)) {
		return RecordedBalanceSnapshot{}, domain.ErrNotFound
	}
	if err != nil {
		return RecordedBalanceSnapshot{}, err
	}
	var taxType string
	if err := tx.QueryRow(ctx, `SELECT type FROM type_registration WHERE reference = $1`, registration).Scan(&taxType); err != nil {
		return RecordedBalanceSnapshot{}, err
	}
	row, err := s.parseBalanceSnapshot(registration, taxType, req)
	if err != nil {
		return RecordedBalanceSnapshot{}, err
	}
	prior, err := balanceSnapshotByRevision(ctx, tx, registration, row.Currency, row.SourceRevision, s.fractionalDigits())
	switch {
	case err == nil:
		if !prior.sameContent(row) {
			return RecordedBalanceSnapshot{}, domain.NewConflict(domain.ReasonBalanceSnapshotConflict, "/source_revision", "balance snapshot for this revision differs from the recorded snapshot")
		}
		return prior.RecordedBalanceSnapshot, nil
	case !errors.Is(err, pgx.ErrNoRows):
		return RecordedBalanceSnapshot{}, err
	}
	row.ReceivedAt = s.clock.Now().UTC()
	if err := insertBalanceSnapshot(ctx, tx, row, string(actor.ID), requestID); err != nil {
		return RecordedBalanceSnapshot{}, err
	}
	if err := s.audit.Write(ctx, tx, audit.Record{
		Actor: actor.ID, Office: office, RequestID: requestID, Action: actionBalanceSnapshotRecorded,
		Target: registration, TargetKind: refusalTargetTypeRegistration, Outcome: audit.OutcomeSuccess,
		Reason: actionBalanceSnapshotRecorded, Channel: audit.ChannelService,
	}); err != nil {
		return RecordedBalanceSnapshot{}, err
	}
	return row.RecordedBalanceSnapshot, nil
}

func (s *Service) fractionalDigits() int {
	if s.pack == nil {
		return 0
	}
	return s.pack.FractionalDigits
}

// parseBalanceSnapshot validates each field and derives net and available
// amounts with the same rules a clearance applies on read.
func (s *Service) parseBalanceSnapshot(registration, taxType string, req BalanceSnapshotRequest) (balanceSnapshotRow, error) {
	issues := issueList{}
	digits := s.fractionalDigits()
	currency := strings.TrimSpace(req.Currency)
	switch {
	case currency == "":
		issues.add("/currency", reasonMissing, "currency is required")
	case currency != s.packCurrency():
		issues.add("/currency", reasonMismatch, "currency must be the pack currency")
	}
	var cutoff time.Time
	if strings.TrimSpace(req.Cutoff) == "" {
		issues.add("/cutoff", reasonMissing, "cutoff is required")
	} else if parsed, err := time.Parse(time.RFC3339Nano, req.Cutoff); err != nil {
		issues.add("/cutoff", reasonInvalidValue, "cutoff must be an RFC 3339 instant")
	} else {
		cutoff = parsed.UTC()
	}
	if strings.TrimSpace(req.SourceRevision) == "" {
		issues.add("/source_revision", reasonMissing, "source revision is required")
	}
	money := func(pointer, text string) int64 {
		if strings.TrimSpace(text) == "" {
			issues.add(pointer, reasonMissing, "amount is required")
			return 0
		}
		_, minor, err := domain.ParseMoneyInput(text, digits)
		if err != nil {
			issues.add(pointer, reasonInvalidValue, "amount must be a nonnegative decimal at the pack scale")
		}
		return minor
	}
	row := balanceSnapshotRow{debit: money("/debit", req.Debit), credit: money("/credit", req.Credit), reserved: money("/reserved_credit", req.ReservedCredit)}
	if strings.TrimSpace(req.NotYetDue) != "" {
		row.notYetDue = money("/not_yet_due", req.NotYetDue)
	}
	if req.PaymentNoticeDate != "" && !validDay(req.PaymentNoticeDate) {
		issues.add("/payment_notice_date", reasonInvalidDate, "payment notice date must be YYYY-MM-DD")
	}
	if len(issues) > 0 {
		return balanceSnapshotRow{}, validationError(issues)
	}
	q := BalanceQuery{Registration: registration, TaxType: taxType, Currency: currency, Cutoff: cutoff, FractionalDigits: digits}
	return q.derive(row, req)
}

// derive fills a snapshot's derived totals from its components and refuses a
// reservation above the spendable credit or declared totals that disagree.
func (q BalanceQuery) derive(row balanceSnapshotRow, req BalanceSnapshotRequest) (balanceSnapshotRow, error) {
	issues := issueList{}
	if row.reserved > max(row.credit-row.debit, 0) {
		issues.add("/reserved_credit", reasonExceedsAvailable, "reserved credit exceeds the spendable credit")
	}
	row.TaxTypeBalance = q.stored(row.debit, row.credit, row.reserved, row.notYetDue)
	row.ActivePlan, row.Unpaid, row.PaymentNoticeDate = strings.TrimSpace(req.ActivePlan), req.Unpaid, req.PaymentNoticeDate
	row.SourceRevision = strings.TrimSpace(req.SourceRevision)
	for _, declared := range []struct{ pointer, given, derived string }{
		{"/amount", req.Amount, row.Amount}, {"/available_credit", req.AvailableCredit, row.AvailableCredit},
	} {
		if declared.given != "" && !q.matches(declared.given, mustMinor(declared.derived, q.FractionalDigits)) {
			issues.add(declared.pointer, reasonMismatch, "declared total does not match the components")
		}
	}
	if req.Kind != "" && req.Kind != row.Kind {
		issues.add("/kind", reasonMismatch, "declared side does not match the components")
	}
	if len(issues) > 0 {
		return balanceSnapshotRow{}, validationError(issues)
	}
	return row, nil
}

func mustMinor(text string, digits int) int64 {
	_, minor, _ := domain.ParseMoneyInput(text, digits)
	return minor
}

// stored formats stored minor components as a snapshot with derived totals.
func (q BalanceQuery) stored(debit, credit, reserved, notYetDue int64) TaxTypeBalance {
	net := debit - credit
	kind := BalanceKindNone
	if net > 0 {
		kind = BalanceKindDebit
	} else if net < 0 {
		kind = BalanceKindCredit
	}
	return TaxTypeBalance{
		Registration: q.Registration, TaxType: q.TaxType, Currency: q.Currency, Cutoff: q.Cutoff,
		Debit: q.decimal(debit), Credit: q.decimal(credit), ReservedCredit: q.decimal(reserved),
		Amount: q.decimal(max(net, -net)), Kind: kind, AvailableCredit: q.decimal(max(max(-net, 0)-reserved, 0)),
		NotYetDue: q.decimal(notYetDue),
	}
}

func (r balanceSnapshotRow) sameContent(other balanceSnapshotRow) bool {
	return r.TaxType == other.TaxType && r.Cutoff.Equal(other.Cutoff) &&
		r.debit == other.debit && r.credit == other.credit && r.reserved == other.reserved && r.notYetDue == other.notYetDue &&
		r.ActivePlan == other.ActivePlan && r.Unpaid == other.Unpaid && r.PaymentNoticeDate == other.PaymentNoticeDate
}

const balanceSnapshotColumns = `tax_type, cutoff, source_revision, debit_minor, credit_minor, reserved_credit_minor, not_yet_due_minor,
	active_plan, unpaid, COALESCE(to_char(payment_notice_date, 'YYYY-MM-DD'), ''), received_at`

func scanBalanceSnapshot(row pgx.Row, registration, currency string, digits int) (balanceSnapshotRow, error) {
	var out balanceSnapshotRow
	var taxType, revision, plan, notice string
	var cutoff, received time.Time
	var unpaid bool
	if err := row.Scan(&taxType, &cutoff, &revision, &out.debit, &out.credit, &out.reserved, &out.notYetDue, &plan, &unpaid, &notice, &received); err != nil {
		return balanceSnapshotRow{}, err
	}
	q := BalanceQuery{Registration: registration, TaxType: taxType, Currency: currency, Cutoff: cutoff.UTC(), FractionalDigits: digits}
	out.TaxTypeBalance = q.stored(out.debit, out.credit, out.reserved, out.notYetDue)
	out.SourceRevision, out.ActivePlan, out.Unpaid, out.PaymentNoticeDate = revision, plan, unpaid, notice
	out.ReceivedAt = received.UTC()
	return out, nil
}

func latestBalanceSnapshot(ctx context.Context, db store.DBTX, registration, currency string, digits int) (balanceSnapshotRow, error) {
	return scanBalanceSnapshot(db.QueryRow(ctx, `SELECT `+balanceSnapshotColumns+`
		FROM registration_balance_snapshot WHERE registration = $1 AND currency = $2
		ORDER BY id DESC LIMIT 1`, registration, currency), registration, currency, digits)
}

func balanceSnapshotByRevision(ctx context.Context, db store.DBTX, registration, currency, revision string, digits int) (balanceSnapshotRow, error) {
	return scanBalanceSnapshot(db.QueryRow(ctx, `SELECT `+balanceSnapshotColumns+`
		FROM registration_balance_snapshot WHERE registration = $1 AND currency = $2 AND source_revision = $3`,
		registration, currency, revision), registration, currency, digits)
}

func insertBalanceSnapshot(ctx context.Context, tx pgx.Tx, row balanceSnapshotRow, actor, requestID string) error {
	var notice *string
	if row.PaymentNoticeDate != "" {
		notice = &row.PaymentNoticeDate
	}
	_, err := tx.Exec(ctx, `INSERT INTO registration_balance_snapshot
		(registration, tax_type, currency, cutoff, source_revision, debit_minor, credit_minor, reserved_credit_minor,
		 not_yet_due_minor, active_plan, unpaid, payment_notice_date, actor, request_id, received_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12::date, $13, $14, $15)`,
		row.Registration, row.TaxType, row.Currency, row.Cutoff, row.SourceRevision, row.debit, row.credit, row.reserved,
		row.notYetDue, row.ActivePlan, row.Unpaid, notice, actor, requestID, row.ReceivedAt)
	return err
}

func (h handler) handleBalanceSnapshot(w http.ResponseWriter, r *http.Request) {
	preventResponseStorage(w)
	if rejectUnexpectedQuery(w, r) {
		return
	}
	actor, req, ok := decodeAction[BalanceSnapshotRequest](w, r)
	if !ok {
		return
	}
	out, err := h.svc.RecordBalanceSnapshot(r.Context(), actor, api.RequestID(r.Context()), r.PathValue("registration_reference"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, out)
}

const reasonClearanceBlocked = "clearance_blocked"

// clearanceBlockedFields names each blocking gate of a refused suspension or
// closure, as kind:reason, so the refusal shows why it was blocked.
func clearanceBlockedFields(err error) ([]api.FieldError, bool) {
	var blocking []string
	var closure *DeregistrationClearanceBlockedError
	var suspension *SuspensionBlockedError
	switch {
	case errors.As(err, &closure):
		blocking = closure.Blocking
	case errors.As(err, &suspension):
		blocking = suspension.Blocking
	default:
		return nil, false
	}
	fields := make([]api.FieldError, 0, len(blocking))
	for _, gate := range slices.Sorted(slices.Values(blocking)) {
		fields = append(fields, api.FieldError{Pointer: pointerClearance, Reason: reasonClearanceBlocked, Detail: gate})
	}
	return fields, true
}
