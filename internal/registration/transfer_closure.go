package registration

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func (s *Service) authorizeTransferWithdrawal(actor auth.Principal, c TransferCase) error {
	if actor.ID == "" {
		return domain.ErrForbidden
	}
	if string(actor.ID) == c.RequestedBy || (actor.HasRole(auth.RoleMaker) && s.officeMatches(actor, c.FromOffice)) {
		return nil
	}
	return domain.ErrNotFound
}

func (s *Service) authorizeTransferClosure(actor auth.Principal, c TransferCase, action string) error {
	if action == ActionTransferWithdrawn {
		return s.authorizeTransferWithdrawal(actor, c)
	}
	if c.ApprovedBy != "" {
		return s.authorizeTransferAcceptor(actor, c)
	}
	return s.authorizeTransferApprover(actor, c)
}

func (s *Service) closeTransfer(ctx context.Context, actor auth.Principal, requestID, reference, action string, req ReasonRequest) (TransferCase, error) {
	return s.runTransfer(ctx, actor, requestID, func(ctx context.Context, tx pgx.Tx) (TransferCase, error) {
		c, found, err := loadTransferCase(ctx, tx, reference, true)
		if err != nil {
			return TransferCase{}, err
		}
		if !found {
			return TransferCase{}, refuse(transferTarget, refusalOffice(actor), domain.ErrNotFound)
		}
		if err := s.authorizeTransferClosure(actor, c, action); err != nil {
			return TransferCase{}, refuse(transferTarget, refusalOffice(actor), err)
		}
		event, err := c.closureEvent(action, req)
		if err != nil {
			return TransferCase{}, refuse(transferTarget, c.FromOffice, err)
		}
		now := s.clock.Now().UTC()
		if err := persistTransferClosure(ctx, tx, c, event.next, now); err != nil {
			return TransferCase{}, err
		}
		event.previousRevision = c.Revision
		event.actor = actor.ID
		event.requestID = requestID
		event.channel = channelForActor(actor)
		if err := s.writeHistory(ctx, tx, event); err != nil {
			return TransferCase{}, err
		}
		c.State = event.next
		c.Revision++
		c.UpdatedAt = now
		return c, nil
	})
}
