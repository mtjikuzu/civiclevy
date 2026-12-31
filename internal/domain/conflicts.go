package domain

// ReasonReducedAmountInvalid is a field validation reason (HTTP 422).
const ReasonReducedAmountInvalid Code = "reduced_amount_invalid"

// ReasonCodeInvalid is a field validation reason (HTTP 422) for a wrong
// verification code supplied at /code.
const ReasonCodeInvalid Code = "code_invalid"

// ReasonClaimNotQueued is a field validation reason (HTTP 422).
const ReasonClaimNotQueued Code = "claim_not_queued"

// ReasonCountRequired is a field validation reason (HTTP 422) for a missing count.
const ReasonCountRequired Code = "count_required"

// ReasonChequeNumberInvalid is a field validation reason (HTTP 422).
const ReasonChequeNumberInvalid Code = "cheque_number_invalid"

// ReasonBatchTooLarge is a field validation reason (HTTP 422) for a batch over
// the pack's file limits.
const ReasonBatchTooLarge Code = "batch_too_large"

// ReasonDishonourReasonUnknown is a field validation reason (HTTP 422).
const ReasonDishonourReasonUnknown Code = "dishonour_reason_unknown"

// ReasonStatusFileMalformed is a field validation reason (HTTP 422) for a
// payout status file that cannot be read.
const ReasonStatusFileMalformed Code = "status_file_malformed"

// ReasonEndToEndUnknown is a field validation reason (HTTP 422) for a status
// file naming an instruction the batch does not hold.
const ReasonEndToEndUnknown Code = "end_to_end_unknown"

// ReasonOutcomeUnknown is a field validation reason (HTTP 422) for a payout
// instruction outcome the service does not recognise.
const ReasonOutcomeUnknown Code = "outcome_unknown"

// Stable machine reasons for 409 conflicts returned on the registry and party
// HTTP surfaces. Each value names the rule that refused the request so a
// client can react without parsing free text.
const (
	ReasonConflict                 Code = "conflict"
	ReasonStaleRevision            Code = "stale_revision"
	ReasonRevisionConflict         Code = "revision_conflict"
	ReasonProfileSuperseded        Code = "profile_superseded"
	ReasonInvalidState             Code = "invalid_state"
	ReasonNotAllowed               Code = "not_allowed"
	ReasonAlreadyResolved          Code = "already_resolved"
	ReasonTaxpayerNotActive        Code = "taxpayer_not_active"
	ReasonTaxpayerNotFull          Code = "taxpayer_not_full"
	ReasonApplicationNotActive     Code = "application_not_active"
	ReasonApplicationHeld          Code = "application_held"
	ReasonApplicationAlreadyOpen   Code = "application_already_open"
	ReasonApplicationStateRefused  Code = "application_state_refused"
	ReasonDraftKindMismatch        Code = "draft_kind_mismatch"
	ReasonDraftStateNotEditable    Code = "draft_state_not_editable"
	ReasonPackEditionNotEffective  Code = "pack_edition_not_effective"
	ReasonPackEditionOutsideWindow Code = "pack_edition_outside_validity"
	ReasonIdempotencyKeyConflict   Code = "idempotency_key_conflict"
	ReasonIdempotencyInProgress    Code = "idempotency_in_progress"

	// Registration lifecycle, review and claims.
	ReasonReviewAlreadyClaimed       Code = "review_already_claimed"
	ReasonReviewNotClaimed           Code = "review_not_claimed"
	ReasonReviewClaimMismatch        Code = "review_claim_mismatch"
	ReasonStepUpRequired             Code = "step_up_required"
	ReasonOneTimeCodeInvalid         Code = "one_time_code_invalid"
	ReasonTierRouteMissing           Code = "tier_route_missing"
	ReasonTierRouteMismatch          Code = "tier_route_mismatch"
	ReasonTierAlreadyCleared         Code = "tier_already_cleared"
	ReasonIndependentReviewRequired  Code = "independent_review_required"
	ReasonSupportingEvidenceRequired Code = "supporting_evidence_required"
	ReasonBankVerificationRequired   Code = "bank_verification_required"
	ReasonAutomatedMatchNotAllowed   Code = "automated_match_not_allowed"
	ReasonInvoiceAlreadyClaimed      Code = "invoice_already_claimed"
	ReasonClaimAlreadyOpen           Code = "claim_already_open"
	ReasonInformationOutstanding     Code = "information_outstanding"
	ReasonRefundHoldActive           Code = "refund_hold_active"
	ReasonCreditNotPosted            Code = "credit_not_posted"
	ReasonPayoutAccountUnverified    Code = "payout_account_unverified"
	ReasonPayoutAccountCoolingOff    Code = "payout_account_cooling_off"
	ReasonThirdPartyNotAllowed       Code = "third_party_not_allowed"
	ReasonBreakerActive              Code = "breaker_active"
	ReasonInterestPending            Code = "interest_pending"

	// Duplicate and reservation conflicts.
	ReasonDuplicateIdentity             Code = "duplicate_identity"
	ReasonDuplicateHold                 Code = "duplicate_hold"
	ReasonResolutionNotAllowed          Code = "resolution_not_allowed"
	ReasonReservationConflict           Code = "reservation_conflict"
	ReasonOpenMaintenanceRequest        Code = "maintenance_request_open"
	ReasonBankConfirmationRequired      Code = "bank_confirmation_required"
	ReasonBankAccountInUse              Code = "bank_account_in_use"
	ReasonAccountSequenceExhausted      Code = "account_reference_sequence_exhausted"
	ReasonAccountSuspended              Code = "account_suspended"
	ReasonVerificationAttemptsExhausted Code = "verification_attempts_exhausted"
	ReasonVerificationExpired           Code = "verification_expired"

	// Closure, deregistration and status.
	ReasonClosureAlreadyPending         Code = "closure_already_pending"
	ReasonConfirmationRequired          Code = "confirmation_required"
	ReasonClosurePaused                 Code = "closure_paused"
	ReasonClosureReviewState            Code = "closure_review_state_refused"
	ReasonClosureAlreadyDecided         Code = "closure_already_decided"
	ReasonTaxpayerStatusRefused         Code = "taxpayer_status_refused"
	ReasonDeregistrationProofMissing    Code = "missing_proof"
	ReasonDeregistrationRefundRejected  Code = "deregistration_refund_rejected"
	ReasonGroundVerificationNotTerminal Code = "ground_verification_not_terminal"
	ReasonOutstandingLocalRequest       Code = "outstanding_local_request"

	// Tax types.
	ReasonTypeAlreadyReserved      Code = "tax_type_already_reserved"
	ReasonTypeStatusPending        Code = "type_status_already_pending"
	ReasonTypeActivationBlocked    Code = "type_activation_blocked"
	ReasonTypeNotDueForActivation  Code = "type_not_due_for_activation"
	ReasonTypeStartPreventsClosure Code = "type_start_prevents_closure"
	ReasonTypeOutsidePackValidity  Code = "type_outside_pack_validity"
	ReasonTypeStateRefused         Code = "type_state_refused"
	ReasonTypeStatusRefused        Code = "type_status_refused"
	ReasonTypeStatusPaused         Code = "type_status_paused"

	// Suspension cases and clearance.
	ReasonSuspensionClearanceRequired Code = "suspension_clearance_required"
	ReasonSuspensionLocked            Code = "suspension_locked"
	ReasonSuspensionChecksStale       Code = "suspension_checks_stale"
	ReasonSuspensionCaseClosed        Code = "suspension_case_closed"
	ReasonSuspensionStateRefused      Code = "suspension_state_refused"
	ReasonClearanceBlocked            Code = "clearance_blocked"
	ReasonCheckNotExhausted           Code = "check_not_exhausted"
	ReasonCheckStale                  Code = "check_stale"
	ReasonCheckResultConflict         Code = "check_result_conflict"

	// Ownership, agents, roles and mandates.
	ReasonOwnershipStateRefused     Code = "ownership_state_refused"
	ReasonRoleAlreadyRegistered     Code = "representative_role_already_registered"
	ReasonRoleChangePending         Code = "role_change_already_pending"
	ReasonRoleChangeRefused         Code = "role_change_refused"
	ReasonMandateCapReached         Code = "mandate_cap_reached"
	ReasonMandateStateRefused       Code = "mandate_state_refused"
	ReasonMandateExpired            Code = "mandate_expired"
	ReasonMandateAlreadyExists      Code = "mandate_already_exists"
	ReasonMandateKindNotConfigured  Code = "mandate_kind_not_configured"
	ReasonClientKindCap             Code = "client_kind_cap"
	ReasonRoleNotVerified           Code = "role_not_verified"
	ReasonKindNotConfigured         Code = "kind_not_configured"
	ReasonWalkInAuthorityMissing    Code = "walk_in_authority_missing"
	ReasonWalkInAuthorityIncomplete Code = "walk_in_authority_incomplete"

	// Transfers and relocation.
	ReasonTransferStateRefused            Code = "transfer_state_refused"
	ReasonTransferOpenCase                Code = "open_case"
	ReasonTransferUnpostedReturn          Code = "unposted_return"
	ReasonTransferOverduePeriod           Code = "overdue_unfiled_period"
	ReasonVerificationPending             Code = "pending"
	ReasonVerificationRejected            Code = "rejected"
	ReasonVerificationBlockedMissingProof Code = "blocked_missing_proof"
	ReasonTransferSegmentUnchanged        Code = "transfer_segment_unchanged"
	ReasonRelocationAddressMissing        Code = "relocation_address_missing"

	// Replacement documents, taxes, customs and programmes.
	ReasonReplacementDuplicateReview     Code = "replacement_duplicate_review"
	ReasonReplacementAlreadyPending      Code = "replacement_already_pending"
	ReasonReplacementDocumentMissing     Code = "replacement_document_missing"
	ReasonReplacementVerificationFailed  Code = "replacement_verification_failed"
	ReasonReplacementDocumentChanged     Code = "replacement_document_changed"
	ReasonReplacementCandidateChanged    Code = "replacement_candidate_changed"
	ReasonReplacementStateRefused        Code = "replacement_state_refused"
	ReasonFrequencyConflict              Code = "frequency_conflict"
	ReasonChangeSetConflict              Code = "change_set_conflict"
	ReasonProgrammeConflict              Code = "programme_conflict"
	ReasonProgrammeStateRefused          Code = "programme_state_refused"
	ReasonEvidenceCatalogueConflict      Code = "evidence_catalogue_conflict"
	ReasonCustomsCodeConflict            Code = "customs_code_conflict"
	ReasonCustomsCodeTaken               Code = "customs_code_already_linked"
	ReasonTaxpayerCodeLinked             Code = "taxpayer_already_has_customs_code"
	ReasonCustomsPartyStateRefused       Code = "customs_party_state_refused"
	ReasonAccreditationConflict          Code = "accreditation_status_conflict"
	ReasonAccreditationProgrammeConflict Code = "accreditation_programme_conflict"
	ReasonLegalReferralConflict          Code = "legal_referral_conflict"
	ReasonLegalAdviceRequired            Code = "legal_advice_required"
	ReasonSecondaryIdentifierConflict    Code = "secondary_identifier_conflict"
	ReasonRefundStateRefused             Code = "refund_state_refused"
	ReasonLaneNotLower                   Code = "lane_not_lower"
	ReasonArrearsBelowPlanFloor          Code = "arrears_below_plan_floor"
	ReasonArrearsAbovePlanCeiling        Code = "arrears_above_plan_ceiling"
	ReasonReturnsOutstanding             Code = "returns_outstanding"
	ReasonPlanAlreadyActive              Code = "plan_already_active"
	ReasonPlanNotActive                  Code = "plan_not_active"
	ReasonDownPaymentNotCleared          Code = "down_payment_not_cleared"
	ReasonPriorDefault                   Code = "prior_default"
	ReasonTradingPermitStateRefused      Code = "pass_state_refused"
	ReasonCompulsoryStateRefused         Code = "compulsory_registration_state_refused"
	ReasonSuccessionStateRefused         Code = "succession_state_refused"
	ReasonSuccessionAlreadyApplied       Code = "succession_already_applied"
	ReasonNoticeStateRefused             Code = "notice_delivery_state_refused"
	ReasonIssuedDocumentDuplicate        Code = "credential_already_exists"
	ReasonIssuedDocumentTransition       Code = "credential_state_transition_invalid"
	ReasonTINRangeExhausted              Code = "tin_range_exhausted"
	ReasonProtectedReadReplay            Code = "protected_read_replay_forbidden"
	ReasonEvidenceConflict               Code = "evidence_conflict"
	ReasonFieldPacketConflict            Code = "field_packet_conflict"

	// Filing.
	ReasonBatchNotComplete                 Code = "batch_not_complete"
	ReasonChannelNotAllowed                Code = "channel_not_allowed"
	ReasonDraftMissing                     Code = "draft_missing"
	ReasonDraftNotValid                    Code = "draft_not_valid"
	ReasonElectronicFilingRequired         Code = "electronic_filing_required"
	ReasonAlreadyIssued                    Code = "already_issued"
	ReasonObligationCancelled              Code = "obligation_cancelled"
	ReasonObligationFiled                  Code = "obligation_filed"
	ReasonObligationNotOpen                Code = "obligation_not_open"
	ReasonObligationWaived                 Code = "obligation_waived"
	ReasonRegistrationNotEligible          Code = "registration_not_eligible"
	ReasonRegistrationViewNotReady         Code = "registration_view_not_ready"
	ReasonReturnAlreadyExists              Code = "return_already_exists"
	ReasonRuleMissing                      Code = "rule_missing"
	ReasonExtensionAlreadyOpen             Code = "extension_already_open"
	ReasonLiabilitySettled                 Code = "liability_settled"
	ReasonLiabilityNotOpen                 Code = "liability_not_open"
	ReasonPlanNotPayable                   Code = "plan_not_payable"
	ReasonExtensionLimitReached            Code = "extension_limit_reached"
	ReasonHandoffNotRefused                Code = "handoff_not_refused"
	ReasonExtensionAlreadyPending          Code = "extension_already_pending"
	ReasonObligationAlreadyFiled           Code = "obligation_already_filed"
	ReasonRequestAlreadyOpen               Code = "request_already_open"
	ReasonRequestChanged                   Code = "request_changed"
	ReasonAuthorityInitiatedNotCancellable Code = "authority_initiated_not_cancellable"
	ReasonVersionInFlight                  Code = "version_in_flight"
	ReasonTargetNotSameTaxpayer            Code = "target_not_same_taxpayer"
	ReasonTargetObligationMissing          Code = "target_obligation_missing"
	ReasonVersionNotWithdrawable           Code = "version_not_withdrawable"
	ReasonReturnAlreadyFiled               Code = "return_already_filed"
	ReasonNothingChanged                   Code = "nothing_changed"
	ReasonDeemedNotEligible                Code = "deemed_not_eligible"
	ReasonActualReturnExists               Code = "actual_return_exists"
	ReasonCountMismatch                    Code = "count_mismatch"
	ReasonCaptureStarted                   Code = "capture_started"
	ReasonCaptureAlreadyComplete           Code = "capture_already_complete"
	ReasonCaptureNotAllocated              Code = "capture_not_allocated"
	ReasonCapturePassTaken                 Code = "capture_pass_taken"
	ReasonDiscardRequiresOtherVersion      Code = "discard_requires_other_version"
	ReasonReplayUnavailable                Code = "replay_unavailable"
	ReasonReportNotReady                   Code = "report_not_ready"
	ReasonUploadInProgress                 Code = "upload_in_progress"

	ReasonPeriodsNotClosed          Code = "periods_not_closed"
	ReasonYearNotEnded              Code = "year_not_ended"
	ReasonYearCloseNotOpen          Code = "year_close_not_open"
	ReasonPeriodNotEnded            Code = "period_not_ended"
	ReasonPreviousPeriodOpen        Code = "previous_period_open"
	ReasonDifferenceOpen            Code = "difference_open"
	ReasonBankReconciliationMissing Code = "bank_reconciliation_missing"
	ReasonSuspenseUnreviewed        Code = "suspense_unreviewed"
	ReasonTrialBalanceUnbalanced    Code = "trial_balance_unbalanced"

	ReasonJobRunning             Code = "job_running"
	ReasonTotalsNotCurrent       Code = "totals_not_current"
	ReasonAlreadyVoted           Code = "already_voted"
	ReasonBudgetNotApproved      Code = "budget_not_approved"
	ReasonBudgetVersionStale     Code = "budget_version_stale"
	ReasonCreditReserved         Code = "credit_reserved"
	ReasonJournalLockActive      Code = "journal_lock_active"
	ReasonStatementAlreadyLoaded Code = "statement_already_loaded"
	ReasonSuspenseNotUnallocated Code = "suspense_not_unallocated"
	ReasonLiabilityUnderHold     Code = "liability_under_hold"
	ReasonEntryAlreadyReversed   Code = "entry_already_reversed"

	ReasonWriteOffExtinguished      Code = "write_off_extinguished"
	ReasonWriteOffAlreadyReinstated Code = "write_off_already_reinstated"
	ReasonModeSunset                Code = "mode_sunset"
	ReasonPaymentReferenceConflict  Code = "payment_reference_conflict"
	ReasonPaymentAlreadyCleared     Code = "payment_already_cleared"
	ReasonReceiptNotReady           Code = "receipt_not_ready"
	ReasonPaymentNotCleared         Code = "payment_not_cleared"
	ReasonTillAlreadyOpen           Code = "till_already_open"
	ReasonCashierHasOpenTill        Code = "cashier_has_open_till"
	ReasonTillNotOpen               Code = "till_not_open"
	ReasonChequeBlocked             Code = "cheque_blocked"
	ReasonTillNotReconciled         Code = "till_not_reconciled"
	ReasonDepositReceiptMissing     Code = "deposit_receipt_missing"
	ReasonDepartureOutsideWindow    Code = "departure_outside_window"
	ReasonInspectionPending         Code = "inspection_pending"
	ReasonResidencyRuleFailed       Code = "residency_rule_failed"
	ReasonOperatorLicenceExpired    Code = "operator_licence_expired"
	ReasonOperatorBondExpired       Code = "operator_bond_expired"
	ReasonBatchAlreadyLoaded        Code = "batch_already_loaded"
	ReasonBatchAlreadyReleased      Code = "batch_already_released"
	ReasonDigestMismatch            Code = "digest_mismatch"
	ReasonExitNotValidated          Code = "exit_not_validated"
	ReasonCashCapExceeded           Code = "cash_cap_exceeded"
	ReasonClaimAlreadyPaid          Code = "claim_already_paid"
	ReasonStatusFileAlreadyLoaded   Code = "status_file_already_loaded"
	ReasonPayoutAlreadySettled      Code = "payout_already_settled"
	ReasonWorkInFlight              Code = "work_in_flight"
	ReasonFamilyAlreadyReal         Code = "family_already_real"
	ReasonFamilyNotSwitched         Code = "family_not_switched"
	ReasonBackfillIncomplete        Code = "backfill_incomplete"

	ReasonStatementSequenceIncomplete Code = "statement_sequence_incomplete"
	ReasonUnexplainedDifference       Code = "unexplained_difference"
	ReasonReconciliationLocked        Code = "reconciliation_locked"

	// Forbidden reasons carried by 403 problem issues.
	ReasonMakerIsApprover         Code = "maker_is_approver"
	ReasonApproverIsFunder        Code = "approver_is_funder"
	ReasonRoleNotInBand           Code = "role_not_in_band"
	ReasonApprovalLevelMissing    Code = "approval_level_missing"
	ReasonMandateActionMissing    Code = "mandate_action_missing"
	ReasonMandateScopeMissing     Code = "mandate_scope_missing"
	ReasonOfficeScope             Code = "office_scope"
	ReasonRoleMissing             Code = "role_missing"
	ReasonOwnerOnly               Code = "owner_only"
	ReasonSimulatedSenderDisabled Code = "simulated_sender_disabled"
	ReasonFamilySwitched          Code = "family_switched"
	ReasonSeparationOfDuties      Code = "separation_of_duties"
	ReasonSignatureInvalid        Code = "signature_invalid"
	ReasonCallbackReplayed        Code = "callback_replayed"
	ReasonSupervisorIsCashier     Code = "supervisor_is_cashier"
	ReasonOperatorCannotValidate  Code = "operator_cannot_validate"
	ReasonNotClaimOperator        Code = "not_claim_operator"
	ReasonPreparerIsApprover      Code = "preparer_is_approver"
	ReasonPreparerIsReleaser      Code = "preparer_is_releaser"
	ReasonApproverIsReleaser      Code = "approver_is_releaser"

	// Payment reference lookup and bank initiation.
	ReasonChannelNotInEffect      Code = "channel_not_in_effect"
	ReasonPaymentReferenceExpired Code = "payment_reference_expired"
	ReasonOrderClosed             Code = "order_closed"
)

// ConflictInfo is the structured rule attached to a conflict error and
// rendered as one problem issue: a JSON Pointer, a stable machine reason and
// a safe human detail.
type ConflictInfo struct {
	Pointer string
	Reason  Code
	Detail  string
}

// ConflictError is implemented by errors that name their conflict rule.
type ConflictError interface {
	error
	Conflict() ConflictInfo
}

// AllConflictReasons lists every stable conflict reason code documented in the
// OpenAPI contract.
func AllConflictReasons() []Code {
	return []Code{
		ReasonConflict, ReasonStaleRevision, ReasonRevisionConflict, ReasonProfileSuperseded, ReasonInvalidState,
		ReasonNotAllowed, ReasonAlreadyResolved, ReasonTaxpayerNotActive, ReasonTaxpayerNotFull,
		ReasonApplicationNotActive, ReasonApplicationHeld, ReasonApplicationAlreadyOpen, ReasonApplicationStateRefused,
		ReasonDraftKindMismatch, ReasonDraftStateNotEditable, ReasonPackEditionNotEffective, ReasonPackEditionOutsideWindow,
		ReasonIdempotencyKeyConflict, ReasonIdempotencyInProgress, ReasonTINReuseForbidden, ReasonReviewAlreadyClaimed,
		ReasonReviewNotClaimed, ReasonReviewClaimMismatch, ReasonStepUpRequired, ReasonOneTimeCodeInvalid,
		ReasonTierRouteMissing, ReasonTierRouteMismatch, ReasonTierAlreadyCleared, ReasonIndependentReviewRequired,
		ReasonSupportingEvidenceRequired, ReasonBankVerificationRequired, ReasonAutomatedMatchNotAllowed, ReasonThirdPartyNotAllowed, ReasonInvoiceAlreadyClaimed, ReasonDuplicateIdentity,
		ReasonClaimAlreadyOpen, ReasonInformationOutstanding, ReasonRefundHoldActive, ReasonCreditNotPosted,
		ReasonPayoutAccountUnverified, ReasonPayoutAccountCoolingOff, ReasonBreakerActive, ReasonInterestPending,
		ReasonResolutionNotAllowed, ReasonReservationConflict, ReasonOpenMaintenanceRequest, ReasonBankConfirmationRequired,
		ReasonAccountSequenceExhausted, ReasonClosureAlreadyPending, ReasonConfirmationRequired, ReasonClosurePaused,
		ReasonClosureReviewState, ReasonClosureAlreadyDecided, ReasonTaxpayerStatusRefused, ReasonDeregistrationProofMissing,
		ReasonDeregistrationRefundRejected, ReasonGroundVerificationNotTerminal, ReasonOutstandingLocalRequest, ReasonTypeAlreadyReserved, ReasonLaneNotLower,
		ReasonTypeStatusPending, ReasonTypeActivationBlocked, ReasonTypeNotDueForActivation, ReasonTypeStartPreventsClosure,
		ReasonTypeOutsidePackValidity, ReasonTypeStateRefused, ReasonTypeStatusRefused, ReasonTypeStatusPaused,
		ReasonSuspensionClearanceRequired, ReasonSuspensionLocked, ReasonSuspensionChecksStale, ReasonSuspensionCaseClosed,
		ReasonSuspensionStateRefused, ReasonClearanceBlocked, ReasonCheckNotExhausted,
		ReasonCheckStale, ReasonCheckResultConflict, ReasonOwnershipStateRefused, ReasonRoleAlreadyRegistered,
		ReasonRoleChangePending, ReasonRoleChangeRefused, ReasonMandateCapReached, ReasonMandateStateRefused,
		ReasonMandateExpired, ReasonMandateAlreadyExists, ReasonMandateKindNotConfigured, ReasonClientKindCap,
		ReasonRoleNotVerified, ReasonKindNotConfigured, ReasonWalkInAuthorityMissing, ReasonWalkInAuthorityIncomplete,
		ReasonTransferStateRefused, ReasonTransferOpenCase, ReasonTransferUnpostedReturn, ReasonTransferOverduePeriod,
		ReasonVerificationPending, ReasonVerificationRejected, ReasonVerificationBlockedMissingProof, ReasonTransferSegmentUnchanged,
		ReasonRelocationAddressMissing, ReasonReplacementDuplicateReview, ReasonReplacementAlreadyPending, ReasonReplacementDocumentMissing,
		ReasonReplacementVerificationFailed, ReasonReplacementDocumentChanged, ReasonReplacementCandidateChanged, ReasonReplacementStateRefused,
		ReasonFrequencyConflict, ReasonChangeSetConflict, ReasonProgrammeConflict, ReasonProgrammeStateRefused,
		ReasonEvidenceCatalogueConflict, ReasonCustomsCodeConflict, ReasonCustomsCodeTaken, ReasonTaxpayerCodeLinked,
		ReasonCustomsPartyStateRefused, ReasonAccreditationConflict, ReasonAccreditationProgrammeConflict, ReasonLegalReferralConflict,
		ReasonLegalAdviceRequired, ReasonSecondaryIdentifierConflict, ReasonRefundStateRefused, ReasonTradingPermitStateRefused,
		ReasonArrearsBelowPlanFloor, ReasonArrearsAbovePlanCeiling, ReasonReturnsOutstanding,
		ReasonPlanAlreadyActive, ReasonPlanNotActive, ReasonDownPaymentNotCleared, ReasonPriorDefault,
		ReasonCompulsoryStateRefused, ReasonSuccessionStateRefused, ReasonSuccessionAlreadyApplied, ReasonNoticeStateRefused,
		ReasonIssuedDocumentDuplicate, ReasonIssuedDocumentTransition, ReasonTINRangeExhausted, ReasonProtectedReadReplay,
		ReasonEvidenceConflict, ReasonFieldPacketConflict, ReasonBankAccountInUse, ReasonDuplicateHold,
		ReasonVerificationAttemptsExhausted, ReasonVerificationExpired, ReasonAccountSuspended,
		ReasonRegistrationNotEligible, ReasonRegistrationViewNotReady, ReasonRuleMissing,
		ReasonExtensionAlreadyOpen, ReasonLiabilitySettled, ReasonLiabilityNotOpen, ReasonPlanNotPayable,
		ReasonExtensionLimitReached, ReasonExtensionAlreadyPending, ReasonObligationAlreadyFiled,
		ReasonRequestAlreadyOpen, ReasonRequestChanged, ReasonChannelNotAllowed,
		ReasonBatchNotComplete,
		ReasonDraftMissing, ReasonDraftNotValid, ReasonElectronicFilingRequired,
		ReasonAlreadyIssued, ReasonObligationCancelled, ReasonObligationFiled, ReasonObligationNotOpen,
		ReasonObligationWaived, ReasonReturnAlreadyExists,
		ReasonAuthorityInitiatedNotCancellable, ReasonVersionInFlight, ReasonVersionNotWithdrawable,
		ReasonReturnAlreadyFiled, ReasonTargetNotSameTaxpayer, ReasonTargetObligationMissing,
		ReasonNothingChanged,
		ReasonDeemedNotEligible, ReasonActualReturnExists, ReasonCountMismatch,
		ReasonCaptureStarted, ReasonCaptureAlreadyComplete, ReasonCaptureNotAllocated,
		ReasonCapturePassTaken, ReasonDiscardRequiresOtherVersion, ReasonReportNotReady,
		ReasonReplayUnavailable,
		ReasonPeriodsNotClosed, ReasonYearNotEnded, ReasonYearCloseNotOpen,
		ReasonPeriodNotEnded, ReasonPreviousPeriodOpen, ReasonDifferenceOpen,
		ReasonBankReconciliationMissing, ReasonSuspenseUnreviewed, ReasonTrialBalanceUnbalanced,
		ReasonBudgetNotApproved,
		ReasonUploadInProgress, ReasonHandoffNotRefused, ReasonJobRunning, ReasonTotalsNotCurrent, ReasonAlreadyVoted, ReasonBudgetVersionStale, ReasonCreditReserved,
		ReasonStatementSequenceIncomplete, ReasonUnexplainedDifference, ReasonReconciliationLocked,
		ReasonJournalLockActive, ReasonStatementAlreadyLoaded, ReasonSuspenseNotUnallocated, ReasonLiabilityUnderHold, ReasonEntryAlreadyReversed,
		ReasonWriteOffExtinguished, ReasonWriteOffAlreadyReinstated, ReasonModeSunset,
		ReasonTillAlreadyOpen, ReasonCashierHasOpenTill,
		ReasonTillNotOpen, ReasonChequeBlocked,
		ReasonTillNotReconciled, ReasonDepositReceiptMissing,
		ReasonDepartureOutsideWindow, ReasonInspectionPending, ReasonResidencyRuleFailed,
		ReasonOperatorLicenceExpired, ReasonOperatorBondExpired, ReasonBatchAlreadyLoaded,
		ReasonExitNotValidated, ReasonCashCapExceeded, ReasonClaimAlreadyPaid,
		ReasonWorkInFlight, ReasonFamilyAlreadyReal, ReasonFamilyNotSwitched,
		ReasonPaymentReferenceConflict, ReasonPaymentAlreadyCleared, ReasonReceiptNotReady,
		ReasonPaymentNotCleared, ReasonBackfillIncomplete,
		ReasonPaymentReferenceExpired, ReasonOrderClosed, ReasonChannelNotInEffect,
		ReasonBatchAlreadyReleased, ReasonDigestMismatch, ReasonStatusFileAlreadyLoaded,
		ReasonPayoutAlreadySettled,
	}
}

// AllForbiddenReasons lists every stable forbidden reason code documented in
// the OpenAPI contract.
func AllForbiddenReasons() []Code {
	return []Code{ReasonRoleMissing, ReasonOfficeScope, ReasonSeparationOfDuties,
		ReasonMandateActionMissing, ReasonMandateScopeMissing, ReasonSimulatedSenderDisabled,
		ReasonFamilySwitched, ReasonMakerIsApprover, ReasonApproverIsFunder, ReasonRoleNotInBand,
		ReasonApprovalLevelMissing, ReasonOwnerOnly,
		ReasonSupervisorIsCashier, ReasonOperatorCannotValidate, ReasonNotClaimOperator,
		ReasonPreparerIsApprover, ReasonPreparerIsReleaser, ReasonApproverIsReleaser,
		ReasonSignatureInvalid, ReasonCallbackReplayed}
}
