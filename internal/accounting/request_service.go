package accounting

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const voucherNumberKey = "voucher_number"

func (s *Requests) authorize(p auth.Principal, permission string) error {
	if p.ID == "" || !hasAccountRole(p, s.pack.Permissions[permission]) {
		return domain.NewForbidden(domain.ReasonRoleMissing, "/roles", "An accounting role is required.")
	}
	if p.Office == "" || !p.OfficeScoped(p.Office) {
		return domain.ErrNotFound
	}
	return nil
}

func requestChannel(p auth.Principal) string {
	if p.HasRole(auth.RoleApplicant) {
		return audit.ChannelSelfService
	}
	return audit.ChannelStaff
}

func requestEvent(p auth.Principal, correlation, purpose string) audit.Event {
	return audit.Event{Actor: p.ID, Office: string(p.Office), Correlation: correlation, Channel: requestChannel(p),
		Target: requestTarget, TargetKind: requestTarget, Purpose: purpose, Reason: purpose}
}

func (s *Requests) read(ctx context.Context, p auth.Principal, correlation, ref string, before int64) (any, error) {
	purpose := audit.PurposeReadDetail
	if ref == "" {
		purpose = audit.PurposeReadSearch
	}
	event := requestEvent(p, correlation, purpose)
	var result any
	var denied error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		result, denied = s.lookup(ctx, tx, p, ref, before)
		if denied != nil {
			de, ok := errors.AsType[*domain.Error](denied)
			if !ok {
				return denied
			}
			event.Reason = string(de.Reason())
			return audit.NewWriter(s.clock).RecordReadDenied(ctx, tx, event)
		}
		if ref != "" {
			event.Target = ref
		}
		return audit.NewWriter(s.clock).RecordRead(ctx, tx, event)
	})
	if err != nil {
		return nil, err
	}
	return result, denied
}

func (s *Requests) lookup(ctx context.Context, tx pgx.Tx, p auth.Principal, ref string, before int64) (any, error) {
	if err := s.authorize(p, readAccount); err != nil {
		return nil, err
	}
	if ref == "" {
		return s.work(ctx, tx, p, before)
	}
	return s.getRequest(ctx, tx, p, ref, readAccount)
}

// A keyed response can be returned without running change. Check the actor's
// current role and office before allowing the middleware to replay it.
func (s *Requests) checkReplayAccess(ctx context.Context, c requestChange) error {
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		r, err := s.forChange(ctx, tx, &c)
		if err != nil || c.next != approveRequest {
			return err
		}
		votes, err := requestVotes(ctx, tx, r.ID)
		if err != nil {
			return err
		}
		for _, v := range votes {
			if v.Actor == c.actor.ID && !s.canSign(c.actor, v.Level) {
				return missingLevel()
			}
		}
		return nil
	})
	if err != nil {
		return s.refuse(ctx, c, err)
	}
	return nil
}

// Refusals are recorded after rollback so even a failing kind validator
// cannot leave partial changes in the request transaction.
func (s *Requests) change(ctx context.Context, c requestChange) (Request, error) {
	var result Request
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		current, err := s.forChange(ctx, tx, &c)
		if err != nil {
			return err
		}
		if c.next == approveRequest {
			result, err = s.decide(ctx, tx, current, c)
			return err
		}
		if current.ID != 0 && !current.editable() {
			return domain.NewConflict(domain.ReasonInvalidState, "/state", "Only a draft or returned request can be changed.")
		}
		if _, err := adjustmentPeriod(ctx, tx, c.yearEnd); err != nil {
			return err
		}
		if current.State == sentBackState && c.next == draftState {
			c.next = sentBackState
		}
		result, err = s.advance(ctx, tx, current, c)
		return err
	})
	if err != nil {
		return Request{}, s.refuse(ctx, c, s.resolveJournalLockError(ctx, err))
	}
	return result, nil
}

func (s *Requests) refuse(ctx context.Context, c requestChange, err error) error {
	purpose := makeRequest
	if c.next == approveRequest {
		purpose = approveRequest
	}
	event := requestEvent(c.actor, c.correlation, purpose)
	return s.recordRefusal(ctx, event, err)
}

func (s *Requests) recordRefusal(ctx context.Context, event audit.Event, err error) error {
	var reason string
	if issues, ok := errors.AsType[requestIssues](err); ok {
		reason = issues[0].Reason
	} else if de, ok := errors.AsType[*domain.Error](err); ok {
		reason = string(de.Reason())
	} else {
		return err
	}
	event.Reason = reason
	auditErr := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return audit.NewWriter(s.clock).RecordActionFailed(ctx, tx, event)
	})
	if auditErr != nil {
		return auditErr
	}
	return err
}

// Shared submission and cancellation still check the saved kind's own
// permission after loading the maker's request.
func (s *Requests) makerPermission(c *requestChange) string {
	if c.next == pendingState || c.next == cancelledState {
		for _, permission := range []string{reconcileBank, closePeriod} {
			if hasAccountRole(c.actor, s.pack.Permissions[permission]) {
				return permission
			}
		}
	}
	return makeRequest
}

func (s *Requests) forChange(ctx context.Context, tx pgx.Tx, c *requestChange) (Request, error) {
	switch c.next {
	case approveRequest:
		return s.forDecision(ctx, tx, *c)
	case extensionKind:
		_, err := s.extensionAccess(ctx, tx, *c)
		return Request{}, err
	}
	if err := s.authorize(c.actor, s.makerPermission(c)); err != nil {
		return Request{}, err
	}
	if r, ok, err := s.kindDraft(ctx, tx, c); ok {
		return r, err
	}
	r := Request{Kind: c.kind}
	if c.reference != "" {
		var err error
		r, err = s.getRequest(ctx, tx, c.actor, c.reference, makeRequest)
		if err != nil {
			return Request{}, err
		}
		if c.kind != "" && (r.Kind != c.kind || r.Taxpayer != c.taxpayer) {
			return Request{}, domain.ErrNotFound
		}
	}
	kind, ok := s.kinds[r.Kind]
	if !ok {
		return Request{}, domain.ErrNotFound
	}
	return r, s.authorize(c.actor, kind.Permission)
}

func (s *Requests) kindDraft(ctx context.Context, tx pgx.Tx, c *requestChange) (Request, bool, error) {
	switch {
	case c.kind == adjustmentKind && c.account != "":
		r, err := s.adjustmentDraft(ctx, tx, *c)
		return r, true, err
	case c.kind == creditReallocationKind:
		r, err := s.creditReallocationDraft(ctx, tx, *c)
		return r, true, err
	case c.kind == penaltyKind && c.liability != "":
		r, err := s.penaltyDraft(ctx, tx, c)
		return r, true, err
	case c.kind == waiverKind:
		r, err := s.waiverDraft(ctx, tx, c)
		return r, true, err
	case c.kind == writeOffKind || c.kind == reinstatementKind:
		r, err := s.writeOffDraft(ctx, tx, c)
		return r, true, err
	case c.kind == suspenseClearanceKind:
		r, err := s.suspenseClearanceDraft(ctx, tx, c)
		return r, true, err
	case c.kind == reversalKind && c.journal != "":
		r, err := s.reversalDraft(ctx, tx, c)
		return r, true, err
	}
	return Request{}, false, nil
}

func (s *Requests) apply(ctx context.Context, tx pgx.Tx, r Request, c requestChange, at time.Time) (Request, error) {
	if r.ID == 0 {
		if r.Taxpayer != "" {
			c.taxpayer = r.Taxpayer
		}
		return s.insertDraft(ctx, tx, c)
	}
	if c.next == pendingState && r.editable() {
		return s.submitDraft(ctx, tx, r, c, at)
	}
	if r.Kind == bankReconciliationKind && (c.next == sentBackState || c.next == rejectedState) {
		if err := returnBankReconciliation(ctx, tx, r.ID); err != nil {
			return Request{}, err
		}
	}
	return s.updateRequest(ctx, tx, r, c)
}

func (s *Requests) submitDraft(ctx context.Context, tx pgx.Tx, r Request, c requestChange, at time.Time) (Request, error) {
	rules := s.kinds[r.Kind]
	action := RequestAction{Request: r, Actor: c.actor, Correlation: c.correlation}
	if err := rules.Validate(ctx, tx, action, r.Payload); err != nil {
		return Request{}, err
	}
	if rules.Submit != nil {
		if err := rules.Submit(ctx, tx, action, r.Payload); err != nil {
			return Request{}, err
		}
	}
	taxpayer, err := s.journalLockTaxpayer(ctx, tx, r)
	if err != nil {
		return Request{}, err
	}
	if taxpayer != "" {
		openRef, err := openJournalRequest(ctx, tx, taxpayer, r.ID)
		if err != nil {
			return Request{}, err
		}
		if openRef != "" {
			return Request{}, journalLockActive(openRef)
		}
	}
	c.schedule, err = s.pinApproval(r)
	if err != nil {
		return Request{}, err
	}
	r.VoucherNumber, err = s.submissionVoucher(ctx, tx, r, at)
	if err != nil {
		return Request{}, err
	}
	updated, err := s.updateRequest(ctx, tx, r, c)
	return updated, journalLockUpdateError(taxpayer, err)
}

// journalLockTaxpayer returns the taxpayer whose journal lock this submission
// must acquire. A system-spawned child and a kind outside the pack's locks
// list do not take the lock.
func (s *Requests) journalLockTaxpayer(ctx context.Context, tx pgx.Tx, r Request) (string, error) {
	if !s.pack.Accounting.Locks.Covers(r.Kind) {
		return "", nil
	}
	var taxpayer string
	var parent int64
	err := tx.QueryRow(ctx, `SELECT coalesce(taxpayer_reference, ''), coalesce(parent_request_id, 0)
		FROM request WHERE id=$1`, r.ID).Scan(&taxpayer, &parent)
	if err != nil || parent != 0 {
		return "", err
	}
	return taxpayer, nil
}

func (s *Requests) advance(ctx context.Context, tx pgx.Tx, current Request, c requestChange) (Request, error) {
	action, err := current.transition(c.next, c.revision)
	if err != nil {
		return Request{}, err
	}
	at := s.clock.Now()
	result, err := s.apply(ctx, tx, current, c, at)
	if err != nil {
		return Request{}, err
	}
	var metadata map[string]any
	if current.VoucherNumber == "" && result.VoucherNumber != "" {
		metadata = map[string]any{voucherNumberKey: result.VoucherNumber, packVersionKey: s.pack.Edition}
	}
	err = audit.NewWriter(clock.NewFixedClock(at)).WriteLocalHistory(ctx, tx, audit.HistoryRecord{
		Metadata: metadata,
		Target:   result.Reference, TargetKind: requestTarget, Action: action,
		PreviousRevision: current.Revision, TargetRevision: result.Revision,
		PreviousState: current.State, NextState: result.State,
		Actor: c.actor.ID, Office: string(c.actor.Office), Channel: requestChannel(c.actor),
		CorrelationReference: c.correlation, Outcome: audit.OutcomeSuccess,
	})
	if err != nil {
		return result, err
	}
	if result.State == rejectedState || result.State == cancelledState {
		if release := s.kinds[result.Kind].Release; release != nil {
			err = release(ctx, tx, RequestAction{Request: result, Actor: c.actor, Correlation: c.correlation}, result.Payload)
		}
	}
	return result, err
}

func (s *Requests) submissionVoucher(ctx context.Context, tx pgx.Tx, r Request, at time.Time) (string, error) {
	policy := s.pack.Accounting.Vouchers
	key := r.Kind
	if selectType := s.kinds[r.Kind].VoucherType; selectType != nil {
		var err error
		key, err = selectType(r.Payload)
		if err != nil {
			return "", err
		}
	}
	if r.VoucherNumber != "" {
		// A returned request retains its number, even across a fiscal year.
		if key != r.Kind && r.VoucherNumber[2:4] != policy.Types[key] {
			return "", voucherTypeMismatch()
		}
		return r.VoucherNumber, nil
	}
	day, err := time.Parse(time.DateOnly, countrypack.StatutoryDay(s.pack, at))
	if err != nil {
		return "", err
	}
	return nextVoucher(ctx, tx, fiscalYear(day, policy.FiscalYearStartMonth), policy.Types[key])
}
