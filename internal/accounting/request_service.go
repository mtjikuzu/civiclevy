package accounting

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func (s *Requests) authorize(p auth.Principal, permission string) error {
	if p.ID == "" || !hasAccountRole(p, s.pack.Permissions[permission]) {
		return domain.NewForbidden(domain.ReasonRoleMissing, "/roles", "An accounting role is required.")
	}
	if p.Office == "" || !p.OfficeScoped(p.Office) {
		return domain.ErrNotFound
	}
	return nil
}

func requestEvent(p auth.Principal, correlation, purpose string) audit.Event {
	return audit.Event{Actor: p.ID, Office: string(p.Office), Correlation: correlation, Channel: audit.ChannelStaff,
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
			return s.writer.RecordReadDenied(ctx, tx, event)
		}
		if ref != "" {
			event.Target = ref
		}
		return s.writer.RecordRead(ctx, tx, event)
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
		r, err := s.forChange(ctx, tx, c)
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
		current, err := s.forChange(ctx, tx, c)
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
		if current.State == sentBackState && c.next == draftState {
			c.next = sentBackState
		}
		result, err = s.advance(ctx, tx, current, c)
		return err
	})
	if err != nil {
		return Request{}, s.refuse(ctx, c, err)
	}
	return result, nil
}

func (s *Requests) refuse(ctx context.Context, c requestChange, err error) error {
	de, ok := errors.AsType[*domain.Error](err)
	if !ok {
		return err
	}
	purpose := makeRequest
	if c.next == approveRequest {
		purpose = approveRequest
	}
	event := requestEvent(c.actor, c.correlation, purpose)
	event.Reason = string(de.Reason())
	auditErr := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return s.writer.RecordActionFailed(ctx, tx, event)
	})
	if auditErr != nil {
		return auditErr
	}
	return err
}

func (s *Requests) forChange(ctx context.Context, tx pgx.Tx, c requestChange) (Request, error) {
	if c.next == approveRequest {
		return s.forDecision(ctx, tx, c)
	}
	if err := s.authorize(c.actor, makeRequest); err != nil {
		return Request{}, err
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

func (s *Requests) apply(ctx context.Context, tx pgx.Tx, r Request, c requestChange) (Request, error) {
	if r.ID == 0 {
		return s.insertDraft(ctx, tx, c)
	}
	if c.next == pendingState && r.editable() {
		if err := s.kinds[r.Kind].Validate(ctx, tx, r.Payload); err != nil {
			return Request{}, err
		}
		var err error
		c.schedule, err = s.pinApproval(r)
		if err != nil {
			return Request{}, err
		}
	}
	return s.updateRequest(ctx, tx, r, c)
}

func (s *Requests) advance(ctx context.Context, tx pgx.Tx, current Request, c requestChange) (Request, error) {
	action, err := current.transition(c.next, c.revision)
	if err != nil {
		return Request{}, err
	}
	result, err := s.apply(ctx, tx, current, c)
	if err != nil {
		return Request{}, err
	}
	return result, s.writer.WriteLocalHistory(ctx, tx, audit.HistoryRecord{
		Target: result.Reference, TargetKind: requestTarget, Action: action,
		PreviousRevision: current.Revision, TargetRevision: result.Revision,
		PreviousState: current.State, NextState: result.State,
		Actor: c.actor.ID, Office: string(c.actor.Office), Channel: audit.ChannelStaff,
		CorrelationReference: c.correlation, Outcome: audit.OutcomeSuccess,
	})
}
