package registration

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/outbound"
	"github.com/mtjikuzu/civiclevy/internal/party"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// AcceptTransfer applies the receiving office's explicit sign-off. Only a
// supervisor in the destination office may accept a transferred case. The
// destination office and segment become active, the taxpayer reservation is
// released, prior and new assignments stay in history, and an address change
// queues one replacement certificate request.
func (s *Service) AcceptTransfer(ctx context.Context, actor auth.Principal, requestID,
	reference string) (TransferCase, error) {
	if s.store == nil {
		return TransferCase{}, fmt.Errorf("accept transfer: store unavailable")
	}
	now := s.clock.Now().UTC()
	return s.runTransfer(ctx, actor, requestID, func(ctx context.Context, tx pgx.Tx) (TransferCase, error) {
		c, err := s.loadAcceptableTransferTx(ctx, tx, actor, reference)
		if err != nil {
			return TransferCase{}, err
		}
		updated, err := updateTransferCaseAccepted(ctx, tx, c.Reference, string(actor.ID), now, c.Revision)
		if err != nil {
			return TransferCase{}, err
		}
		if !updated {
			return TransferCase{}, refuse(transferTarget, c.FromOffice,
				&TransferStateError{Reference: c.Reference, State: c.State})
		}
		if err := s.applyTransferAcceptanceTx(ctx, tx, actor, requestID, c, now); err != nil {
			return TransferCase{}, err
		}
		c.State = TransferStateAccepted
		c.Revision++
		c.UpdatedAt = now
		return c, nil
	})
}

func (s *Service) loadAcceptableTransferTx(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	reference string) (TransferCase, error) {
	c, found, err := loadTransferCase(ctx, tx, reference, true)
	if err != nil {
		return TransferCase{}, err
	}
	if !found {
		return TransferCase{}, refuse(transferTarget, refusalOffice(actor), domain.ErrNotFound)
	}
	if err := s.authorizeTransferAcceptor(actor, c); err != nil {
		return TransferCase{}, refuse(transferTarget, c.FromOffice, err)
	}
	if _, err := c.transition(ActionTransferAccepted); err != nil {
		return TransferCase{}, refuse(transferTarget, c.FromOffice, err)
	}
	if c.TriggerSource == TransferTriggerRelocation && c.destinationAddress == nil {
		return TransferCase{}, refuse(transferTarget, c.FromOffice, domain.NewConflict(domain.ReasonRelocationAddressMissing, "/destination_address", "verified relocation address is missing"))
	}
	return c, nil
}

func (s *Service) authorizeTransferAcceptor(actor auth.Principal, c TransferCase) error {
	if actor.ID == "" || !actor.HasRole(auth.RoleSupervisor) || !s.validStaffOffice(actor) {
		return domain.ErrForbidden
	}
	if !s.assignmentMatches(actor, c.ToOffice, c.ToSegment) {
		return domain.ErrNotFound
	}
	if string(actor.ID) == c.ApprovedBy {
		return ErrTransferSelfApproval
	}
	return nil
}

func (s *Service) applyTransferAcceptanceTx(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID string, c TransferCase, now time.Time) error {
	if err := acceptTransferTask(ctx, tx, c.Reference, now); err != nil {
		return err
	}
	if err := releaseTaxpayerReservation(ctx, tx, c.Taxpayer, c.Reference); err != nil {
		return err
	}
	priorSegment := currentSegment(ctx, tx, c.Party)
	if err := updatePartyAssignment(ctx, tx, c.Party, c.ToOffice, c.ToSegment, now); err != nil {
		return err
	}
	partyInfo, found, err := loadPartyByReference(ctx, tx, c.Party, false)
	if err != nil {
		return err
	}
	if !found {
		return domain.ErrNotFound
	}
	if c.TriggerSource == TransferTriggerRelocation {
		if err := s.applyRelocation(ctx, tx, partyInfo, c, profileIntervalRecordInput{
			Party: c.Party, Revision: partyInfo.Revision + 1, Application: c.Reference, RecordedAt: now,
			Actor: actor.ID, Office: c.ToOffice, RequestID: requestID, Reason: c.Reason,
		}); err != nil {
			return err
		}
	}
	if err := s.queueAcceptanceCertificate(ctx, tx, partyInfo.Application, c, now); err != nil {
		return err
	}
	return s.writeAcceptanceHistory(ctx, tx, actor, requestID, c, priorSegment, now)
}

func (s *Service) applyRelocation(ctx context.Context, tx pgx.Tx, info partyRecord, c TransferCase, in profileIntervalRecordInput) error {
	profile, found, err := loadPartyProfile(ctx, tx, info.Reference, info.Revision)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("relocation: missing party profile at revision %d", info.Revision)
	}
	setPhysicalAddress(&profile, *c.destinationAddress)
	if err := insertPartyProfile(ctx, tx, in.Party, in.Revision, profile, in.RecordedAt); err != nil {
		return err
	}
	if err := s.recordProfileEffectiveRevision(ctx, tx, in); err != nil {
		return err
	}
	updated, err := updatePartyProfileRevision(ctx, tx, partyProfileRevisionInput{
		reference: in.Party, expectedRevision: info.Revision, nextRevision: in.Revision, display: info.DisplayName, now: in.RecordedAt,
	})
	if err != nil {
		return err
	}
	if !updated {
		return ErrProfileSuperseded
	}
	return s.publishCustomsParty(ctx, tx, c.Taxpayer)
}

func setPhysicalAddress(profile *party.Profile, address party.Address) {
	for i, a := range profile.Addresses {
		if stringValue(a.Use) == addressPhysicalUse {
			profile.Addresses[i] = address
			return
		}
	}
	profile.Addresses = append(profile.Addresses, address)
}

func (s *Service) queueAcceptanceCertificate(ctx context.Context, tx pgx.Tx,
	amendment string, c TransferCase, now time.Time) error {
	if !transferAddressChanged(c) {
		return nil
	}
	decision := s.pack.EvaluateProfileFollowUps(countrypack.ProfileFollowUpFacts{
		ChangedFields: []string{"/profile/addresses"},
	})
	if !decision.CertificateReplacement {
		return nil
	}
	req := outbound.CertificateReplacementRequest(amendment, c.Party, c.Taxpayer,
		decision.CertificateFields, now)
	req.Transfer = c.Reference
	req.Key = outbound.RequestKey(c.Reference, req.Kind)
	return enqueueFollowUp(ctx, tx, req)
}

func transferAddressChanged(c TransferCase) bool {
	return c.TriggerSource == TransferTriggerRelocation ||
		c.DestinationCountry != "" || c.DestinationRegion != ""
}

func (s *Service) writeAcceptanceHistory(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID string, c TransferCase, priorSegment string, now time.Time) error {
	effectiveDate := localDay(s.pack, now)
	segment := c.ToSegment
	if segment == "" {
		segment = priorSegment
	}
	assignment := historyInput{
		taxpayerReference: c.Taxpayer, effectiveDate: effectiveDate,
		segment: segment, previousSegment: priorSegment,
	}
	accepted := assignment
	accepted.target, accepted.previousRevision, accepted.revision = c.Reference, c.Revision, c.Revision+1
	accepted.action, accepted.actor, accepted.office = ActionTransferAccepted, actor.ID, c.ToOffice
	accepted.previous, accepted.next = TransferStateTransferred, TransferStateAccepted
	accepted.changed = []string{fieldState, fieldAcceptedBy, "office", "service_group", fieldReservation}
	accepted.reason, accepted.purpose, accepted.channel = "transfer_accepted", purposeTransfer, channelForActor(actor)
	accepted.requestID = requestID
	accepted.metadata = map[string]any{
		"approved_by": c.ApprovedBy, "approved_office": c.FromOffice,
		fieldAcceptedBy: string(actor.ID), metadataFromOffice: c.FromOffice,
		fieldToOffice: c.ToOffice, "from_segment": priorSegment, "to_segment": c.ToSegment,
	}
	if err := s.writeHistoryMetadata(ctx, tx, accepted); err != nil {
		return err
	}
	assigned := assignment
	assigned.target, assigned.revision, assigned.action = c.Party, c.Revision, ActionOfficeAssigned
	assigned.actor, assigned.office, assigned.previous, assigned.next = actor.ID, c.ToOffice, c.FromOffice, c.ToOffice
	assigned.changed = []string{"office", "service_group"}
	assigned.reason, assigned.purpose, assigned.channel = "transfer_accepted", purposeTransfer, channelForActor(actor)
	assigned.requestID = requestID
	assigned.metadata = map[string]any{"transfer": c.Reference, metadataFromOffice: c.FromOffice, fieldToOffice: c.ToOffice}
	return s.writeHistoryMetadata(ctx, tx, assigned)
}

func updateTransferCaseAccepted(ctx context.Context, db store.DBTX, reference, acceptor string,
	now time.Time, revision int) (bool, error) {
	tag, err := db.Exec(ctx,
		`UPDATE transfer_case
		 SET state = 'accepted', accepted_by = $3, accepted_at = $4,
		     revision = revision + 1, updated_at = $4
		 WHERE reference = $1 AND revision = $2 AND state = 'transferred'`,
		reference, revision, acceptor, now.UTC(),
	)
	if err != nil {
		return false, fmt.Errorf("accept transfer case: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func acceptTransferTask(ctx context.Context, db store.DBTX, transfer string, now time.Time) error {
	return finishTransferTask(ctx, db, transfer, TransferAcceptanceStateAccepted, now)
}

func finishTransferTask(ctx context.Context, db store.DBTX, transfer, state string, now time.Time) error {
	tag, err := db.Exec(ctx,
		`UPDATE transfer_acceptance_task SET state = $3, updated_at = $2
		 WHERE transfer = $1 AND state = 'pending'`, transfer, now.UTC(), state)
	if err != nil {
		return fmt.Errorf("finish transfer task: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("finish transfer task: acceptance task missing for %s", transfer)
	}
	return nil
}

func releaseTaxpayerReservation(ctx context.Context, db store.DBTX, taxpayer, holder string) error {
	return Release(ctx, db, taxpayer, holder)
}

func updatePartyAssignment(ctx context.Context, db store.DBTX, partyRef, office, segment string, now time.Time) error {
	_, err := db.Exec(ctx,
		`UPDATE party
		 SET office = $2,
		     service_group = CASE WHEN $3 <> '' THEN $3 ELSE service_group END,
		     updated_at = $4
		 WHERE reference = $1`, partyRef, office, segment, now.UTC())
	if err != nil {
		return fmt.Errorf("update party assignment: %w", err)
	}
	return nil
}
