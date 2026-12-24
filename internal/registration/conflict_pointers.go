package registration

// JSON Pointer and safe detail constants shared by conflict problems.
const (
	pointerAttempt                     = "/attempt"
	pointerCustomsCode                 = "/customs_code"
	pointerEffectiveDate               = "/effective_date"
	pointerLegalReferral               = "/legal_referral"
	pointerMandate                     = "/mandate"
	pointerOneTimeCode                 = "/one_time_code"
	pointerParty                       = "/party"
	pointerProvider                    = "/provider"
	pointerReplacement                 = "/document_replacement"
	pointerRequest                     = "/request"
	pointerRevision                    = "/revision"
	pointerSecondaryIdentifier         = "/secondary_identifier"
	pointerState                       = "/state"
	pointerStatusRequest               = "/status_request"
	pointerTierRoute                   = "/tier_route"
	pointerTypeStatusRequest           = "/type_status_request"
	pointerWalkIn                      = "/walk_in"
	detailApplicationStateChanged      = "application state changed concurrently"
	detailAmendmentTargetUnavailable   = "amendment target party is no longer available"
	detailStatusRequestNotPending      = "status request is no longer pending"
	detailTypeRegistrationStateChanged = "type registration state changed concurrently"
	detailTypeStatusRequestDecided     = "type status request was already decided"
)
