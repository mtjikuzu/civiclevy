package registration

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// receivingDossierAccess reports whether actor may read another office's
// dossier because the receiving office holds a transferred-state grant. It
// returns false for any non-staff or out-of-scope principal.
func (s *Service) receivingDossierAccess(ctx context.Context, db store.DBTX, actor auth.Principal,
	taxpayerRef, segment string) (bool, error) {
	if !s.assignmentMatches(actor, string(actor.Office), segment) || !actor.HasAnyRole(auth.RoleMaker, auth.RoleChecker, auth.RoleAuditor) {
		return false, nil
	}
	return hasTransferredDossierAccess(ctx, db, taxpayerRef, string(actor.Office))
}

// authorizeDossierRead authorizes a scoped dossier read. A staff member whose
// active office matches the party's serving office is allowed directly. After
// handover, a staff member in the receiving office is allowed through the
// transferred-state dossier grant; before transfer the fallback is denied.
func (s *Service) authorizeDossierRead(ctx context.Context, db store.DBTX, actor auth.Principal,
	partyInfo partyRecord) error {
	err := s.authorizeTaxChoiceRead(actor, partyInfo)
	if !errors.Is(err, domain.ErrNotFound) || !s.assignmentMatches(actor, string(actor.Office), partyInfo.segment) {
		return err
	}
	allowed, accessErr := s.transferredOfficeAccess(ctx, db, actor, partyInfo.Reference)
	if accessErr != nil {
		return accessErr
	}
	if allowed {
		return nil
	}
	return err
}

// transferredOfficeAccess reports whether the actor's active office holds a
// transferred-state dossier grant for the party's taxpayer.
func (s *Service) transferredOfficeAccess(ctx context.Context, db store.DBTX, actor auth.Principal,
	partyRef string) (bool, error) {
	if !s.validStaffOffice(actor) {
		return false, nil
	}
	taxpayer, found, err := loadTaxpayerByParty(ctx, db, partyRef)
	if err != nil {
		return false, err
	}
	if !found {
		return false, nil
	}
	return hasTransferredDossierAccess(ctx, db, taxpayer.Reference, string(actor.Office))
}

// dossierEvidenceReferences gathers the dossier's evidence references at
// handover: the party profile's primary evidence and every non-empty evidence
// token or basis reference recorded on verification checks for the party's
// applications. The result is sorted and duplicate-free.
func (s *Service) dossierEvidenceReferences(ctx context.Context, db store.DBTX,
	partyInfo partyRecord) ([]string, error) {
	seen := map[string]struct{}{}
	profile, found, err := loadPartyProfile(ctx, db, partyInfo.Reference, partyInfo.Revision)
	if err != nil {
		return nil, err
	}
	if found && profile.Evidence != nil && profile.Evidence.Reference != nil {
		addEvidenceReference(seen, *profile.Evidence.Reference)
	}
	rows, err := db.Query(ctx,
		`SELECT c.evidence_token, c.basis_reference
		 FROM verification_check c
		 JOIN party_application a ON a.reference = c.application
		 WHERE a.reference = $1 OR a.party_ref = $2
		 ORDER BY c.id`, partyInfo.Application, partyInfo.Reference,
	)
	if err != nil {
		return nil, fmt.Errorf("load dossier evidence: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var token, basis string
		if scanErr := rows.Scan(&token, &basis); scanErr != nil {
			return nil, fmt.Errorf("scan dossier evidence: %w", scanErr)
		}
		addEvidenceReference(seen, token)
		addEvidenceReference(seen, basis)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate dossier evidence: %w", err)
	}
	return sortedEvidence(seen), nil
}

// dossierTaxTypes returns the tax types the dossier holds in an active or
// suspended state. When no such registration exists the pack's configured tax
// types are checked so conflicts recorded against any type still block.
func (s *Service) dossierTaxTypes(registrations []TypeRegistration) []string {
	seen := map[string]struct{}{}
	out := make([]string, 0, len(registrations))
	for _, reg := range registrations {
		addDossierTaxType(seen, &out, reg)
	}
	if len(out) == 0 {
		s.addConfiguredTaxTypes(seen, &out)
	}
	sort.Strings(out)
	return out
}

func addDossierTaxType(seen map[string]struct{}, out *[]string, reg TypeRegistration) {
	if reg.State != TypeRegistrationStateActive && reg.State != TypeRegistrationStateSuspended {
		return
	}
	taxType := strings.TrimSpace(reg.Type)
	addUniqueString(seen, out, taxType)
}

func (s *Service) addConfiguredTaxTypes(seen map[string]struct{}, out *[]string) {
	if s.pack == nil {
		return
	}
	for _, taxType := range s.pack.Taxes.Types {
		addUniqueString(seen, out, strings.TrimSpace(taxType.Code))
	}
}

func addUniqueString(seen map[string]struct{}, out *[]string, value string) {
	if value == "" {
		return
	}
	if _, exists := seen[value]; exists {
		return
	}
	seen[value] = struct{}{}
	*out = append(*out, value)
}

func (s *Service) collectTaxTypeBlockers(ctx context.Context, taxpayer TaxpayerSummary, taxType string,
	caseSet, returnSet map[string]struct{}) error {
	query := OpenCasesQuery{Taxpayer: taxpayer.Reference, TIN: taxpayer.TIN, TaxType: taxType}
	cases, err := s.openCases.OpenCases(ctx, query)
	if err != nil {
		return err
	}
	for _, item := range cases {
		addOpenCaseReference(caseSet, item, taxType)
	}
	returns, err := s.unpostedReturns.UnpostedReturns(ctx, UnpostedReturnsQuery(query))
	if err != nil {
		return err
	}
	for index, item := range returns {
		addUnpostedObligation(returnSet, item, taxType, index)
	}
	return nil
}

func addOpenCaseReference(set map[string]struct{}, item OpenCase, taxType string) {
	if item.State == TypeRegistrationStateClosed {
		return
	}
	reference := strings.TrimSpace(item.Reference)
	if reference == "" {
		reference = strings.TrimSpace(item.Kind)
	}
	if reference == "" {
		reference = taxType
	}
	set[reference] = struct{}{}
}

func addUnpostedObligation(set map[string]struct{}, item UnpostedReturn, taxType string, index int) {
	if item.Processed || item.UnpostedAt.IsZero() {
		return
	}
	obligation := strings.TrimSpace(item.Obligation)
	if obligation == "" {
		obligation = fmt.Sprintf("%s-unposted-%d", taxType, index)
	}
	set[obligation] = struct{}{}
}

func sortedKeys(set map[string]struct{}) []string {
	out := make([]string, 0, len(set))
	for key := range set {
		out = append(out, key)
	}
	sort.Strings(out)
	return out
}

// ApproveTransfer authorises handover of a pending transfer from the sending
// office. Only an independent supervisor in the sending office may approve,
// naming the case revision they reviewed; a stale revision is refused.
// Open cases, unposted returns and overdue unfiled periods block approval.
// When clearance succeeds, the transfer becomes transferred, the receiving office
// gains scoped dossier access and exactly one acceptance task is created with
// the dossier's evidence references.
func (s *Service) ApproveTransfer(ctx context.Context, actor auth.Principal, requestID,
	reference string, req TransferApprovalRequest) (TransferCase, error) {
	if s.store == nil {
		return TransferCase{}, fmt.Errorf("approve transfer: store unavailable")
	}
	now := s.clock.Now().UTC()
	return s.runTransfer(ctx, actor, requestID, func(ctx context.Context, tx pgx.Tx) (TransferCase, error) {
		c, err := s.loadApprovableTransferTx(ctx, tx, actor, reference, req)
		if err != nil {
			return TransferCase{}, err
		}
		taxpayer, err := s.loadTransferTaxpayerTx(ctx, tx, c)
		if err != nil {
			return TransferCase{}, err
		}
		partyInfo, err := s.loadTransferPartyTx(ctx, tx, c)
		if err != nil {
			return TransferCase{}, err
		}
		c.Warnings, err = s.evaluateTransferClearanceTx(ctx, tx, taxpayer, now)
		if err != nil {
			return TransferCase{}, refuse(transferTarget, c.FromOffice, err)
		}
		evidence, err := s.dossierEvidenceReferences(ctx, tx, partyInfo)
		if err != nil {
			return TransferCase{}, err
		}
		return s.commitTransferHandoverTx(ctx, tx, actor, requestID, c, evidence, now)
	})
}

func (s *Service) loadApprovableTransferTx(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	reference string, req TransferApprovalRequest) (TransferCase, error) {
	c, found, err := loadTransferCase(ctx, tx, reference, true)
	if err != nil {
		return TransferCase{}, err
	}
	if !found {
		return TransferCase{}, refuse(transferTarget, refusalOffice(actor), domain.ErrNotFound)
	}
	if err := s.authorizeTransferApprover(actor, c); err != nil {
		return TransferCase{}, refuse(transferTarget, c.FromOffice, err)
	}
	if _, err := c.transition(ActionTransferHandedOver); err != nil {
		return TransferCase{}, refuse(transferTarget, c.FromOffice, err)
	}
	if err := checkExpectedRevision(req.Revision, c.Revision); err != nil {
		return TransferCase{}, refuse(transferTarget, c.FromOffice, err)
	}
	return c, nil
}

// checkExpectedRevision validates a required expected revision and refuses
// one that no longer matches the current revision as stale.
func checkExpectedRevision(value *int, current int) error {
	issues := issueList{}
	revision := parseRevisionValue(value, &issues)
	if len(issues) > 0 {
		return validationError(issues)
	}
	if revision != current {
		return ErrStaleRevision
	}
	return nil
}

func (s *Service) loadTransferTaxpayerTx(ctx context.Context, tx pgx.Tx, c TransferCase) (TaxpayerSummary, error) {
	taxpayer, found, err := loadTaxpayerByReference(ctx, tx, c.Taxpayer)
	if err != nil {
		return TaxpayerSummary{}, err
	}
	if !found {
		return TaxpayerSummary{}, refuse(transferTarget, c.FromOffice, domain.ErrNotFound)
	}
	return taxpayer, nil
}

func (s *Service) loadTransferPartyTx(ctx context.Context, tx pgx.Tx, c TransferCase) (partyRecord, error) {
	partyInfo, found, err := loadPartyByReference(ctx, tx, c.Party, false)
	if err != nil {
		return partyRecord{}, err
	}
	if !found {
		return partyRecord{}, refuse(transferTarget, c.FromOffice, domain.ErrNotFound)
	}
	return partyInfo, nil
}

func (s *Service) commitTransferHandoverTx(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID string, c TransferCase, evidence []string, now time.Time) (TransferCase, error) {
	updated, err := updateTransferCaseHandedOver(ctx, tx, c, string(actor.ID), evidence, now)
	if err != nil {
		return TransferCase{}, err
	}
	if !updated {
		return TransferCase{}, refuse(transferTarget, c.FromOffice,
			&TransferStateError{Reference: c.Reference, State: c.State})
	}
	if err := insertTransferDossierGrant(ctx, tx, c.Reference, c.Taxpayer, c.ToOffice, now); err != nil {
		return TransferCase{}, err
	}
	if err := insertTransferAcceptanceTask(ctx, tx, TransferAcceptanceTask{
		Reference: "acceptance-" + c.Reference, Transfer: c.Reference, Taxpayer: c.Taxpayer,
		Office: c.ToOffice, State: TransferAcceptanceStatePending,
		EvidenceReferences: evidence, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		return TransferCase{}, err
	}
	if err := s.writeHistory(ctx, tx, historyInput{target: c.Reference, previousRevision: c.Revision, revision: c.Revision + 1, action: ActionTransferHandedOver, actor: actor.ID, office: c.FromOffice, previous: TransferStatePending, next: TransferStateTransferred, changed: []string{fieldState, "approved_by", "evidence_references", "handover_warnings"}, reason: "transfer_handover", purpose: purposeTransfer, channel: channelForActor(actor), requestID: requestID}); err != nil {
		return TransferCase{}, err
	}
	c.State = TransferStateTransferred
	c.ApprovedBy = string(actor.ID)
	c.ApprovedAt = &now
	c.EvidenceReferences = evidence
	c.Revision++
	c.UpdatedAt = now
	return c, nil
}

func (s *Service) authorizeTransferApprover(actor auth.Principal, c TransferCase) error {
	if actor.ID == "" || !actor.HasRole(auth.RoleSupervisor) || !s.validStaffOffice(actor) {
		return domain.ErrForbidden
	}
	if !s.assignmentMatches(actor, c.FromOffice, c.FromSegment) {
		return domain.ErrNotFound
	}
	if string(actor.ID) == c.RequestedBy {
		return ErrTransferSelfApproval
	}
	return nil
}

// ListTransferAcceptanceTasks returns the pending acceptance tasks for the
// caller's active office. Only scoped staff in a valid pack office may read
// their own receiving queue.
func (s *Service) ListTransferAcceptanceTasks(ctx context.Context, actor auth.Principal,
	requestID string) ([]TransferAcceptanceTask, error) {
	if actor.ID == "" || !s.validStaffOffice(actor) ||
		!actor.HasAnyRole(auth.RoleMaker, auth.RoleChecker, auth.RoleAuditor, auth.RoleSupervisor) {
		return nil, domain.ErrForbidden
	}
	var out []TransferAcceptanceTask
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		tasks, listErr := loadTransferAcceptanceTasks(ctx, tx, string(actor.Office))
		if listErr != nil {
			return listErr
		}
		if err := s.recordRead(ctx, tx, actor, auditReadInput{office: string(actor.Office), requestID: requestID, purpose: audit.PurposeReadDetail, targetKind: "transfer-acceptance-task", target: string(actor.Office), reason: "transfer_acceptance_queue"}); err != nil {
			return err
		}
		out = tasks
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
