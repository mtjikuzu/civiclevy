package wiring

import (
	"context"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/registration"
)

const refundSettlementPrincipalID = "payments-refund-settlement"

type refundSettlementRegistry interface {
	registrationSnapshotService
	ConfirmRefundSettlement(ctx context.Context, actor auth.Principal, requestID, registration string,
		req registration.RefundSettlementRequest) (registration.DeregistrationRefundRequest, error)
}

type registrationRefundSettlementConfirmer struct {
	registry refundSettlementRegistry
}

func newRefundSettlementConfirmer(svc registrationSnapshotService) paymentsmodule.RefundSettlementConfirmer {
	registry, ok := svc.(refundSettlementRegistry)
	if !ok || registry == nil {
		return nil
	}
	return registrationRefundSettlementConfirmer{registry: registry}
}

func (c registrationRefundSettlementConfirmer) ConfirmRefundSettlement(ctx context.Context,
	settlement paymentsmodule.ClosureRefundSettlement,
) error {
	requestID := refundSettlementRequestID(settlement)
	snap, err := c.registry.RegistrationSnapshotForService(ctx, requestID,
		settlement.RegistrationReference)
	if err != nil {
		return err
	}
	actor := refundSettlementPrincipal(snap.Office, snap.Segment)
	_, err = c.registry.ConfirmRefundSettlement(ctx, actor, requestID,
		settlement.RegistrationReference, registration.RefundSettlementRequest{
			CaseReference: settlement.CaseReference, RefundReference: settlement.RefundReference,
		})
	return err
}

func refundSettlementRequestID(settlement paymentsmodule.ClosureRefundSettlement) string {
	return "payments-refund-settlement:" + settlement.RegistrationReference + ":" +
		settlement.CaseReference + ":" + settlement.RefundReference
}

func refundSettlementPrincipal(office, segment string) auth.Principal {
	code := auth.Office(office)
	return auth.Principal{
		ID: domain.PrincipalID(refundSettlementPrincipalID), Roles: []auth.Role{auth.RoleService},
		Office: code, Offices: []auth.Office{code}, Segments: []string{segment},
	}
}
