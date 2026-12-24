package registration

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const noticeTarget = "owner_notice"

// DispatchNotices holds a row lock across the local simulation and history write.
// Real provider I/O would need a separate claim and an idempotent send key.
func (s *Service) DispatchNotices(ctx context.Context) error {
	ctx = audit.WithOrigin(auth.WithPrincipal(ctx, auth.Principal{ID: "notice_dispatcher", Roles: []auth.Role{auth.RoleService}}), "notice_dispatcher")
	for {
		found := false
		err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			now := s.clock.Now().UTC()
			n, err := dueNotice(ctx, tx, now, s.pack.NoticeDelivery.MaxAttempts)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			found = true
			next, err := s.attemptNotice(n, now)
			if err != nil {
				return err
			}
			return recordNoticeChange(ctx, tx, n, next, noticeChange{"notice_dispatcher", "dispatch", s.pack.Edition, now})
		})
		if err != nil || !found {
			return err
		}
	}
}

func (s *Service) attemptNotice(n noticeDelivery, now time.Time) (noticeDelivery, error) {
	state := noticeFailed
	if s.sendNotice(n.Channel, n.recipient, n.body) {
		state = noticeSent
	}
	return n.transition(state, now, s.pack.NoticeDelivery)
}

type noticeCommand struct {
	actor                    auth.Principal
	requestID, source, state string
	id                       int64
	revision                 int
	attempt                  int32
}

func (s *Service) changeNotice(ctx context.Context, c noticeCommand) (noticeStatus, error) {
	ctx = api.WithRequestID(auth.WithPrincipal(ctx, c.actor), c.requestID)
	var out noticeStatus
	var denied error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		n, err := s.authorizedNotice(ctx, tx, c)
		if err != nil {
			return s.handleExecuteRefusal(ctx, tx, c.actor, c.requestID, noticeTarget, err, &denied)
		}
		now := s.clock.Now().UTC()
		next, err := s.applyNotice(ctx, tx, n, c, now)
		if errors.Is(err, ErrStateConflict) {
			err = refuse(noticeTarget, "", err)
		}
		if err != nil {
			return s.handleExecuteRefusal(ctx, tx, c.actor, c.requestID, noticeTarget, err, &denied)
		}
		out = next.status(now, s.pack.NoticeDelivery)
		if next.Revision == n.Revision {
			return nil
		}
		return recordNoticeChange(ctx, tx, n, next, noticeChange{string(c.actor.ID), c.source, s.pack.Edition, now})
	})
	if err != nil {
		return noticeStatus{}, err
	}
	return out, denied
}

func recordNoticeChange(ctx context.Context, tx pgx.Tx, before, after noticeDelivery, c noticeChange) error {
	if err := saveDelivery(ctx, tx, after, c); err != nil {
		return err
	}
	return audit.WriteState(ctx, tx, audit.StateChange{Target: fmt.Sprint(after.ID), Kind: noticeTarget, Action: "notice_" + c.source, Before: before.State, After: after.State, At: c.at})
}

func (s *Service) authorizedNotice(ctx context.Context, tx pgx.Tx, c noticeCommand) (noticeDelivery, error) {
	office := ""
	if c.source == noticeRetry {
		if !c.actor.HasRole(auth.RoleSupervisor) || !s.validStaffOffice(c.actor) {
			return noticeDelivery{}, refuse(noticeTarget, "", domain.ErrForbidden)
		}
		office = string(c.actor.Office)
	} else if !c.actor.HasRole(auth.RoleService) {
		return noticeDelivery{}, refuse(noticeTarget, "", domain.ErrForbidden)
	}
	n, err := lockNotice(ctx, tx, c.id, office)
	if errors.Is(err, pgx.ErrNoRows) {
		return n, refuse(noticeTarget, "", domain.ErrNotFound)
	}
	return n, err
}

func (s *Service) applyNotice(ctx context.Context, tx pgx.Tx, n noticeDelivery, c noticeCommand, now time.Time) (noticeDelivery, error) {
	if c.source == noticeRetry {
		if c.revision != n.Revision || !n.status(now, s.pack.NoticeDelivery).Retryable {
			return n, domain.NewConflict(domain.ReasonNoticeStateRefused, pointerRevision, "notice retry is not available")
		}
		return s.attemptNotice(n, now)
	}
	if n.State != noticeSent || c.attempt != n.Attempts {
		recorded, err := callbackRecorded(ctx, tx, n.ID, c.attempt, c.state)
		if err != nil || recorded {
			return n, err
		}
		return n, domain.NewConflict(domain.ReasonNoticeStateRefused, "/notice", "notice callback does not match the current attempt")
	}
	return n.transition(c.state, now, s.pack.NoticeDelivery)
}

func (s *Service) listNotices(ctx context.Context, actor auth.Principal, requestID string) ([]noticeStatus, error) {
	var out []noticeStatus
	var denied error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		in := auditReadInput{office: refusalOffice(actor), requestID: requestID, purpose: audit.PurposeReadSearch, targetKind: noticeTarget, target: noticeTarget, reason: "notice_queue"}
		if !actor.HasRole(auth.RoleSupervisor) || !s.validStaffOffice(actor) {
			denied = domain.ErrForbidden
			in.reason = refusalReasonForbidden
			return s.recordReadDenied(ctx, tx, actor, in)
		}
		rows, err := noticeQueue(ctx, tx, string(actor.Office))
		if err != nil {
			return err
		}
		out = make([]noticeStatus, len(rows))
		now := s.clock.Now().UTC()
		for i, n := range rows {
			out[i] = n.status(now, s.pack.NoticeDelivery)
		}
		return s.recordRead(ctx, tx, actor, in)
	})
	if err != nil {
		return nil, err
	}
	return out, denied
}
