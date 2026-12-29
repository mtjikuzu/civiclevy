package payments

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Agency claim API paths and states.
const (
	AgencyClaimsPath          = "/api/v1/agency-claims"
	AgencyClaimPath           = "/api/v1/agency-claims/{agency_claim}"
	AgencyClaimDecisionPath   = "/api/v1/agency-claims/{agency_claim}/decision"
	AgencyClaimStateProposed  = "proposed"
	AgencyClaimStateActive    = "active"
	AgencyClaimStateRejected  = "rejected"
	AgencyClaimStateWithdrawn = "withdrawn"
	AgencyClaimStateSatisfied = "satisfied"
)

// Agency claim decision values.
const (
	AgencyClaimDecisionApprove  = "approve"
	AgencyClaimDecisionReject   = "reject"
	AgencyClaimDecisionWithdraw = "withdraw"
)

const (
	agencyClaimTargetKind        = "agency_claim"
	agencyClaimPurpose           = "agency_claim"
	agencyClaimReferencePrefix   = "agencyclaim-"
	agencyClaimAgencyPointer     = "/agency"
	agencyClaimBasisPointer      = "/basis"
	agencyClaimEvidencePointer   = "/evidence_sha256"
	agencyClaimTaxpayerPointer   = "/taxpayer_reference"
	agencyClaimAmountPointer     = "/amount_outstanding"
	agencyClaimDecisionPointer   = "/decision"
	agencyClaimRevisionPointer   = "/revision"
	agencyClaimMakerPointer      = "/maker"
	agencyClaimRolesPointer      = "/roles"
	agencyClaimReasonAgency      = "agency_unknown"
	agencyClaimReasonBasis       = "basis_required"
	agencyClaimReasonEvidence    = "evidence_required"
	agencyClaimReasonField       = "invalid"
	agencyClaimReasonAmount      = "invalid_amount"
	agencyClaimReasonMissing     = "missing"
	agencyClaimInvalidDecision   = "Choose approve, reject or withdraw."
	agencyClaimMakerForbidden    = "A different officer must approve this decision."
	agencyClaimNotPending        = "This decision is unavailable in the current state."
	agencyClaimWithdrawalPending = "A withdrawal is already pending."
)

const (
	agencyClaimActionRecorded            = "agency_claim_recorded"
	agencyClaimActionApproved            = "agency_claim_approved"
	agencyClaimActionRejected            = "agency_claim_rejected"
	agencyClaimActionWithdrawalRequested = "agency_claim_withdrawal_requested"
	agencyClaimActionWithdrawn           = "agency_claim_withdrawn"
	agencyClaimDecidedByField            = "decided_by"
	agencyClaimWithdrawalRequestedField  = "withdrawal_requested_by"
	agencyClaimRevisionField             = "revision"
)

// CreateAgencyClaimRequest records an agency's claim against a taxpayer.
type CreateAgencyClaimRequest struct {
	Agency            string `json:"agency"`
	TaxpayerReference string `json:"taxpayer_reference"`
	AmountOutstanding string `json:"amount_outstanding"`
	Basis             string `json:"basis"`
	EvidenceSHA256    string `json:"evidence_sha256"`
}

// AgencyClaimDecisionRequest approves, rejects or withdraws an agency claim.
type AgencyClaimDecisionRequest struct {
	Revision int    `json:"revision,omitempty"`
	Decision string `json:"decision"`
	Reason   string `json:"reason,omitempty"`
}

// AgencyClaim is an agency's recorded claim against a taxpayer.
type AgencyClaim struct {
	Reference             string             `json:"reference"`
	Agency                string             `json:"agency"`
	TaxpayerReference     string             `json:"taxpayer_reference"`
	AmountOutstanding     string             `json:"amount_outstanding"`
	Basis                 string             `json:"basis"`
	EvidenceSHA256        string             `json:"evidence_sha256"`
	State                 string             `json:"state"`
	Maker                 domain.PrincipalID `json:"maker"`
	DecidedBy             domain.PrincipalID `json:"decided_by,omitempty"`
	WithdrawalRequestedBy domain.PrincipalID `json:"withdrawal_requested_by,omitempty"`
	Revision              int                `json:"revision"`
	CreatedAt             time.Time          `json:"created_at"`
	UpdatedAt             time.Time          `json:"updated_at"`
}

type validatedAgencyClaim struct {
	agency         string
	taxpayer       string
	amountMinor    int64
	basis          string
	evidenceSHA256 string
}

func validateAgencyClaim(pack *countrypack.Pack, req CreateAgencyClaimRequest) (validatedAgencyClaim, []api.FieldError) {
	var out validatedAgencyClaim
	var issues []api.FieldError
	out.agency = strings.TrimSpace(req.Agency)
	if !pack.HasAgencyOffsetAgency(out.agency) {
		issues = append(issues, agencyClaimIssue(agencyClaimAgencyPointer, agencyClaimReasonAgency,
			"Choose an agency listed by the country pack."))
	}
	out.basis = strings.TrimSpace(req.Basis)
	if out.basis == "" {
		issues = append(issues, agencyClaimIssue(agencyClaimBasisPointer, agencyClaimReasonBasis,
			"Supply the legal basis for the claim."))
	}
	out.evidenceSHA256, issues = validateAgencyEvidence(req.EvidenceSHA256, issues)
	out.taxpayer = strings.TrimSpace(req.TaxpayerReference)
	if out.taxpayer == "" {
		issues = append(issues, agencyClaimIssue(agencyClaimTaxpayerPointer, agencyClaimReasonMissing,
			"Supply the taxpayer reference."))
	}
	var amountErr error
	if pack != nil {
		var money domain.Money
		money, amountErr = pack.Money(req.AmountOutstanding)
		if amountErr == nil && money.MinorUnits() > 0 {
			out.amountMinor = money.MinorUnits()
			return out, issues
		}
	}
	issues = append(issues, agencyClaimIssue(agencyClaimAmountPointer, agencyClaimReasonAmount,
		"Supply a positive amount at the pack scale."))
	return out, issues
}

func validateAgencyEvidence(raw string, issues []api.FieldError) (string, []api.FieldError) {
	evidence := strings.ToLower(strings.TrimSpace(raw))
	decoded, err := hex.DecodeString(evidence)
	if err != nil || len(decoded) != sha256.Size {
		return evidence, append(issues, agencyClaimIssue(agencyClaimEvidencePointer,
			agencyClaimReasonEvidence, "Supply the SHA-256 digest of the agency request."))
	}
	return evidence, issues
}

func agencyClaimIssue(pointer, reason, detail string) api.FieldError {
	return api.FieldError{Pointer: pointer, Reason: reason, Detail: detail}
}

type agencyClaimDecision struct {
	state                 string
	decidedBy             domain.PrincipalID
	withdrawalRequestedBy domain.PrincipalID
	action                string
	changedFields         []string
	reason                string
}

func decideAgencyClaim(current AgencyClaim, actor domain.PrincipalID,
	req AgencyClaimDecisionRequest,
) (agencyClaimDecision, error) {
	if req.Revision < 0 {
		return agencyClaimDecision{}, newPayoutValidationError(agencyClaimIssue(
			agencyClaimRevisionPointer, agencyClaimReasonField, "Supply a positive revision."))
	}
	if req.Revision > 0 && req.Revision != current.Revision {
		return agencyClaimDecision{}, domain.NewConflict(domain.ReasonRevisionConflict,
			agencyClaimRevisionPointer, "The agency claim changed.")
	}
	reason := strings.TrimSpace(req.Reason)
	switch strings.TrimSpace(req.Decision) {
	case AgencyClaimDecisionApprove:
		return approveAgencyClaim(current, actor, reason)
	case AgencyClaimDecisionReject:
		return rejectAgencyClaim(current, actor, reason)
	case AgencyClaimDecisionWithdraw:
		return withdrawAgencyClaim(current, actor, reason)
	default:
		return agencyClaimDecision{}, newPayoutValidationError(agencyClaimIssue(
			agencyClaimDecisionPointer, agencyClaimReasonField, agencyClaimInvalidDecision))
	}
}

func approveAgencyClaim(current AgencyClaim, actor domain.PrincipalID,
	reason string,
) (agencyClaimDecision, error) {
	if actor == current.Maker {
		return agencyClaimDecision{}, agencyClaimMakerError()
	}
	if err := pendingDecisionIssue(current); err != nil {
		return agencyClaimDecision{}, err
	}
	if current.State != AgencyClaimStateProposed {
		return agencyClaimDecision{}, agencyClaimInvalidState()
	}
	return agencyClaimDecision{
		state: AgencyClaimStateActive, decidedBy: actor, action: agencyClaimActionApproved,
		changedFields: []string{instructionStateField, agencyClaimDecidedByField, agencyClaimRevisionField}, reason: reason,
	}, nil
}

func rejectAgencyClaim(current AgencyClaim, actor domain.PrincipalID,
	reason string,
) (agencyClaimDecision, error) {
	if actor == current.Maker {
		return agencyClaimDecision{}, agencyClaimMakerError()
	}
	if err := pendingDecisionIssue(current); err != nil {
		return agencyClaimDecision{}, err
	}
	if current.State != AgencyClaimStateProposed {
		return agencyClaimDecision{}, agencyClaimInvalidState()
	}
	return agencyClaimDecision{
		state: AgencyClaimStateRejected, decidedBy: actor, action: agencyClaimActionRejected,
		changedFields: []string{instructionStateField, agencyClaimDecidedByField, agencyClaimRevisionField}, reason: reason,
	}, nil
}

func withdrawAgencyClaim(current AgencyClaim, actor domain.PrincipalID,
	reason string,
) (agencyClaimDecision, error) {
	if current.State != AgencyClaimStateProposed && current.State != AgencyClaimStateActive {
		return agencyClaimDecision{}, agencyClaimInvalidState()
	}
	if current.WithdrawalRequestedBy == "" {
		return agencyClaimDecision{
			state: current.State, decidedBy: current.DecidedBy,
			withdrawalRequestedBy: actor, action: agencyClaimActionWithdrawalRequested,
			changedFields: []string{agencyClaimWithdrawalRequestedField, agencyClaimRevisionField}, reason: reason,
		}, nil
	}
	if actor == current.Maker || actor == current.WithdrawalRequestedBy {
		return agencyClaimDecision{}, agencyClaimMakerError()
	}
	return agencyClaimDecision{
		state: AgencyClaimStateWithdrawn, decidedBy: actor,
		withdrawalRequestedBy: current.WithdrawalRequestedBy, action: agencyClaimActionWithdrawn,
		changedFields: []string{instructionStateField, agencyClaimDecidedByField, agencyClaimRevisionField}, reason: reason,
	}, nil
}

func pendingDecisionIssue(current AgencyClaim) error {
	if current.WithdrawalRequestedBy == "" {
		return nil
	}
	return domain.NewConflict(domain.ReasonInvalidState, "/state", agencyClaimWithdrawalPending)
}

func agencyClaimInvalidState() error {
	return domain.NewConflict(domain.ReasonInvalidState, "/state", agencyClaimNotPending)
}

func agencyClaimMakerError() error {
	return domain.NewForbidden(domain.ReasonMakerIsApprover, agencyClaimMakerPointer,
		agencyClaimMakerForbidden)
}

func newAgencyClaimReference() string {
	return agencyClaimReferencePrefix + strings.ToLower(rand.Text())
}

func canRecordAgencyClaim(actor auth.Principal) bool {
	return actor.ID != "" && actor.HasRole(auth.Role(RoleRefundOfficer))
}

func canDecideAgencyClaim(actor auth.Principal) bool {
	return actor.ID != "" && (actor.HasRole(auth.Role(RoleRefundOfficer)) ||
		actor.HasRole(auth.Role(RoleRefundApprover)))
}

func canReadAgencyClaim(actor auth.Principal) bool {
	return actor.ID != "" && (actor.HasRole(auth.Role(RolePaymentsOfficer)) ||
		actor.HasRole(auth.Role(RoleRefundOfficer)) ||
		actor.HasRole(auth.Role(RoleRefundApprover)))
}
