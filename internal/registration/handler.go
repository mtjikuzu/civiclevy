package registration

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/credential"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
	"github.com/mtjikuzu/civiclevy/internal/idempotency"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

type handler struct {
	svc *Service
}

const (
	recordedAtQuery                   = "recorded_at"
	headerContentType                 = "Content-Type"
	mediaTypeJSON                     = "application/json"
	accessNone                        = "none"
	accessRoleApplicant               = string(auth.RoleApplicant)
	accessRoleMaker                   = string(auth.RoleMaker)
	accessRoleChecker                 = string(auth.RoleChecker)
	accessRoleAuditor                 = string(auth.RoleAuditor)
	accessRoleService                 = string(auth.RoleService)
	accessRoleSupervisor              = string(auth.RoleSupervisor)
	accessRoleLegalOfficer            = string(auth.RoleLegalOfficer)
	accessOfficeApplication           = "application_serving_office"
	accessOfficeParty                 = "party_same_office"
	allowGetPost                      = "GET, POST"
	accessOwnershipCheckerIndependent = "checker_same_office_independent"
	accessOfficeOwn                   = "own_office"
	accessOwnershipStaffScoped        = "staff_same_office_scoped"
	accessOwnershipStaffSameOffice    = "staff_same_office"
	accessOwner                       = ownerClosureChannel
	accessOwnerOrStaff                = "owner_or_staff_same_office"
	accessOwnerOrMaker                = "owner_or_maker_same_office"
)

var (
	anyPrincipalAccess = httproute.Access{
		Ownership:         accessNone,
		Office:            accessNone,
		RequiresPrincipal: true,
		Description:       "Any authenticated principal with an assigned active office; no role, ownership or office-match check runs in the service.",
	}
	createApplicationAccess = httproute.Access{
		Roles:             []string{accessRoleApplicant, accessRoleMaker},
		Ownership:         accessNone,
		Office:            "maker_active_office",
		RequiresPrincipal: true,
		Description:       "An applicant creates and submits a self-service application owned by its principal ID, or a maker creates and submits an assisted application in its active pack office. Other roles are refused with 403.",
	}
	ownerClosureAccess = httproute.Access{
		Roles: []string{accessRoleApplicant}, Ownership: accessOwner, Office: accessNone,
		RequiresPrincipal: true, Description: "Only the signed-in applicant who owns this taxpayer record.",
	}
	applicationOwnerAccess = httproute.Access{
		Roles:             []string{accessRoleApplicant},
		Ownership:         accessOwner,
		Office:            accessNone,
		RequiresPrincipal: true,
		Description:       "The application owner (principal ID equals owner) only.",
	}
	applicationOwnerOrStaffAccess = httproute.Access{
		Roles:             []string{accessRoleApplicant, accessRoleMaker, accessRoleChecker, accessRoleAuditor},
		Ownership:         accessOwnerOrStaff,
		Office:            accessOfficeApplication,
		RequiresPrincipal: true,
		Description:       "The application owner, or a maker, checker or auditor whose active office is in scope and matches the application's serving office. Another applicant receives 404; other roles receive 403.",
	}
	applicationOwnerOrMakerAccess = httproute.Access{
		Roles:             []string{accessRoleApplicant, accessRoleMaker},
		Ownership:         accessOwnerOrMaker,
		Office:            accessOfficeApplication,
		RequiresPrincipal: true,
		Description:       "The application owner, or a maker whose active office is in scope and matches the application's serving office. Conversion applications are owner-only. Another applicant receives 404; other roles receive 403.",
	}
	applicationMakerAccess = httproute.Access{
		Roles:             []string{accessRoleMaker},
		Ownership:         "maker_same_office",
		Office:            accessOfficeApplication,
		RequiresPrincipal: true,
		Description:       "A maker whose active office is in scope and matches the application's serving office.",
	}
	applicationCheckerAccess = httproute.Access{
		Roles:             []string{accessRoleChecker},
		Ownership:         accessOwnershipCheckerIndependent,
		Office:            accessOfficeApplication,
		SeparationOfDuty:  true,
		RequiresPrincipal: true,
		Description:       "A checker whose active office is in scope and matches the application's serving office, and who is not any contributor to the work (separation of duties).",
	}
	providerResultAccess = httproute.Access{
		Roles:             []string{accessRoleService},
		Ownership:         accessNone,
		Office:            accessNone,
		RequiresPrincipal: true,
		Description:       "Only the service principal that fronts the verification providers posts a provider verdict. Applicants and staff are refused with 403.",
	}
	applicationChangesAccess = httproute.Access{
		Roles:             []string{accessRoleChecker, accessRoleAuditor},
		Ownership:         "field_scoped_staff_same_office",
		Office:            accessOfficeApplication,
		SeparationOfDuty:  false,
		RequiresPrincipal: true,
		Description:       "A checker or auditor whose active office is in scope and matches the application's serving office and whose field scope covers at least one changed field. A caller with no field scope, wrong office, or an unknown proposal receives 404; out-of-scope fields are omitted.",
	}
	applicationSupervisorAccess = httproute.Access{
		Roles:             []string{accessRoleSupervisor},
		Ownership:         accessOwnershipStaffScoped,
		Office:            accessOfficeApplication,
		RequiresPrincipal: true,
		Description:       "A supervisor whose active office is in scope and matches the application's serving office routes a submitted or held application to the legal officer queue.",
	}
	legalQueueAccess = httproute.Access{
		Roles:             []string{accessRoleLegalOfficer},
		Ownership:         accessOfficeOwn,
		Office:            accessOfficeOwn,
		RequiresPrincipal: true,
		Description:       "A legal officer with an assigned active office in scope; the queue lists open legal referrals in the officer's own office with holds and the processing clock.",
	}
	transferWithdrawAccess = httproute.Access{
		Roles:             []string{accessRoleApplicant, accessRoleMaker, accessRoleChecker},
		Ownership:         accessOwnerOrMaker,
		Office:            accessOfficeParty,
		RequiresPrincipal: true,
		Description:       "The requester or a maker in the sending office may withdraw a pending transfer.",
	}
	transferRejectAccess = httproute.Access{
		Roles:             []string{accessRoleSupervisor},
		Ownership:         accessOwnershipStaffScoped,
		Office:            accessOfficeParty,
		RequiresPrincipal: true,
		Description:       "A sending office supervisor may reject a pending transfer. After handover only a receiving office supervisor may reject it.",
	}
	transferApproveAccess = httproute.Access{
		Roles:             []string{accessRoleSupervisor},
		Ownership:         accessOwnershipStaffScoped,
		Office:            accessOfficeParty,
		SeparationOfDuty:  true,
		RequiresPrincipal: true,
		Description:       "A supervisor assigned to the sending office and segment who did not request the transfer hands it over. The requester and other roles receive 403; a supervisor in another office, including the destination office, receives not found.",
	}
	transferArchiveAccess = httproute.Access{
		Roles:             []string{accessRoleSupervisor},
		Ownership:         accessOwnershipStaffScoped,
		Office:            accessOfficeParty,
		RequiresPrincipal: true,
		Description:       "A supervisor in the destination office records an optional physical archive barcode and receipt on an accepted transfer; a supervisor in another office receives not found.",
	}
	transferRelocationAccess = httproute.Access{
		Roles:             []string{accessRoleApplicant, accessRoleMaker},
		Ownership:         accessOwnerOrMaker,
		Office:            accessOfficeParty,
		RequiresPrincipal: true,
		Description:       "The taxpayer owner, or a maker assigned to the taxpayer's serving office and segment, requests a relocation. Another applicant or an out-of-scope maker receives 404; other roles receive 403.",
	}
	transferOfficerAccess = httproute.Access{
		Roles:             []string{accessRoleMaker, accessRoleChecker},
		Ownership:         accessOwnershipStaffSameOffice,
		Office:            accessOfficeParty,
		RequiresPrincipal: true,
		Description:       "A maker or checker assigned to the taxpayer's serving office and segment opens the case in that office. An out-of-scope officer receives 404; other roles, including the owner, receive 403.",
	}
	transferReadAccess = httproute.Access{
		Roles:             []string{accessRoleApplicant, accessRoleMaker, accessRoleChecker, accessRoleAuditor},
		Ownership:         accessOwnerOrStaff,
		Office:            accessOfficeParty,
		RequiresPrincipal: true,
		Description:       "The taxpayer owner, or a maker, checker or auditor assigned to the serving office and segment or to an office holding transferred dossier access. An out-of-scope officer receives 404; any other caller, including another applicant, receives 403.",
	}
	transferSupervisorQueueAccess = httproute.Access{
		Roles:             []string{accessRoleSupervisor},
		Ownership:         accessOfficeOwn,
		Office:            accessOfficeOwn,
		RequiresPrincipal: true,
		Description:       "A supervisor with an assigned active office in scope; the queue lists pending transfer cases whose sending office is the supervisor's own office, and each read is audited. Other roles receive 403.",
	}
	transferAcceptanceAccess = httproute.Access{
		Roles:             []string{accessRoleSupervisor},
		Ownership:         accessOwnershipStaffScoped,
		Office:            accessOfficeParty,
		RequiresPrincipal: true,
		Description:       "Only a supervisor in the destination office may accept a transfer. A supervisor in another office receives 404.",
	}
	legalWithdrawalAccess = httproute.Access{
		Roles:             []string{accessRoleSupervisor},
		Ownership:         accessOwnershipStaffScoped,
		Office:            accessOfficeApplication,
		RequiresPrincipal: true,
		Description:       "Only the referring supervisor in the serving office can withdraw an open referral.",
	}
	legalOpinionAccess = httproute.Access{
		Roles:             []string{accessRoleLegalOfficer},
		Ownership:         accessOwnershipStaffScoped,
		Office:            accessOfficeApplication,
		RequiresPrincipal: true,
		Description:       "A legal officer whose active office is in scope and matches the referral's office records a written opinion and evidence references.",
	}
	sharedContactAccess = httproute.Access{
		Roles:             []string{accessRoleChecker},
		Ownership:         accessOfficeOwn,
		Office:            accessOfficeOwn,
		RequiresPrincipal: true,
		Description:       "A checker with an assigned active office in scope; only shared contacts within the checker’s field and office scope are listed.",
	}

	overdueReviewsAccess = httproute.Access{
		Roles:             []string{accessRoleSupervisor},
		Ownership:         accessOfficeOwn,
		Office:            accessOfficeOwn,
		RequiresPrincipal: true,
		Description:       "A supervisor lists overdue reviews in their active office.",
	}
	applicationCheckerQueueAccess = httproute.Access{
		Roles:             []string{accessRoleChecker},
		Ownership:         accessOfficeOwn,
		Office:            accessOfficeOwn,
		RequiresPrincipal: true,
		Description:       "A checker with an assigned active office in scope; the queue lists submitted and held applications in the checker's own office.",
	}
	taxpayerHistoryAccess = httproute.Access{
		Roles:             []string{accessRoleChecker, accessRoleAuditor},
		Ownership:         accessOwnershipStaffSameOffice,
		Office:            accessOfficeParty,
		RequiresPrincipal: true,
		Description:       "A checker or auditor assigned to the serving office and taxpayer segment.",
	}
	partyStaffAccess = httproute.Access{
		Roles:             []string{accessRoleMaker, accessRoleChecker, accessRoleAuditor},
		Ownership:         accessOwnershipStaffSameOffice,
		Office:            accessOfficeParty,
		RequiresPrincipal: true,
		Description:       "A maker, checker or auditor whose active office is in scope and matches the party's serving office.",
	}
	partyOwnerOrStaffAccess = httproute.Access{
		Roles:             []string{accessRoleApplicant, accessRoleMaker, accessRoleChecker, accessRoleAuditor},
		Ownership:         accessOwnerOrStaff,
		Office:            accessOfficeParty,
		RequiresPrincipal: true,
		Description:       "The party owner, or a maker, checker or auditor whose active office is in scope and matches the party's serving office. Another applicant receives 404; other roles receive 403.",
	}
	taxRequestAccess = httproute.Access{
		Roles:     []string{accessRoleApplicant, accessRoleMaker, accessRoleSupervisor, string(auth.RoleCommissioner)},
		Ownership: accessOwnerOrStaff, Office: accessOfficeParty, RequiresPrincipal: true,
		Description: "The owner or a scoped maker may request types. Only a scoped supervisor or commissioner may authorise an evidenced backdate for another party.",
	}
	partyOwnerOrMakerAccess = httproute.Access{
		Roles:             []string{accessRoleApplicant, accessRoleMaker},
		Ownership:         accessOwnerOrMaker,
		Office:            accessOfficeParty,
		RequiresPrincipal: true,
		Description:       "The party owner, or a maker whose active office is in scope and matches the party's serving office. Other roles receive 403.",
	}
	partyMakerAccess = httproute.Access{
		Roles:             []string{accessRoleMaker},
		Ownership:         "maker_same_office",
		Office:            accessOfficeParty,
		RequiresPrincipal: true,
		Description:       "A maker whose active office is in scope and matches the party's serving office.",
	}
	ownershipReadAccess = httproute.Access{
		Roles:             []string{accessRoleChecker, accessRoleAuditor, string(auth.RoleFinancialIntelligence)},
		Ownership:         "staff_or_scoped_investigator",
		Office:            "party_same_office_for_staff",
		RequiresPrincipal: true,
		Description:       "A same-office checker or auditor, or a financial intelligence investigator with a current warrant or agreement covering this taxpayer.",
	}
	partyOwnershipCheckerAccess = httproute.Access{
		Roles:             []string{accessRoleChecker},
		Ownership:         accessOwnershipCheckerIndependent,
		Office:            accessOfficeParty,
		SeparationOfDuty:  true,
		RequiresPrincipal: true,
		Description:       "A checker whose active office is in scope and matches the party's serving office, independent of the declaration submitter.",
	}
	partyCheckerAccess = httproute.Access{
		Roles:             []string{accessRoleChecker},
		Ownership:         accessOwnershipCheckerIndependent,
		Office:            accessOfficeParty,
		SeparationOfDuty:  true,
		RequiresPrincipal: true,
		Description:       "A checker whose active office is in scope and matches the party's serving office, and who is not a contributor to the registration or the maker of the status proposal.",
	}
	typeActivateAccess = httproute.Access{
		Roles:             []string{accessRoleService, accessRoleChecker},
		Ownership:         "service_or_checker_same_office",
		Office:            accessOfficeParty,
		SeparationOfDuty:  true,
		RequiresPrincipal: true,
		Description:       "A service principal with an assigned active office in scope, or a checker who is independent of the type registration's contributors and whose active office matches the party's serving office.",
	}
	dueWorkAccess = httproute.Access{
		Roles:             []string{accessRoleService, accessRoleMaker, accessRoleChecker},
		Ownership:         accessNone,
		Office:            "actor_active_office",
		RequiresPrincipal: true,
		Description:       "A service principal with an assigned active office in scope, or a maker or checker whose active office is valid and in scope.",
	}
	selfProfileAccess = httproute.Access{
		Ownership:         accessOwner,
		Office:            accessNone,
		RequiresPrincipal: true,
		Description:       "Any authenticated principal reading the party whose owner is its own principal ID; it cannot address another party.",
	}
	suspensionCaseCheckAccess = httproute.Access{
		Roles:             []string{accessRoleMaker, accessRoleChecker, accessRoleAuditor, accessRoleService},
		Ownership:         accessOwnershipStaffScoped,
		Office:            accessOfficeParty,
		RequiresPrincipal: true,
		Description:       "A maker, checker, auditor or service whose office is in scope and matches the party's serving office reads the scoped suspension case check; out-of-scope callers receive not found and unauthorised callers receive forbidden.",
	}
	suspensionGateAccess = httproute.Access{
		Roles:             []string{accessRoleChecker, accessRoleService},
		Ownership:         "service_or_checker_same_office",
		Office:            accessOfficeParty,
		RequiresPrincipal: true,
		Description:       "A checker or service whose office is in scope and matches the party's serving office records one independent suspension clearance gate outcome.",
	}
	suspensionFinalDecisionAccess = httproute.Access{
		Roles:             []string{accessRoleChecker},
		Ownership:         accessOwnershipCheckerIndependent,
		Office:            accessOfficeParty,
		SeparationOfDuty:  true,
		RequiresPrincipal: true,
		Description:       "A checker whose office is in scope and matches the party's serving office, independent of the initiator and contributors, performs the final suspension decision after all three gates pass.",
	}
	suspensionCloseAccess = httproute.Access{
		Roles:             []string{accessRoleChecker},
		Ownership:         accessOwnershipCheckerIndependent,
		Office:            accessOfficeParty,
		SeparationOfDuty:  true,
		RequiresPrincipal: true,
		Description:       "A checker whose office is in scope and matches the party's serving office, independent of the type registration's contributors, closes an open suspension case with a reason without suspending the tax type.",
	}
	suspensionQueueAccess = httproute.Access{
		Roles:             []string{accessRoleChecker},
		Ownership:         accessOfficeOwn,
		Office:            accessOfficeOwn,
		RequiresPrincipal: true,
		Description:       "A checker with an assigned active office in scope; the queue lists approved suspension expiry cases in the checker's own office with both reactivation and closure referral options.",
	}
	suspensionExtensionAccess = httproute.Access{
		Roles:             []string{accessRoleChecker},
		Ownership:         accessOwnershipCheckerIndependent,
		Office:            accessOfficeParty,
		SeparationOfDuty:  true,
		RequiresPrincipal: true,
		Description:       "A checker whose office is in scope and matches the party's serving office, independent of the initiator and contributors, records an evidenced extension request carrying its reason and end date within the reason ceiling.",
	}
	suspensionReferralAccess = httproute.Access{
		Roles:             []string{accessRoleChecker},
		Ownership:         accessOwnershipCheckerIndependent,
		Office:            accessOfficeParty,
		SeparationOfDuty:  true,
		RequiresPrincipal: true,
		Description:       "A checker whose office is in scope and matches the party's serving office, independent of the initiator and contributors, refers an approved suspension case in the expiry review queue for reactivation or closure.",
	}
)

// NewHandler returns the HTTP handler for registration decisions, review
// queue, duplicate resolution, withdrawal, return, rejection, approval,
// scoped TIN lookup and the owner's own profile.
func NewHandler(svc *Service) http.Handler {
	h := handler{svc: svc}
	mux := httproute.NewMux()
	h.frequencyRoutes(mux)
	h.printRoutes(mux)
	h.noticeRoutes(mux)
	h.riskReviewRoutes(mux)
	mux.Handle("/api/v1/registrations/light", h.handleLight, httproute.POST(createApplicationAccess))
	mux.Handle("/api/v1/registrations/{id}/pass/convert", h.handleConversion, httproute.POST(applicationOwnerAccess))
	mux.Handle("/api/v1/registrations/{id}/pass/use", h.handlePassAction(actionPassUsed), httproute.POST(applicationOwnerAccess))
	mux.Handle("/api/v1/registrations/{id}/pass/revocation", h.handlePassAction(actionPassRequested), httproute.POST(applicationMakerAccess))
	mux.Handle("/api/v1/registrations/{id}/pass/revocation/approve", h.handlePassAction(actionPassRevoked), httproute.POST(applicationCheckerAccess))
	mux.Handle("/api/v1/registrations/shared-contacts", h.handleSharedContacts, httproute.GET(sharedContactAccess))
	mux.Handle("/api/v1/registrations/overdue-reviews", h.handleQueue(h.svc.OverdueReviews), httproute.GET(overdueReviewsAccess))
	seniorQueueAccess := applicationCheckerQueueAccess
	seniorQueueAccess.Roles = []string{string(auth.RoleSeniorApprover)}
	seniorQueueAccess.Description = "Senior approvers see escalated applications in their own office."
	escalateAccess := applicationCheckerAccess
	escalateAccess.Roles = []string{accessRoleChecker, accessRoleSupervisor}
	escalateAccess.Description = "An independent checker or supervisor in the serving office may escalate."
	decisionAccess := applicationCheckerAccess
	decisionAccess.Roles = []string{accessRoleChecker, string(auth.RoleSeniorApprover)}
	decisionAccess.Description = "Escalated applications require an independent senior approver in the serving office. Other applications require a checker."
	mux.Handle("/api/v1/registrations/senior-queue", h.handleQueue(h.svc.SeniorQueue), httproute.GET(seniorQueueAccess))
	mux.Handle("/api/v1/registrations/{id}/escalate", h.handleEscalate, httproute.POST(escalateAccess))
	mux.Handle("/api/v1/registrations/review-queue", h.handleQueue(h.svc.ReviewQueue), httproute.GET(applicationCheckerQueueAccess))
	controller := applicationCheckerQueueAccess
	controller.SeparationOfDuty = true
	controller.Description = "Independent checkers see open blocking cases in their active office, excluding their own work."
	mux.Handle("/api/v1/registrations/controller-queue", h.handleQueue(h.svc.ControllerQueue), httproute.GET(controller))
	detail := applicationOwnerOrStaffAccess
	detail.Roles = []string{accessRoleApplicant, accessRoleMaker, accessRoleChecker, accessRoleAuditor, accessRoleSupervisor, accessRoleLegalOfficer}
	detail.Description = "The owner or staff in the serving office. Independent checkers see full comparisons and supervisors see advisory matches."
	mux.Handle("/api/v1/registrations/{id}", h.handleApplication, httproute.GET(detail))
	mux.Handle("/api/v1/registrations/{id}/changes", h.handleChanges, httproute.GET(applicationChangesAccess))
	mux.Handle("/api/v1/registrations/{id}/submit", h.handleSubmit, httproute.POST(applicationOwnerOrMakerAccess))
	mux.Handle("/api/v1/registrations/{id}/receipt/reprint", h.handleReprintReceipt, httproute.POST(applicationOwnerOrMakerAccess))
	mux.Handle("/api/v1/registrations/{id}/withdraw", h.handleWithdraw, httproute.POST(applicationOwnerOrMakerAccess))
	mux.Handle("/api/v1/registrations/{id}/documentary-review", h.handleDocumentaryReview, httproute.POST(applicationCheckerAccess))
	mux.Handle("/api/v1/registrations/{id}/verification-cycles", h.handleCheckCycle, httproute.POST(applicationCheckerAccess))
	mux.Handle("/api/v1/registrations/{id}/verification-results", h.handleCheckResult, httproute.POST(providerResultAccess))
	mux.Handle("/api/v1/registrations/{id}/return", h.handleReturn, httproute.POST(decisionAccess))
	mux.Handle("/api/v1/registrations/{id}/reject", h.handleReject, httproute.POST(decisionAccess))
	mux.Handle("/api/v1/registrations/{id}/revise", h.handleRevise, httproute.POST(applicationOwnerOrMakerAccess))
	supervisor := applicationSupervisorAccess
	supervisor.Description = "A supervisor in the application's serving office manages an existing review claim."
	mux.Handle("/api/v1/registrations/{id}/claim", h.handleClaim(actionClaim), httproute.POST(applicationCheckerAccess))
	mux.Handle("/api/v1/registrations/{id}/release", h.handleClaim(actionRelease), httproute.POST(supervisor))
	mux.Handle("/api/v1/registrations/{id}/reassign", h.handleClaim(actionReassign), httproute.POST(supervisor))
	mux.Handle("/api/v1/registrations/{id}/approval-policy", h.handleApprovalPolicy, httproute.GET(httproute.Access{
		Roles:             []string{accessRoleMaker, accessRoleChecker},
		Ownership:         accessOwnershipStaffSameOffice,
		Office:            accessOfficeApplication,
		RequiresPrincipal: true,
		Description:       "A maker or checker assigned to the application office and segment, including contributors.",
	}))
	approvalAccess := decisionAccess
	approvalAccess.Roles = []string{accessRoleChecker, string(auth.RoleSeniorApprover), accessRoleSupervisor}
	approvalAccess.Description = "An independent checker in the serving office may approve. An independent supervisor may also approve a compulsory application. Escalated applications require an independent senior approver."
	mux.Handle("/api/v1/registrations/{id}/approve", h.handleApprove, httproute.POST(approvalAccess))
	mux.Handle("/api/v1/registrations/{id}/candidates/{candidate}/resolve", h.handleResolve, httproute.POST(applicationCheckerAccess))
	mux.Handle("/api/v1/registrations/{id}/legal-referrals", h.handleLegalReferral, httproute.POST(applicationSupervisorAccess))
	mux.Handle("/api/v1/legal-referrals/review-queue", h.handleLegalQueue, httproute.GET(legalQueueAccess))
	mux.Handle("/api/v1/legal-referrals/{reference}/withdraw", h.handleLegalWithdrawal, httproute.POST(legalWithdrawalAccess))
	mux.Handle("/api/v1/legal-referrals/{reference}/opinion", h.handleLegalOpinion, httproute.POST(legalOpinionAccess))
	mux.Handle("/api/v1/registrations/{id}/selections/evaluate", h.handleEvaluateApplication, httproute.POST(applicationOwnerOrStaffAccess))
	mux.Handle("/api/v1/taxpayers/{tin}/emergency-grants", h.handleEmergencyGrant, httproute.POST(httproute.Access{
		Roles: []string{accessRoleSupervisor}, Ownership: accessOwnershipStaffScoped, Office: accessOfficeParty, SeparationOfDuty: true, RequiresPrincipal: true,
		Description: "A supervisor in the dossier's office, district and segment may authorize a different officer.",
	}))
	mux.Handle("/api/v1/taxpayers/{tin}/reveal", h.handleReveal, httproute.POST(httproute.Access{
		Roles: []string{accessRoleMaker, accessRoleChecker, accessRoleAuditor, accessRoleSupervisor}, Ownership: accessOwnershipStaffScoped, Office: accessOfficeParty, RequiresPrincipal: true,
		Description: "Staff with current district, office, segment and pack permission for the requested field must supply a purpose.",
	}))
	lookupAccess := partyStaffAccess
	lookupAccess.Description = "A maker, checker or auditor with ordinary dossier access or a valid emergency read grant for this taxpayer and purpose."
	mux.Handle("/api/v1/taxpayers/{tin}", h.handleLookup, httproute.GET(lookupAccess))
	mux.Handle("/api/v1/taxpayers/{tin}/tax-types", h.handleTaxTypes, httproute.GET(partyOwnerOrStaffAccess), httproute.POST(taxRequestAccess))
	mux.Handle("/api/v1/taxpayers/{tin}/tax-types/evaluate", h.handleEvaluateTaxChoices, httproute.POST(partyOwnerOrStaffAccess))
	mux.Handle("/api/v1/accreditations/{reference}/refund-certificates", h.handleRefundProposal, httproute.POST(partyMakerAccess))
	mux.Handle("/api/v1/accreditations/{reference}/refund-certificates/{request}/approve", h.handleRefundApproval, httproute.POST(partyCheckerAccess))
	mux.Handle("/api/v1/refunds/certificates/{serial}", h.handleRefundStatus, httproute.GET(httproute.Access{Roles: []string{accessRoleService}, Ownership: accessNone, Office: accessNone, RequiresPrincipal: true, Description: "The simulated Refunds service checks certificate validity by serial."}))
	mux.Handle("/api/v1/programme-applications", h.handleProgrammeQueue, httproute.GET(httproute.Access{Roles: []string{accessRoleApplicant, accessRoleChecker}, Ownership: accessOwnerOrStaff, Office: accessOfficeParty, RequiresPrincipal: true, Description: "Applicants see their own applications. Checkers see pending applications in their assigned office and segments."}))
	mux.Handle("/api/v1/programme-applications/{reference}/submit", h.handleProgrammeSubmit, httproute.POST(ownerClosureAccess))
	mux.Handle("/api/v1/programme-applications/{reference}/review", h.handleProgrammeReview, httproute.POST(partyCheckerAccess))
	mux.Handle("/api/v1/programme-applications/{reference}/approve", h.handleProgrammeApproval, httproute.POST(partyCheckerAccess))
	mux.Handle("/api/v1/accreditations/expiring", h.handleExpiringAccreditations, httproute.GET(partyStaffAccess))
	mux.Handle("/api/v1/accreditations/{reference}/status-requests", h.handleAccreditationProposal, httproute.POST(partyMakerAccess))
	mux.Handle("/api/v1/accreditations/{reference}/status-requests/{request}/approve", h.handleAccreditationApproval, httproute.POST(partyCheckerAccess))
	mux.Handle("/api/v1/accreditations/{reference}/status", h.handleAccreditationStatus, httproute.GET(partyStaffAccess))
	mux.Handle("/api/v1/taxpayers/{tin}/successions", h.handleSuccession, httproute.POST(partyMakerAccess))
	mux.Handle("/api/v1/taxpayers/{tin}/successions/{reference}/approve", h.handleSuccessionApproval, httproute.POST(partyCheckerAccess))
	mux.Handle("/api/v1/taxpayers/{tin}/customs-codes", h.handleCustomsCodeLink, httproute.POST(partyOwnerOrMakerAccess))
	const secondaryPathPrefix = "/api/v1/taxpayers/{tin}/secondary-identifiers"
	mux.Handle(secondaryPathPrefix, h.handleSecondary, httproute.GET(partyStaffAccess), httproute.POST(partyMakerAccess))
	mux.Handle(secondaryPathPrefix+"/{request}/approve", h.secondaryDecision(secondaryApproved), httproute.POST(partyCheckerAccess))
	mux.Handle(secondaryPathPrefix+"/{request}/reject", h.secondaryDecision(secondaryRejected), httproute.POST(partyCheckerAccess))
	mux.Handle("/api/v1/taxpayers/secondary-lookup", h.handleSecondaryLookup, httproute.POST(partyStaffAccess))
	mux.Handle("/api/v1/taxpayers/{tin}/representative-agents", h.handleRepresentativeRegistration, httproute.POST(partyOwnerOrMakerAccess))
	mux.Handle("/api/v1/taxpayers/{tin}/representative-agents/{agent}/status-requests", h.handleRoleChangePropose, httproute.POST(partyMakerAccess))
	mux.Handle("/api/v1/taxpayers/{tin}/representative-agents/{agent}/status-requests/{request}/approve", h.handleRoleChangeApprove, httproute.POST(partyCheckerAccess))
	mux.Handle("/api/v1/taxpayers/{tin}/representative-agents/{agent}/status-requests/{request}/reject", h.handleRoleChangeReject, httproute.POST(partyCheckerAccess))
	mux.Handle("/api/v1/taxpayers/{tin}/relationships", h.handleRelationships, httproute.GET(partyOwnerOrStaffAccess))
	mux.Handle("/api/v1/taxpayers/{tin}/ownership-declarations", h.handleOwnershipSubmit, httproute.POST(partyOwnerOrMakerAccess))
	mux.Handle("/api/v1/taxpayers/{tin}/ownership-declarations/{reference}/approve", h.handleOwnershipApprove, httproute.POST(partyOwnershipCheckerAccess))
	mux.Handle("/api/v1/taxpayers/{tin}/ownership-export", h.handleOwnershipExport, httproute.GET(ownershipReadAccess))
	mux.Handle("/api/v1/taxpayers/{tin}/effective-ownership", h.handleEffectiveOwnership, httproute.GET(ownershipReadAccess))
	const delegatedPath = "/api/v1/taxpayers/{tin}/mandates/{mandate}"
	access := httproute.Access{Roles: []string{accessRoleApplicant}, Ownership: "representative_owner", Office: accessNone, RequiresPrincipal: true, Description: "The verified representative's owner with an active mandate covering the client, action and tax type."}
	mux.Handle(delegatedPath+"/tax-types/{type}", h.handleDelegated(delegatedView), httproute.GET(access))
	mux.Handle(delegatedPath+"/tax-types/{type}/history", h.handleDelegated(delegatedHistory), httproute.GET(access))
	mux.Handle(delegatedPath+"/tax-types", h.handleDelegated(delegatedRequest), httproute.POST(access))
	mux.Handle(delegatedPath+"/tax-types/{reference}/withdraw", h.handleDelegated(delegatedWithdrawal), httproute.POST(access))
	mux.Handle(delegatedPath+"/profile-amendments", h.handleDelegated(delegatedAmendment), httproute.POST(access))
	mux.Handle("/api/v1/taxpayers/{tin}/mandates", h.handleMandates, httproute.GET(partyOwnerOrStaffAccess), httproute.POST(partyOwnerOrMakerAccess))
	mux.Handle("/api/v1/taxpayers/{tin}/mandates/{mandate}", h.handleMandateGet, httproute.GET(partyOwnerOrStaffAccess))
	mux.Handle("/api/v1/taxpayers/{tin}/mandates/{mandate}/accept", h.handleMandateAction("accept"), httproute.POST(partyOwnerOrMakerAccess))
	mux.Handle("/api/v1/taxpayers/{tin}/mandates/{mandate}/decline", h.handleMandateAction("decline"), httproute.POST(partyOwnerOrMakerAccess))
	mux.Handle("/api/v1/taxpayers/{tin}/mandates/{mandate}/withdraw", h.handleMandateAction("withdraw"), httproute.POST(partyOwnerOrMakerAccess))
	mux.Handle("/api/v1/taxpayers/{tin}/mandates/{mandate}/revoke", h.handleMandateAction("revoke"), httproute.POST(partyOwnerOrMakerAccess))
	mux.Handle("/api/v1/taxpayers/{tin}/mandates/{mandate}/renounce", h.handleMandateAction("renounce"), httproute.POST(partyOwnerOrMakerAccess))
	mux.Handle("/api/v1/taxpayers/{tin}/exchange-extracts/{recipient}", h.handleCRSExtract, httproute.GET(anyPrincipalAccess))
	mux.Handle("/api/v1/taxpayers/{tin}/segmentation", h.handleSegmentation, httproute.GET(partyStaffAccess))
	mux.Handle("/api/v1/taxpayers/{tin}/segmentation/{revision}", h.handleSegmentationRevision, httproute.GET(partyStaffAccess))
	mux.Handle("/api/v1/civil-death-notifications", h.handleCivilDeath, httproute.POST(partyMakerAccess))
	servicePartyAccess := httproute.Access{
		Roles: []string{accessRoleService}, Ownership: accessOwnershipStaffSameOffice, Office: accessOfficeParty,
		RequiresPrincipal: true, Description: "A service assigned to the serving office and taxpayer segment.",
	}
	mux.Handle("/api/v1/customs/parties/{tin}/changes", h.handleCustomsChange, httproute.POST(servicePartyAccess))
	mux.Handle("/api/v1/customs/parties/{tin}", h.handleCustomsParty, httproute.GET(servicePartyAccess))
	mux.Handle("/api/v1/registrations/{registration_reference}/snapshot", h.handleRegistrationSnapshot, httproute.GET(servicePartyAccess))
	mux.Handle(RefundSettlementPath, h.handleRefundSettlement, httproute.POST(servicePartyAccess))
	mux.Handle("/api/v1/taxpayers/{tin}/history", h.handleTaxpayerHistory, httproute.GET(taxpayerHistoryAccess))
	mux.Handle("/api/v1/taxpayers/{tin}/status", h.handleTaxpayerStatus, httproute.GET(partyOwnerOrStaffAccess))
	mux.Handle("/api/v1/taxpayers/{tin}/closure-requests", h.handleOwnerClosures, httproute.GET(ownerClosureAccess), httproute.POST(ownerClosureAccess))
	mux.Handle("/api/v1/taxpayers/{tin}/closure-requests/{request}/withdraw", h.handleOwnerClosureWithdrawal, httproute.POST(ownerClosureAccess))
	mux.Handle("/api/v1/taxpayers/{tin}/status-requests", h.handleTaxpayerStatusRequests, httproute.GET(partyOwnerOrStaffAccess), httproute.POST(partyMakerAccess))
	mux.Handle("/api/v1/taxpayers/{tin}/status-requests/{request}/approve", h.handleTaxpayerStatusApprove, httproute.POST(partyCheckerAccess))
	mux.Handle("/api/v1/taxpayers/{tin}/status-requests/{request}/reject", h.handleTaxpayerStatusReject, httproute.POST(partyCheckerAccess))
	mux.Handle("/api/v1/taxpayers/{tin}/status-requests/{request}/withdraw", h.handleTaxpayerStatusWithdraw, httproute.POST(partyOwnerOrMakerAccess))
	mux.Handle("/api/v1/taxpayers/{tin}/status-requests/{request}/send-back", h.handleClosureReview(sendBackClosure), httproute.POST(partyCheckerAccess))
	mux.Handle("/api/v1/taxpayers/{tin}/status-requests/{request}/hold", h.handleClosureReview(holdClosure), httproute.POST(partyMakerAccess))
	mux.Handle("/api/v1/taxpayers/{tin}/status-requests/{request}/resubmit", h.handleClosureReview(resubmitClosure), httproute.POST(partyMakerAccess))
	mux.Handle("/api/v1/taxpayers/{tin}/status-requests/{request}/verification", h.handleDeregistrationVerification, httproute.GET(partyOwnerOrStaffAccess), httproute.POST(partyMakerAccess))
	mux.Handle("/api/v1/taxpayers/{tin}/document-replacements", h.handleDocumentReplacements, httproute.GET(partyOwnerOrStaffAccess), httproute.POST(partyMakerAccess))
	mux.Handle("/api/v1/taxpayers/{tin}/document-replacements/{request}/approve", h.handleDocumentReplacementApprove, httproute.POST(partyCheckerAccess))
	mux.Handle("/api/v1/taxpayers/{tin}/document-replacements/{request}/reject", h.handleDocumentReplacementReject, httproute.POST(partyCheckerAccess))
	mux.Handle("/api/v1/taxpayers/{tin}/permissions", h.handleEffectivePermissions, httproute.GET(partyOwnerOrStaffAccess))
	mux.Handle("/api/v1/taxpayers/{tin}/effective-permissions", h.handleEffectivePermissions, httproute.GET(partyOwnerOrStaffAccess))
	mux.Handle("/api/v1/taxpayer-status-requests/{request}/approve", h.handleTaxpayerStatusApprove, httproute.POST(partyCheckerAccess))
	mux.Handle("/api/v1/taxpayer-status-requests/{request}/reject", h.handleTaxpayerStatusReject, httproute.POST(partyCheckerAccess))
	mux.Handle("/api/v1/parent-status-requests/{request}/approve", h.handleTaxpayerStatusApprove, httproute.POST(partyCheckerAccess))
	mux.Handle("/api/v1/parent-status-requests/{request}/reject", h.handleTaxpayerStatusReject, httproute.POST(partyCheckerAccess))
	mux.Handle("/api/v1/taxpayers/{tin}/tax-types/{reference}/details", h.proposeDetails, httproute.POST(partyOwnerOrMakerAccess))
	mux.Handle("/api/v1/taxpayers/{tin}/tax-types/{reference}/details/approve", h.approveDetails, httproute.POST(partyCheckerAccess))
	mux.Handle("/api/v1/taxpayers/{tin}/tax-types/membership", h.handleMembership, httproute.GET(partyOwnerOrStaffAccess))
	mux.Handle("/api/v1/taxpayers/{tin}/membership", h.handleMembership, httproute.GET(partyOwnerOrStaffAccess))
	mux.Handle("/api/v1/taxpayers/{tin}/memberships", h.handleMembership, httproute.GET(partyOwnerOrStaffAccess))
	mux.Handle("/api/v1/taxpayers/{tin}/memberships/{date}", h.handleMembership, httproute.GET(partyOwnerOrStaffAccess))
	reviewAccess := partyCheckerAccess
	reviewAccess.Roles = []string{accessRoleChecker, accessRoleSupervisor}
	reviewAccess.Description = "An independent reviewer in the serving office with the role required by the pinned tier."
	typeApprovalAccess := reviewAccess
	typeApprovalAccess.Description = "An independent reviewer in the serving office must hold the current pinned role. A supervisor may also approve a compulsory request with a single checker tier."
	holdAccess := applicationSupervisorAccess
	holdAccess.Office = accessOfficeParty
	holdAccess.Description = "A supervisor in the serving office routes a pending type request to the legal queue."
	mux.Handle("/api/v1/taxpayers/{tin}/tax-types/{reference}/legal-referrals", h.handleTypeReferral, httproute.POST(holdAccess))
	for _, path := range []string{
		"/api/v1/taxpayers/{tin}/tax-types/{reference}",
		"/api/v1/type-registrations/{reference}",
	} {
		mux.Handle(path+"/approve", h.handleTypeApprove, httproute.POST(typeApprovalAccess))
		mux.Handle(path+"/reject", h.handleTypeReject, httproute.POST(reviewAccess))
		mux.Handle(path+"/withdraw", h.handleTypeWithdraw, httproute.POST(partyOwnerOrMakerAccess))
		mux.Handle(path+"/cancel", h.handleTypeWithdraw, httproute.POST(partyOwnerOrMakerAccess))
		mux.Handle(path+"/activate", h.handleTypeActivate, httproute.POST(typeActivateAccess))
		mux.Handle(path+"/status-requests", h.handleTypeStatusPropose, httproute.POST(partyOwnerOrMakerAccess))
		mux.Handle(path+"/status-requests/{request}/approve", h.handleTypeStatusApprove, httproute.POST(partyCheckerAccess))
		mux.Handle(path+"/status-requests/{request}/reject", h.handleTypeStatusReject, httproute.POST(partyCheckerAccess))
		mux.Handle(path+"/status-requests/{request}/withdraw", h.handleTypeStatusWithdraw, httproute.POST(partyOwnerOrMakerAccess))
		mux.Handle(path+"/status-requests/{request}/cancel", h.handleTypeStatusWithdraw, httproute.POST(partyOwnerOrMakerAccess))
	}
	mux.Handle("/api/v1/type-status-requests/{request}/approve", h.handleTypeStatusApprove, httproute.POST(partyCheckerAccess))
	mux.Handle("/api/v1/type-status-requests/{request}/reject", h.handleTypeStatusReject, httproute.POST(partyCheckerAccess))
	mux.Handle("/api/v1/type-status-requests/{request}/withdraw", h.handleTypeStatusWithdraw, httproute.POST(partyOwnerOrMakerAccess))
	mux.Handle("/api/v1/type-status-requests/{request}/cancel", h.handleTypeStatusWithdraw, httproute.POST(partyOwnerOrMakerAccess))
	mux.Handle("/api/v1/taxpayers/{tin}/tax-types/{reference}/status-requests/{request}/send-back", h.handleClosureReview(sendBackClosure), httproute.POST(partyCheckerAccess))
	mux.Handle("/api/v1/taxpayers/{tin}/tax-types/{reference}/status-requests/{request}/hold", h.handleClosureReview(holdClosure), httproute.POST(partyMakerAccess))
	mux.Handle("/api/v1/taxpayers/{tin}/tax-types/{reference}/status-requests/{request}/resubmit", h.handleClosureReview(resubmitClosure), httproute.POST(partyMakerAccess))
	mux.Handle("/api/v1/taxpayers/{tin}/tax-types/{reference}/status-requests/{request}/verification", h.handleDeregistrationVerification, httproute.GET(partyOwnerOrStaffAccess), httproute.POST(partyMakerAccess))
	mux.Handle("/api/v1/suspension-cases/{reference}", h.handleSuspensionCaseCheck, httproute.GET(suspensionCaseCheckAccess))
	for _, gate := range []struct {
		path string
		kind string
	}{
		{"/api/v1/suspension-cases/{reference}/checks/open_cases", SuspensionCheckOpenCases},
		{"/api/v1/suspension-cases/{reference}/checks/unposted_returns", SuspensionCheckUnpostedReturns},
		{"/api/v1/suspension-cases/{reference}/checks/balances", SuspensionCheckBalances},
	} {
		mux.Handle(gate.path, h.handleSuspensionGate(gate.kind), httproute.POST(suspensionGateAccess))
	}
	mux.Handle("/api/v1/suspension-cases/{reference}/approve", h.handleSuspensionApprove, httproute.POST(suspensionFinalDecisionAccess))
	mux.Handle("/api/v1/suspension-cases/{reference}/reject", h.handleSuspensionClose((*Service).RejectSuspensionCase), httproute.POST(suspensionCloseAccess))
	mux.Handle("/api/v1/suspension-cases/{reference}/withdraw", h.handleSuspensionClose((*Service).WithdrawSuspensionCase), httproute.POST(suspensionCloseAccess))
	mux.Handle("/api/v1/suspension-cases/review-queue", h.handleSuspensionReviewQueue, httproute.GET(suspensionQueueAccess))
	mux.Handle("/api/v1/suspension-cases/{reference}/extensions", h.handleSuspensionExtension, httproute.POST(suspensionExtensionAccess))
	mux.Handle("/api/v1/suspension-cases/{reference}/referrals", h.handleSuspensionReferral, httproute.POST(suspensionReferralAccess))
	for _, path := range []string{
		"/api/v1/due-work", "/api/v1/due-work/run", "/api/v1/due-work/complete",
		"/api/v1/registrations/due-work", "/api/v1/registrations/due-work/run", "/api/v1/registrations/due",
		"/api/v1/taxpayers/due-work", "/api/v1/taxpayers/due-work/run", "/api/v1/taxpayers/due",
		"/api/v1/daily-run", "/api/v1/daily-run/run", "/api/v1/daily-work", "/api/v1/daily-work/run",
		"/api/v1/scheduler/run",
	} {
		mux.Handle(path, h.handleDueWork, httproute.POST(dueWorkAccess))
	}
	for _, path := range []string{
		"/api/v1/trader-enquiries", "/api/v1/trader-enquiries/{recipient}/{tin}",
		"/api/v1/enquiries", "/api/v1/enquiries/{recipient}/{tin}",
		"/api/v1/taxpayers/{tin}/enquiries/{recipient}", "/api/v1/taxpayers/{tin}/enquiry/{recipient}",
	} {
		mux.Handle(path, h.handleTraderEnquiry, httproute.GET(anyPrincipalAccess))
	}
	mux.Handle("/api/v1/profile", h.handleProfile, httproute.GET(selfProfileAccess))
	mux.Handle("/api/v1/profile/refund-certificates/{serial}", h.handleCertificate(credential.KindRefund), httproute.GET(selfProfileAccess))
	mux.Handle("/api/v1/profile/certificate", h.handleCertificate(""), httproute.GET(selfProfileAccess))
	mux.Handle("/api/v1/profile/closures/{request}/certificate", h.handleCertificate(credential.KindDeregistration), httproute.GET(selfProfileAccess))
	mux.Handle("/api/v1/profile/closures/{request}/notice", h.handleCertificate(credential.KindNotice), httproute.GET(selfProfileAccess))
	mux.Handle("/api/v1/taxpayers/{tin}/transfers", h.handleTaxpayerTransfers, httproute.GET(transferReadAccess))
	mux.Handle("/api/v1/taxpayers/{tin}/transfers/relocation", h.handleRelocation, httproute.POST(transferRelocationAccess))
	mux.Handle("/api/v1/taxpayers/{tin}/transfers/authority", h.handleAuthorityTransfer, httproute.POST(transferOfficerAccess))
	mux.Handle("/api/v1/taxpayers/{tin}/transfers/segment-change", h.handleSegmentChange, httproute.POST(transferOfficerAccess))
	mux.Handle("/api/v1/transfers/supervisor-queue", h.handleSupervisorTransferQueue, httproute.GET(transferSupervisorQueueAccess))
	queue := transferAcceptanceAccess
	queue.Description = "Only a supervisor may list incoming tasks for their active office. The list is empty when that office has no incoming tasks."
	mux.Handle("/api/v1/transfers/acceptance-tasks", h.handleTransferAcceptanceTasks, httproute.GET(queue))
	mux.Handle("/api/v1/transfers/{reference}/approve", h.handleApproveTransfer, httproute.POST(transferApproveAccess))
	mux.Handle("/api/v1/transfers/{reference}/accept", h.handleAcceptTransfer, httproute.POST(transferAcceptanceAccess))
	mux.Handle("/api/v1/transfers/{reference}/withdraw", h.handleTransferClosure(ActionTransferWithdrawn), httproute.POST(transferWithdrawAccess))
	mux.Handle("/api/v1/transfers/{reference}/reject", h.handleTransferClosure(ActionTransferRejected), httproute.POST(transferRejectAccess))
	mux.Handle("/api/v1/transfers/{reference}/archive-receipt", h.handleRecordArchiveReceipt, httproute.POST(transferArchiveAccess))
	mux.HandleUnattended("/", h.handleNotFound)
	wrapped := idempotency.New(svc.store).WithReplayRefresh(h.refreshReceipt).Handler(mux)
	return httproute.Wrap(wrapped, mux.Routes())
}

func (h handler) refreshReceipt(ctx context.Context, body []byte) ([]byte, error) {
	var snapshot struct {
		Scope     *delegation  `json:"delegation"`
		Reference string       `json:"reference"`
		Pass      *TradingPass `json:"pass"`
	}
	if len(body) == 0 || body[0] != '{' {
		return body, nil
	}
	if err := json.Unmarshal(body, &snapshot); err != nil {
		return nil, err
	}
	if snapshot.Scope != nil {
		snapshot.Scope.actor, _ = auth.PrincipalFrom(ctx)
		snapshot.Scope.requestID = api.RequestID(ctx)
		_, err := h.svc.delegatedAction(ctx, delegatedCommand{delegation: *snapshot.Scope, replay: true})
		return body, err
	}
	if snapshot.Pass == nil {
		return body, nil
	}
	// Re-authorize the protected read, but retain the original command receipt.
	actor, _ := auth.PrincipalFrom(ctx)
	current, err := h.svc.Get(ctx, actor, api.RequestID(ctx), snapshot.Reference)
	if err != nil {
		return nil, err
	}
	p := current.Pass
	if p == nil || p.Identifier != snapshot.Pass.Identifier {
		return nil, domain.NewConflict(domain.ReasonTradingPermitStateRefused, "/pass", "replayed pass no longer matches")
	}
	if *p == *snapshot.Pass {
		return body, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return nil, err
	}
	fields["pass"], err = json.Marshal(p)
	if err != nil {
		return nil, err
	}
	return json.Marshal(fields)
}

func (h handler) handleConversion(w http.ResponseWriter, r *http.Request) {
	actor, req, ok := decodeAction[ConversionRequest](w, r)
	if !ok {
		return
	}
	app, err := h.svc.ConvertPass(r.Context(), actor, api.RequestID(r.Context()), r.PathValue("id"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, app)
}

func (h handler) handlePassAction(action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, req, ok := decodeAction[ReasonRequest](w, r)
		if !ok {
			return
		}
		app, err := h.svc.passAction(r.Context(), actor, api.RequestID(r.Context()), r.PathValue("id"), action, req)
		if err != nil {
			writeError(w, r, err)
			return
		}
		writeJSON(w, app)
	}
}

func (h handler) handleSharedContacts(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	principal, ok := principalFrom(w, r)
	if !ok {
		return
	}
	items, err := h.svc.SharedContacts(r.Context(), principal, api.RequestID(r.Context()))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, items)
}

func (h handler) handleQueue(list func(context.Context, auth.Principal, string) ([]Application, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeMethodNotAllowed(w, r, http.MethodGet)
			return
		}
		principal, ok := principalFrom(w, r)
		if !ok {
			return
		}
		apps, err := list(r.Context(), principal, api.RequestID(r.Context()))
		if err != nil {
			writeError(w, r, err)
			return
		}
		counts := make(map[string]int)
		for _, app := range apps {
			counts[app.State]++
		}
		w.Header().Set("X-Submitted-Count", strconv.Itoa(counts[StateSubmitted]))
		w.Header().Set("X-Held-Count", strconv.Itoa(counts[StateHeld]))
		writeJSON(w, apps)
	}
}

func (h handler) handleClaim(action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		principal, req, ok := decodeAction[claimRequest](w, r)
		if !ok {
			return
		}
		app, err := h.svc.changeClaim(r.Context(), principal, api.RequestID(r.Context()), r.PathValue("id"), action, req)
		if err != nil {
			writeError(w, r, err)
			return
		}
		writeJSON(w, app)
	}
}

func (h handler) handleApplication(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	principal, ok := principalFrom(w, r)
	if !ok {
		return
	}
	app, err := h.svc.Get(r.Context(), principal, api.RequestID(r.Context()), r.PathValue("id"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, app)
}

func (h handler) handleChanges(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	principal, ok := principalFrom(w, r)
	if !ok {
		return
	}
	fromRevision, toRevision, err := parseChangeReviewQuery(r)
	if err != nil {
		writeError(w, r, err)
		return
	}
	review, err := h.svc.ChangeReview(r.Context(), principal, api.RequestID(r.Context()),
		r.PathValue("id"), fromRevision, toRevision)
	if err != nil {
		writeError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, review)
}

func parseChangeReviewQuery(r *http.Request) (int, int, error) {
	rawFrom := strings.TrimSpace(r.URL.Query().Get("from_revision"))
	rawTo := strings.TrimSpace(r.URL.Query().Get("to_revision"))
	if rawFrom == "" && rawTo == "" {
		return 0, 0, nil
	}
	from, err := parsePositiveQueryRevision(rawFrom)
	if err != nil {
		return 0, 0, validationError(issueList{{
			Pointer: "/from_revision", Reason: reasonInvalidValue, Detail: "from_revision must be a positive integer",
		}})
	}
	to, err := parsePositiveQueryRevision(rawTo)
	if err != nil {
		return 0, 0, validationError(issueList{{
			Pointer: "/to_revision", Reason: reasonInvalidValue, Detail: "to_revision must be a positive integer",
		}})
	}
	return from, to, nil
}

func parsePositiveQueryRevision(raw string) (int, error) {
	value, err := strconv.Atoi(raw)
	if err != nil || value < 1 {
		return 0, errors.New("invalid revision")
	}
	return value, nil
}

func (h handler) handleLight(w http.ResponseWriter, r *http.Request) {
	principal, req, ok := decodeAction[LightRequest](w, r)
	if !ok {
		return
	}
	app, err := h.svc.ApplyLight(r.Context(), principal, api.RequestID(r.Context()), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, app)
}

func (h handler) handleSubmit(w http.ResponseWriter, r *http.Request) {
	principal, req, ok := decodeAction[SubmitRequest](w, r)
	if !ok {
		return
	}
	app, err := h.svc.Submit(r.Context(), principal, api.RequestID(r.Context()), r.PathValue("id"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, app)
}

func (h handler) handleWithdraw(w http.ResponseWriter, r *http.Request) {
	principal, req, ok := decodeAction[ReasonRequest](w, r)
	if !ok {
		return
	}
	app, err := h.svc.Withdraw(r.Context(), principal, api.RequestID(r.Context()), r.PathValue("id"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, app)
}

func (h handler) handleDocumentaryReview(w http.ResponseWriter, r *http.Request) {
	principal, req, ok := decodeAction[DocumentaryRequest](w, r)
	if !ok {
		return
	}
	app, err := h.svc.ReviewDocumentary(r.Context(), principal, api.RequestID(r.Context()), r.PathValue("id"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, app)
}

func (h handler) handleCheckCycle(w http.ResponseWriter, r *http.Request) {
	principal, req, ok := decodeAction[NewCheckCycleRequest](w, r)
	if !ok {
		return
	}
	app, err := h.svc.StartCheckCycle(r.Context(), principal, api.RequestID(r.Context()), r.PathValue("id"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, app)
}

func (h handler) handleCheckResult(w http.ResponseWriter, r *http.Request) {
	principal, req, ok := decodeAction[CheckResultRequest](w, r)
	if !ok {
		return
	}
	receipt, err := h.svc.ReceiveCheckResult(r.Context(), principal, api.RequestID(r.Context()), r.PathValue("id"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, receipt)
}

func (h handler) handleEscalate(w http.ResponseWriter, r *http.Request) {
	principal, req, ok := decodeAction[ReasonRequest](w, r)
	if !ok {
		return
	}
	app, err := h.svc.Escalate(r.Context(), principal, api.RequestID(r.Context()), r.PathValue("id"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, app)
}

func (h handler) handleReturn(w http.ResponseWriter, r *http.Request) {
	principal, req, ok := decodeAction[ReasonRequest](w, r)
	if !ok {
		return
	}
	app, err := h.svc.Return(r.Context(), principal, api.RequestID(r.Context()), r.PathValue("id"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, app)
}

func (h handler) handleLegalReferral(w http.ResponseWriter, r *http.Request) {
	principal, req, ok := decodeAction[LegalReferralRequest](w, r)
	if !ok {
		return
	}
	app, err := h.svc.ReferForLegalAdvice(r.Context(), principal, api.RequestID(r.Context()), r.PathValue("id"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, app)
}

func (h handler) handleLegalQueue(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	principal, ok := principalFrom(w, r)
	if !ok {
		return
	}
	items, err := h.svc.LegalReferralQueue(r.Context(), principal, api.RequestID(r.Context()))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, items)
}

func (h handler) handleLegalWithdrawal(w http.ResponseWriter, r *http.Request) {
	principal, req, ok := decodeAction[ReasonRequest](w, r)
	if !ok {
		return
	}
	app, err := h.svc.WithdrawLegalReferral(r.Context(), principal, api.RequestID(r.Context()), r.PathValue("reference"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, app)
}

func (h handler) handleLegalOpinion(w http.ResponseWriter, r *http.Request) {
	principal, req, ok := decodeAction[LegalOpinionRequest](w, r)
	if !ok {
		return
	}
	referral, err := h.svc.RecordLegalOpinion(r.Context(), principal, api.RequestID(r.Context()), r.PathValue("reference"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, referral)
}

func (h handler) handleReject(w http.ResponseWriter, r *http.Request) {
	principal, req, ok := decodeAction[rejectRequest](w, r)
	if !ok {
		return
	}
	app, err := h.svc.reject(r.Context(), principal, api.RequestID(r.Context()), r.PathValue("id"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, app)
}

func (h handler) handleRevise(w http.ResponseWriter, r *http.Request) {
	principal, req, ok := decodeAction[ReviseRequest](w, r)
	if !ok {
		return
	}
	app, err := h.svc.Revise(r.Context(), principal, api.RequestID(r.Context()), r.PathValue("id"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, app)
}

func (h handler) handleApprovalPolicy(w http.ResponseWriter, r *http.Request) {
	actor, ok := principalFrom(w, r)
	if !ok {
		return
	}
	policy, err := h.svc.approvalPolicy(r.Context(), actor, api.RequestID(r.Context()), r.PathValue("id"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, policy)
}

func (h handler) handleApprove(w http.ResponseWriter, r *http.Request) {
	principal, req, ok := decodeAction[ApproveRequest](w, r)
	if !ok {
		return
	}
	app, err := h.svc.Approve(r.Context(), principal, api.RequestID(r.Context()), r.PathValue("id"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, app)
}

func (h handler) handleResolve(w http.ResponseWriter, r *http.Request) {
	principal, req, ok := decodeAction[ResolveRequest](w, r)
	if !ok {
		return
	}
	app, err := h.svc.ResolveCandidate(r.Context(), principal, api.RequestID(r.Context()),
		r.PathValue("id"), r.PathValue("candidate"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, app)
}

func (h handler) handleEvaluateApplication(w http.ResponseWriter, r *http.Request) {
	principal, req, ok := decodeAction[EvaluateSelectionsRequest](w, r)
	if !ok {
		return
	}
	evaluation, err := h.svc.EvaluateApplicationSelections(r.Context(), principal, api.RequestID(r.Context()), r.PathValue("id"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, evaluation)
}

func (h handler) handleSegmentation(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	principal, ok := principalFrom(w, r)
	if !ok {
		return
	}
	view, err := h.svc.CurrentSegmentation(r.Context(), principal, api.RequestID(r.Context()), r.PathValue("tin"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, view)
}

func (h handler) handleSegmentationRevision(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	principal, ok := principalFrom(w, r)
	if !ok {
		return
	}
	revision, err := parseSegmentationRevision(r.PathValue("revision"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	record, err := h.svc.SegmentationAtRevision(r.Context(), principal, api.RequestID(r.Context()), r.PathValue("tin"), revision)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, record)
}

func (h handler) handleTaxTypes(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		if membershipDate(r) != "" || r.URL.Query().Has(recordedAtQuery) {
			h.handleMembership(w, r)
			return
		}
		principal, ok := principalFrom(w, r)
		if !ok {
			return
		}
		registrations, err := h.svc.ListTypeRegistrations(r.Context(), principal, api.RequestID(r.Context()), r.PathValue("tin"))
		if err != nil {
			writeError(w, r, err)
			return
		}
		writeJSON(w, registrations)
	case http.MethodPost:
		principal, req, ok := decodeAction[RequestTaxTypesRequest](w, r)
		if !ok {
			return
		}
		batch, err := h.svc.RequestTaxTypes(r.Context(), principal, api.RequestID(r.Context()), r.PathValue("tin"), req)
		if err != nil {
			writeError(w, r, err)
			return
		}
		writeJSON(w, batch)
	default:
		writeMethodNotAllowed(w, r, allowGetPost)
	}
}

func (h handler) handleTypeApprove(w http.ResponseWriter, r *http.Request) {
	principal, req, ok := decodeOptionalAction[ApproveRequest](w, r)
	if !ok {
		return
	}
	reg, err := h.svc.ApproveTypeRegistration(r.Context(), principal, api.RequestID(r.Context()),
		r.PathValue("tin"), r.PathValue("reference"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, reg)
}

func (h handler) handleTypeReferral(w http.ResponseWriter, r *http.Request) {
	principal, req, ok := decodeAction[LegalReferralRequest](w, r)
	if !ok {
		return
	}
	reg, err := h.svc.ReferTypeForAdvice(r.Context(), principal, api.RequestID(r.Context()),
		r.PathValue("tin"), r.PathValue("reference"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, reg)
}

func (h handler) handleTypeReject(w http.ResponseWriter, r *http.Request) {
	principal, req, ok := decodeAction[ReasonRequest](w, r)
	if !ok {
		return
	}
	reg, err := h.svc.RejectTypeRegistration(r.Context(), principal, api.RequestID(r.Context()),
		r.PathValue("tin"), r.PathValue("reference"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, reg)
}

func (h handler) handleTypeWithdraw(w http.ResponseWriter, r *http.Request) {
	principal, req, ok := decodeAction[ReasonRequest](w, r)
	if !ok {
		return
	}
	reg, err := h.svc.WithdrawTypeRegistration(r.Context(), principal, api.RequestID(r.Context()),
		r.PathValue("tin"), r.PathValue("reference"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, reg)
}

func (h handler) handleTypeActivate(w http.ResponseWriter, r *http.Request) {
	principal, req, ok := decodeOptionalAction[ApproveRequest](w, r)
	if !ok {
		return
	}
	reg, err := h.svc.ActivateTypeRegistration(r.Context(), principal, api.RequestID(r.Context()),
		r.PathValue("tin"), r.PathValue("reference"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, reg)
}

func (h handler) handleTypeStatusPropose(w http.ResponseWriter, r *http.Request) {
	principal, req, ok := decodeAction[TypeStatusProposalRequest](w, r)
	if !ok {
		return
	}
	statusReq, err := h.svc.ProposeTypeStatus(r.Context(), principal, api.RequestID(r.Context()),
		r.PathValue("tin"), r.PathValue("reference"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, statusReq)
}

func (h handler) handleTypeStatusApprove(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, r, http.MethodPost)
		return
	}
	if rejectUnexpectedQuery(w, r) {
		return
	}
	principal, req, ok := decodeAction[TypeStatusDecisionRequest](w, r)
	if !ok {
		return
	}
	reg, err := h.svc.ApproveTypeStatus(r.Context(), principal, api.RequestID(r.Context()),
		r.PathValue("tin"), r.PathValue("reference"), r.PathValue("request"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, reg)
}

func rejectUnexpectedQuery(w http.ResponseWriter, r *http.Request) bool {
	if r.URL.RawQuery == "" {
		return false
	}
	api.WriteProblem(w, r, api.Problem{
		Type: api.TypeBlank, Title: http.StatusText(http.StatusBadRequest),
		Status: http.StatusBadRequest, Detail: "unexpected query parameter",
		Instance: api.RequestID(r.Context()),
	})
	return true
}

func (h handler) handleSuspensionCaseCheck(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	if rejectUnexpectedQuery(w, r) {
		return
	}
	principal, ok := principalFrom(w, r)
	if !ok {
		return
	}
	check, err := h.svc.GetSuspensionCaseCheck(r.Context(), principal, api.RequestID(r.Context()),
		r.PathValue("reference"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, check)
}

func (h handler) handleSuspensionGate(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if rejectUnexpectedQuery(w, r) {
			return
		}
		principal, req, ok := decodeAction[SuspensionGateDecisionRequest](w, r)
		if !ok {
			return
		}
		c, err := h.svc.RecordSuspensionGate(r.Context(), principal, api.RequestID(r.Context()),
			r.PathValue("reference"), kind, req)
		if err != nil {
			writeError(w, r, err)
			return
		}
		writeJSON(w, c)
	}
}

func (h handler) handleSuspensionApprove(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, r, http.MethodPost)
		return
	}
	if rejectUnexpectedQuery(w, r) {
		return
	}
	principal, req, ok := decodeOptionalAction[SuspensionCaseDecisionRequest](w, r)
	if !ok {
		return
	}
	c, err := h.svc.ApproveSuspensionCase(r.Context(), principal, api.RequestID(r.Context()),
		r.PathValue("reference"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, c)
}

// suspensionCaseCloser closes an open suspension case without suspending.
type suspensionCaseCloser func(*Service, context.Context, auth.Principal, string, string,
	SuspensionCaseDecisionRequest) (SuspensionCase, error)

func (h handler) handleSuspensionClose(closeCase suspensionCaseCloser) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if rejectUnexpectedQuery(w, r) {
			return
		}
		principal, req, ok := decodeAction[SuspensionCaseDecisionRequest](w, r)
		if !ok {
			return
		}
		c, err := closeCase(h.svc, r.Context(), principal, api.RequestID(r.Context()),
			r.PathValue("reference"), req)
		if err != nil {
			writeError(w, r, err)
			return
		}
		writeJSON(w, c)
	}
}

func (h handler) handleSuspensionReviewQueue(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	if rejectUnexpectedQuery(w, r) {
		return
	}
	principal, ok := principalFrom(w, r)
	if !ok {
		return
	}
	cases, err := h.svc.SuspensionReviewQueue(r.Context(), principal, api.RequestID(r.Context()))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, cases)
}

func (h handler) handleSuspensionExtension(w http.ResponseWriter, r *http.Request) {
	if rejectUnexpectedQuery(w, r) {
		return
	}
	principal, req, ok := decodeAction[SuspensionExtensionRequest](w, r)
	if !ok {
		return
	}
	c, err := h.svc.ExtendSuspensionCase(r.Context(), principal, api.RequestID(r.Context()),
		r.PathValue("reference"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, c)
}

func (h handler) handleSuspensionReferral(w http.ResponseWriter, r *http.Request) {
	if rejectUnexpectedQuery(w, r) {
		return
	}
	principal, req, ok := decodeAction[SuspensionReferralRequest](w, r)
	if !ok {
		return
	}
	c, err := h.svc.ReferSuspensionCase(r.Context(), principal, api.RequestID(r.Context()),
		r.PathValue("reference"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, c)
}

func (h handler) handleTypeStatusReject(w http.ResponseWriter, r *http.Request) {
	principal, req, ok := decodeAction[TypeStatusDecisionRequest](w, r)
	if !ok {
		return
	}
	reg, err := h.svc.RejectTypeStatus(r.Context(), principal, api.RequestID(r.Context()),
		r.PathValue("tin"), r.PathValue("reference"), r.PathValue("request"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, reg)
}

func (h handler) handleTypeStatusWithdraw(w http.ResponseWriter, r *http.Request) {
	principal, req, ok := decodeAction[TypeStatusDecisionRequest](w, r)
	if !ok {
		return
	}
	reg, err := h.svc.WithdrawTypeStatus(r.Context(), principal, api.RequestID(r.Context()),
		r.PathValue("tin"), r.PathValue("reference"), r.PathValue("request"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, reg)
}

func (h handler) handleRegistrationSnapshot(w http.ResponseWriter, r *http.Request) {
	preventResponseStorage(w)
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	actor, ok := principalFrom(w, r)
	if !ok {
		return
	}
	view, err := h.svc.RegistrationSnapshotV1(r.Context(), actor, api.RequestID(r.Context()), r.PathValue("registration_reference"), membershipDate(r), r.URL.Query().Get(recordedAtQuery))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, view)
}

func (h handler) handleTaxpayerHistory(w http.ResponseWriter, r *http.Request) {
	preventResponseStorage(w)
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	actor, ok := principalFrom(w, r)
	if !ok {
		return
	}
	view, err := h.svc.TaxpayerHistoryAsOf(r.Context(), actor, api.RequestID(r.Context()), r.PathValue("tin"), membershipDate(r), r.URL.Query().Get(recordedAtQuery))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, view)
}

func (h handler) handleTaxpayerStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	principal, ok := principalFrom(w, r)
	if !ok {
		return
	}
	day := membershipDate(r)
	view, err := h.svc.TaxpayerStatusAsOf(r.Context(), principal, api.RequestID(r.Context()),
		r.PathValue("tin"), day)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, view)
}

func (h handler) handleTaxpayerStatusRequests(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		principal, ok := principalFrom(w, r)
		if !ok {
			return
		}
		requests, err := h.svc.ListTaxpayerStatusRequests(r.Context(), principal, api.RequestID(r.Context()),
			r.PathValue("tin"))
		if err != nil {
			writeError(w, r, err)
			return
		}
		writeJSON(w, requests)
	case http.MethodPost:
		principal, req, ok := decodeAction[TaxpayerStatusProposalRequest](w, r)
		if !ok {
			return
		}
		statusReq, err := h.svc.ProposeTaxpayerStatus(r.Context(), principal, api.RequestID(r.Context()),
			r.PathValue("tin"), req)
		if err != nil {
			writeError(w, r, err)
			return
		}
		writeJSON(w, statusReq)
	default:
		writeMethodNotAllowed(w, r, allowGetPost)
	}
}

func (h handler) handleTaxpayerStatusApprove(w http.ResponseWriter, r *http.Request) {
	principal, req, ok := decodeAction[TaxpayerStatusDecisionRequest](w, r)
	if !ok {
		return
	}
	view, err := h.svc.ApproveTaxpayerStatus(r.Context(), principal, api.RequestID(r.Context()),
		r.PathValue("tin"), r.PathValue("request"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, view)
}

func (h handler) handleTaxpayerStatusReject(w http.ResponseWriter, r *http.Request) {
	principal, req, ok := decodeAction[TaxpayerStatusDecisionRequest](w, r)
	if !ok {
		return
	}
	view, err := h.svc.RejectTaxpayerStatus(r.Context(), principal, api.RequestID(r.Context()),
		r.PathValue("tin"), r.PathValue("request"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, view)
}

func (h handler) handleTaxpayerStatusWithdraw(w http.ResponseWriter, r *http.Request) {
	principal, req, ok := decodeAction[TaxpayerStatusDecisionRequest](w, r)
	if !ok {
		return
	}
	view, err := h.svc.WithdrawTaxpayerStatus(r.Context(), principal, api.RequestID(r.Context()),
		r.PathValue("tin"), r.PathValue("request"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, view)
}

func (h handler) handleDeregistrationVerification(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		principal, ok := principalFrom(w, r)
		if !ok {
			return
		}
		verification, err := h.svc.DeregistrationVerificationForCase(r.Context(), principal,
			api.RequestID(r.Context()), r.PathValue("tin"), r.PathValue("request"))
		if err != nil {
			writeError(w, r, err)
			return
		}
		writeJSON(w, verification)
	case http.MethodPost:
		principal, req, ok := decodeAction[DeregistrationVerificationRequest](w, r)
		if !ok {
			return
		}
		verification, err := h.svc.VerifyDeregistrationGrounds(r.Context(), principal,
			api.RequestID(r.Context()), r.PathValue("tin"), r.PathValue("request"), req)
		if err != nil {
			writeError(w, r, err)
			return
		}
		writeJSON(w, verification)
	default:
		writeMethodNotAllowed(w, r, allowGetPost)
	}
}

func (h handler) handleDocumentReplacements(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		principal, ok := principalFrom(w, r)
		if !ok {
			return
		}
		requests, err := h.svc.ListDocumentReplacements(r.Context(), principal, api.RequestID(r.Context()),
			r.PathValue("tin"))
		if err != nil {
			writeError(w, r, err)
			return
		}
		writeJSON(w, requests)
	case http.MethodPost:
		principal, req, ok := decodeAction[DocumentReplacementProposalRequest](w, r)
		if !ok {
			return
		}
		created, err := h.svc.RequestDocumentReplacement(r.Context(), principal, api.RequestID(r.Context()),
			r.PathValue("tin"), req)
		if err != nil {
			writeError(w, r, err)
			return
		}
		writeJSON(w, created)
	default:
		writeMethodNotAllowed(w, r, allowGetPost)
	}
}

func (h handler) handleDocumentReplacementApprove(w http.ResponseWriter, r *http.Request) {
	principal, req, ok := decodeAction[DocumentReplacementDecisionRequest](w, r)
	if !ok {
		return
	}
	decided, err := h.svc.ApproveDocumentReplacement(r.Context(), principal, api.RequestID(r.Context()),
		r.PathValue("tin"), r.PathValue("request"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, decided)
}

func (h handler) handleDocumentReplacementReject(w http.ResponseWriter, r *http.Request) {
	principal, req, ok := decodeAction[DocumentReplacementDecisionRequest](w, r)
	if !ok {
		return
	}
	decided, err := h.svc.RejectDocumentReplacement(r.Context(), principal, api.RequestID(r.Context()),
		r.PathValue("tin"), r.PathValue("request"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, decided)
}

func (h handler) handleEffectivePermissions(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	principal, ok := principalFrom(w, r)
	if !ok {
		return
	}
	day := membershipDate(r)
	view, err := h.svc.permissionsAt(r.Context(), principal, api.RequestID(r.Context()),
		r.PathValue("tin"), day, r.URL.Query().Get(recordedAtQuery))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, view)
}

func (h handler) handleMembership(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	principal, ok := principalFrom(w, r)
	if !ok {
		return
	}
	day := membershipDate(r)
	if day == "" {
		day = r.PathValue("date")
	}
	view, err := h.svc.membershipAt(r.Context(), principal, api.RequestID(r.Context()), r.PathValue("tin"), day, r.URL.Query().Get(recordedAtQuery))
	if err != nil {
		writeError(w, r, err)
		return
	}
	w.Header().Set("Registry-Date", view.Date)
	w.Header().Set("Registry-Cutoff", view.Cutoff.Format(time.RFC3339Nano))
	writeJSON(w, view.members)
}

func (h handler) handleRelationships(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	principal, ok := principalFrom(w, r)
	if !ok {
		return
	}
	day := membershipDate(r)
	relationships, err := h.svc.RelationshipsAsOf(r.Context(), principal, api.RequestID(r.Context()), r.PathValue("tin"), day)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, relationships)
}

func (h handler) handleDueWork(w http.ResponseWriter, r *http.Request) {
	principal, req, ok := decodeOptionalAction[DueWorkRequest](w, r)
	if !ok {
		return
	}
	if req.Date == "" && req.Day == "" && req.AsOf == "" && req.On == "" && req.EffectiveDate == "" {
		req.Date = membershipDate(r)
	}
	result, err := h.svc.RunDueWork(r.Context(), principal, api.RequestID(r.Context()), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, result)
}

func membershipDate(r *http.Request) string {
	query := r.URL.Query()
	for _, key := range []string{"date", "as_of", "asOf", "on", "day"} {
		if value := query.Get(key); value != "" {
			return value
		}
	}
	return ""
}

func decodeOptionalAction[T any](w http.ResponseWriter, r *http.Request) (auth.Principal, T, bool) {
	var req T
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, r, http.MethodPost)
		return auth.Principal{}, req, false
	}
	principal, ok := principalFrom(w, r)
	if !ok {
		return auth.Principal{}, req, false
	}
	if r.ContentLength == 0 {
		return principal, req, true
	}
	if err := api.DecodeJSON(r, &req); err != nil {
		writeError(w, r, err)
		return auth.Principal{}, req, false
	}
	return principal, req, true
}

func (h handler) handleEvaluateTaxChoices(w http.ResponseWriter, r *http.Request) {
	principal, req, ok := decodeAction[EvaluateSelectionsRequest](w, r)
	if !ok {
		return
	}
	evaluation, err := h.svc.EvaluateTaxChoices(r.Context(), principal, api.RequestID(r.Context()), r.PathValue("tin"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, evaluation)
}

func (h handler) handleLookup(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	principal, ok := principalFrom(w, r)
	if !ok {
		return
	}
	use := emergencyUse{reference: r.Header.Get("Emergency-Grant"), purpose: r.Header.Get("Emergency-Purpose")}
	preventResponseStorage(w)
	view, err := h.svc.lookupDossier(r.Context(), principal, api.RequestID(r.Context()), r.PathValue("tin"), use)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, view)
}

func (h handler) handleProfile(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	principal, ok := principalFrom(w, r)
	if !ok {
		return
	}
	view, err := h.svc.OwnProfile(r.Context(), principal, api.RequestID(r.Context()))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, view)
}

func decodeAction[T any](w http.ResponseWriter, r *http.Request) (auth.Principal, T, bool) {
	var req T
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, r, http.MethodPost)
		return auth.Principal{}, req, false
	}
	principal, ok := principalFrom(w, r)
	if !ok {
		return auth.Principal{}, req, false
	}
	if err := api.DecodeJSON(r, &req); err != nil {
		writeError(w, r, err)
		return auth.Principal{}, req, false
	}
	return principal, req, true
}

func principalFrom(w http.ResponseWriter, r *http.Request) (auth.Principal, bool) {
	principal, ok := auth.PrincipalFrom(r.Context())
	if !ok {
		api.WriteProblem(w, r, api.Problem{
			Type:     api.TypeBlank,
			Title:    http.StatusText(http.StatusUnauthorized),
			Status:   http.StatusUnauthorized,
			Detail:   "authentication required",
			Instance: api.RequestID(r.Context()),
		})
		return auth.Principal{}, false
	}
	return principal, true
}

func (h handler) handleNotFound(w http.ResponseWriter, r *http.Request) {
	api.WriteProblem(w, r, api.Problem{
		Type:     api.TypeBlank,
		Title:    http.StatusText(http.StatusNotFound),
		Status:   http.StatusNotFound,
		Detail:   "not found",
		Instance: api.RequestID(r.Context()),
	})
}

func writeMethodNotAllowed(w http.ResponseWriter, r *http.Request, allow string) {
	w.Header().Set("Allow", allow)
	api.WriteProblem(w, r, api.Problem{
		Type:     api.TypeBlank,
		Title:    http.StatusText(http.StatusMethodNotAllowed),
		Status:   http.StatusMethodNotAllowed,
		Detail:   "method not allowed",
		Instance: api.RequestID(r.Context()),
	})
}

func writeJSON(w http.ResponseWriter, body any) {
	w.Header().Set(headerContentType, mediaTypeJSON)
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(body)
}

func writeError(w http.ResponseWriter, r *http.Request, err error) {
	var validation *party.ValidationError
	if errors.As(err, &validation) {
		api.WriteProblem(w, r, api.Problem{
			Type:     api.TypeBlank,
			Title:    http.StatusText(http.StatusUnprocessableEntity),
			Status:   http.StatusUnprocessableEntity,
			Detail:   "validation failed",
			Instance: api.RequestID(r.Context()),
			Errors:   apiIssues(validation.Issues),
		})
		return
	}
	var prohibitedForm *ProhibitedLegalFormTransitionError
	if errors.As(err, &prohibitedForm) {
		api.WriteProblem(w, r, api.Problem{
			Type:     api.TypeBlank,
			Title:    http.StatusText(http.StatusUnprocessableEntity),
			Status:   http.StatusUnprocessableEntity,
			Detail:   safeDetail(http.StatusUnprocessableEntity),
			Instance: api.RequestID(r.Context()),
			Errors: []api.FieldError{{
				Pointer: pointerLegalForm,
				Reason:  reasonProhibitedLegalFormTransition,
				Detail:  prohibitedForm.Error(),
			}},
		})
		return
	}
	var invalidatedTypes *InvalidatesActiveTaxTypeError
	if errors.As(err, &invalidatedTypes) {
		api.WriteProblem(w, r, api.Problem{
			Type:     api.TypeBlank,
			Title:    http.StatusText(http.StatusUnprocessableEntity),
			Status:   http.StatusUnprocessableEntity,
			Detail:   safeDetail(http.StatusUnprocessableEntity),
			Instance: api.RequestID(r.Context()),
			Errors: []api.FieldError{{
				Pointer: pointerLegalForm,
				Reason:  reasonInvalidatesActiveTaxType,
				Detail:  invalidatedTypes.Error(),
			}},
		})
		return
	}
	var openRequest *openMaintenanceRequestError
	if errors.As(err, &openRequest) {
		api.WriteProblem(w, r, api.Problem{
			Type:     api.TypeBlank,
			Title:    http.StatusText(http.StatusConflict),
			Status:   http.StatusConflict,
			Detail:   safeDetail(http.StatusConflict),
			Instance: api.RequestID(r.Context()),
			Errors: []api.FieldError{{
				Pointer: pointerOpenMaintenanceRequest,
				Reason:  maintenanceRequestOpenReason,
				Detail:  "request " + openRequest.reference + " is already open",
			}},
		})
		return
	}
	if errors.Is(err, errSupervisorRequired) {
		api.WriteProblem(w, r, api.Problem{
			Type: api.TypeBlank, Title: http.StatusText(http.StatusForbidden),
			Status: http.StatusForbidden, Detail: "Approval requires both checker and supervisor roles.",
			Instance: api.RequestID(r.Context()),
			Errors:   []api.FieldError{{Pointer: "/roles", Reason: supervisorRequired, Detail: "Supervisor role required."}},
		})
		return
	}
	var walkInBank *WalkInBankAuthorityError
	if errors.As(err, &walkInBank) {
		api.WriteProblem(w, r, api.Problem{
			Type: api.TypeBlank, Title: http.StatusText(http.StatusForbidden),
			Status: http.StatusForbidden, Detail: safeDetail(http.StatusForbidden),
			Instance: api.RequestID(r.Context()),
			Errors: []api.FieldError{{
				Pointer: "/profile/bank_reference", Reason: reasonDigitalBankAuthority,
				Detail: walkInBank.Error(),
			}},
		})
		return
	}
	var confirmation *BankConfirmationRequiredError
	if errors.As(err, &confirmation) {
		api.WriteProblem(w, r, api.Problem{
			Type: api.TypeBlank, Title: http.StatusText(http.StatusConflict),
			Status: http.StatusConflict, Detail: safeDetail(http.StatusConflict),
			Instance: api.RequestID(r.Context()),
			Errors: []api.FieldError{{
				Pointer: bankConfirmationPtr, Reason: reasonBankConfirmationRequired,
				Detail: confirmation.Error(),
			}},
		})
		return
	}
	if fields, ok := clearanceBlockedFields(err); ok {
		api.WriteProblem(w, r, api.Problem{
			Type: api.TypeBlank, Title: http.StatusText(http.StatusConflict),
			Status: http.StatusConflict, Detail: safeDetail(http.StatusConflict),
			Instance: api.RequestID(r.Context()), Errors: fields,
		})
		return
	}
	var missingProof *MissingProofError
	if errors.As(err, &missingProof) {
		fields := make([]api.FieldError, 0, len(missingProof.MissingProofs))
		for _, code := range missingProof.MissingProofs {
			fields = append(fields, api.FieldError{
				Pointer: "/missing_proofs", Reason: "missing_proof",
				Detail: missingProof.Ground + ": " + code + ": " + proofDisplayName(code),
			})
		}
		api.WriteProblem(w, r, api.Problem{
			Type: api.TypeBlank, Title: http.StatusText(http.StatusConflict),
			Status: http.StatusConflict, Detail: safeDetail(http.StatusConflict),
			Instance: api.RequestID(r.Context()), Errors: fields,
		})
		return
	}
	var verificationOutcome *VerificationOutcomeError
	if errors.As(err, &verificationOutcome) {
		api.WriteProblem(w, r, api.Problem{
			Type: api.TypeBlank, Title: http.StatusText(http.StatusConflict),
			Status: http.StatusConflict, Detail: safeDetail(http.StatusConflict),
			Instance: api.RequestID(r.Context()),
			Errors: []api.FieldError{{
				Pointer: "/verification_state", Reason: verificationOutcome.Outcome,
				Detail: verificationOutcome.Error(),
			}},
		})
		return
	}
	var blocked *TransferBlockedError
	if errors.As(err, &blocked) {
		api.WriteProblem(w, r, api.Problem{
			Type: api.TypeBlank, Title: http.StatusText(http.StatusConflict),
			Status: http.StatusConflict, Detail: safeDetail(http.StatusConflict),
			Instance: api.RequestID(r.Context()), Errors: blocked.fieldErrors(),
		})
		return
	}
	var conflict *ReservationConflictError
	if errors.As(err, &conflict) {
		api.WriteProblem(w, r, api.Problem{
			Type: api.TypeBlank, Title: http.StatusText(http.StatusConflict),
			Status: http.StatusConflict, Detail: safeDetail(http.StatusConflict),
			Instance: api.RequestID(r.Context()),
			Errors: []api.FieldError{{
				Pointer: pointerActiveReservation, Reason: reasonReservationConflict,
				Detail: conflict.Error(),
			}},
		})
		return
	}
	if errors.Is(err, domain.ErrTINReuseForbidden) {
		api.WriteProblem(w, r, api.Problem{
			Status: http.StatusConflict, Detail: safeDetail(http.StatusConflict),
			Instance: api.RequestID(r.Context()),
			Errors: []api.FieldError{{
				Pointer: tinPointer, Reason: domain.ReasonTINReuseForbidden,
				Detail: domain.ErrTINReuseForbidden.Error(),
			}},
		})
		return
	}
	api.WriteErrorProblem(w, r, err)
}

func apiIssues(issues []party.FieldIssue) []api.FieldError {
	out := make([]api.FieldError, 0, len(issues))
	for _, issue := range issues {
		out = append(out, api.FieldError{
			Pointer: issue.Pointer,
			Reason:  issue.Reason,
			Detail:  issue.Detail,
		})
	}
	return out
}

func safeDetail(status int) string {
	if status == http.StatusForbidden {
		return refusalReasonForbidden
	}
	return api.SafeDetail(status)
}

func (h handler) handleCertificate(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		preventResponseStorage(w)
		if r.Method != http.MethodGet {
			writeMethodNotAllowed(w, r, http.MethodGet)
			return
		}
		principal, ok := principalFrom(w, r)
		if !ok {
			return
		}
		bundle := kind == "" && r.Header.Get("Accept") == mediaTypeJSON
		data, err := h.svc.ownDocument(r.Context(), principal, api.RequestID(r.Context()), documentRequest{kind: kind, closure: r.PathValue("request"), serial: r.PathValue("serial"), bundle: bundle})
		if err != nil {
			writeError(w, r, err)
			return
		}
		w.Header().Set("Vary", "Accept")
		if bundle {
			w.Header().Set(headerContentType, mediaTypeJSON)
			w.Header().Set("Content-Disposition", `attachment; filename="registration-bundle.json"`)
		} else {
			w.Header().Set(headerContentType, "application/pdf")
			filename := "registration-certificate"
			if kind != "" {
				filename = strings.ReplaceAll(kind, "_", "-")
			}
			w.Header().Set("Content-Disposition", `attachment; filename="`+filename+`.pdf"`)
		}
		_, _ = w.Write(data)
	}

}

func (h handler) handleClosureReview(action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, req, ok := decodeAction[ReasonRequest](w, r)
		if !ok {
			return
		}
		out, err := h.svc.reviewClosure(r.Context(), closureReviewCommand{actor: actor, requestID: api.RequestID(r.Context()),
			tin: r.PathValue("tin"), registration: r.PathValue("reference"), reference: r.PathValue("request"), action: action, request: req})
		if err != nil {
			writeError(w, r, err)
			return
		}
		writeJSON(w, out)
	}
}

func (h handler) handleCivilDeath(w http.ResponseWriter, r *http.Request) {
	actor, req, ok := decodeAction[struct {
		Notification string `json:"notification"`
	}](w, r)
	if !ok {
		return
	}
	if err := h.svc.processCivilDeath(r.Context(), actor, api.RequestID(r.Context()), req.Notification); err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, map[string]bool{"processed": true})
}

func (h handler) handleReveal(w http.ResponseWriter, r *http.Request) {
	actor, req, ok := decodeAction[revealRequest](w, r)
	if !ok {
		return
	}
	// Never allow an idempotency replay to store or disclose a protected value.
	if r.Header.Get(idempotency.HeaderKey) != "" {
		writeError(w, r, domain.NewConflict(domain.ReasonProtectedReadReplay, "/idempotency_key", "idempotency keys are not allowed for protected reads"))
		return
	}
	value, err := h.svc.revealField(r.Context(), actor, api.RequestID(r.Context()), r.PathValue("tin"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	preventResponseStorage(w)
	writeJSON(w, map[string]any{"value": value})
}

func (h handler) handleEmergencyGrant(w http.ResponseWriter, r *http.Request) {
	actor, req, ok := decodeAction[emergencyRequestBody](w, r)
	if !ok {
		return
	}
	grant, err := h.svc.issueEmergencyGrant(r.Context(), actor, api.RequestID(r.Context()), r.PathValue("tin"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, grant)
}

func preventResponseStorage(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
}

func (h handler) handleReprintReceipt(w http.ResponseWriter, r *http.Request) {
	actor, req, ok := decodeAction[struct {
		Revision *int `json:"revision"`
	}](w, r)
	if !ok {
		return
	}
	receipt, err := h.svc.ReprintReceipt(r.Context(), actor, api.RequestID(r.Context()), r.PathValue("id"), req.Revision)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, receipt)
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
