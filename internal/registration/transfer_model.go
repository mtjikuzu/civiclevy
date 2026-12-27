package registration

import (
	"fmt"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

// Transfer case states. E5a opens a pending case; E5b hands it over.
const (
	TransferStatePending     = "pending"
	TransferStateTransferred = "transferred"
	TransferStateAccepted    = "accepted"
	TransferStateWithdrawn   = "withdrawn"
	TransferStateRejected    = "rejected"
)

// Transfer trigger sources recorded on each opened case.
const (
	TransferTriggerRelocation               = "relocation"
	TransferTriggerOfficerSegmentChange     = "officer_segment_change"
	TransferTriggerStrategicSectorPromotion = "strategic_sector_promotion"
	TransferTriggerStrategicSectorDemotion  = "strategic_sector_demotion"
)

// Transfer reservation kind stored while a case is pending.
const (
	transferReservationKind = "transfer"
	transferTarget          = "transfer-case"
	purposeTransfer         = "transfer_case"
	channelInternal         = "service"
	reasonTooLong           = "too_long"
	organisationKind        = "organisation"
	addressPhysicalUse      = "physical"
	fieldToOffice           = "to_office"
	fieldAcceptedBy         = "accepted_by"
	fieldReservation        = "reservation"
	metadataFromOffice      = "from_office"
)

// History actions written for transfer cases.
const (
	ActionTransferCaseOpened     = "transfer_case_opened"
	ActionTransferSegmentChanged = "transfer_segment_changed"
	ActionTransferHandedOver     = "transfer_handed_over"
	ActionTransferAccepted       = "transfer_accepted"
	ActionTransferWithdrawn      = "transfer_withdrawn"
	ActionTransferRejected       = "transfer_rejected"
	ActionOfficeAssigned         = "office_assigned"
)

// Acceptance task states recorded for the receiving office.
const (
	TransferAcceptanceStatePending  = "pending"
	TransferAcceptanceStateAccepted = "accepted"
	TransferAcceptanceStateRejected = "rejected"
)

// TransferWarning records a non-blocking finding or an unavailable source at approval.
type TransferWarning struct {
	Source      string `json:"source"`
	TaxType     string `json:"tax_type"`
	Reference   string `json:"reference,omitempty"`
	BalanceKind string `json:"balance_kind,omitempty"`
	Amount      string `json:"amount,omitempty"`
	// NotYetDue is assessed tax posted but not yet due and not yet settled.
	NotYetDue   string `json:"not_yet_due,omitempty"`
	Unavailable bool   `json:"unavailable,omitempty"`
}

// TransferCase is one pending transfer opened in the taxpayer's current home
// office with the proposed destination attached for review. The home office is
// never changed by opening a case.
type TransferCase struct {
	Reference          string            `json:"reference"`
	Taxpayer           string            `json:"taxpayer"`
	Party              string            `json:"party"`
	FromOffice         string            `json:"from_office"`
	ToOffice           string            `json:"to_office"`
	FromSegment        string            `json:"from_segment,omitempty"`
	ToSegment          string            `json:"to_segment,omitempty"`
	TriggerSource      string            `json:"trigger_source"`
	State              string            `json:"state"`
	DistrictVerified   bool              `json:"district_verified"`
	CompanyVerified    bool              `json:"company_verified"`
	SourceKey          string            `json:"source_key,omitempty"`
	DestinationCountry string            `json:"destination_country,omitempty"`
	DestinationRegion  string            `json:"destination_region,omitempty"`
	Reason             string            `json:"reason,omitempty"`
	RequestedBy        string            `json:"requested_by,omitempty"`
	ApprovedBy         string            `json:"approved_by,omitempty"`
	ApprovedAt         *time.Time        `json:"approved_at,omitempty"`
	Warnings           []TransferWarning `json:"warnings,omitempty"`
	EvidenceReferences []string          `json:"evidence_references,omitempty"`
	Revision           int               `json:"revision"`
	CreatedAt          time.Time         `json:"created_at"`
	UpdatedAt          time.Time         `json:"updated_at"`

	// Keep the verified street address out of queue and acceptance responses.
	destinationAddress *party.Address `json:"-"`
}

// RelocationRequest asks to move a taxpayer to a destination physical address.
type RelocationRequest struct {
	Address party.Address `json:"address"`
	Reason  string        `json:"reason"`
}

// TransferApprovalRequest carries the revision of the pending case the
// sending supervisor reviewed. A case that has moved on is refused as stale.
type TransferApprovalRequest struct {
	Revision *int `json:"revision"`
}

// SegmentChangeRequest applies an officer-initiated segment change.
type SegmentChangeRequest struct {
	Segment string `json:"segment"`
	Office  string `json:"office,omitempty"`
	Reason  string `json:"reason"`
}

// transferVerificationError reports a relocation whose destination district or
// simulated company record could not be verified. No case or reservation opens.
type transferVerificationError struct {
	Reason string
}

func (e *transferVerificationError) Error() string {
	return "transfer verification failed: " + e.Reason
}

// TransferAcceptanceTask is the one pending acceptance task handed to the
// receiving office with the dossier's evidence references at handover time.
type TransferAcceptanceTask struct {
	Reference          string            `json:"reference"`
	Transfer           string            `json:"transfer"`
	Taxpayer           string            `json:"taxpayer"`
	Office             string            `json:"office"`
	State              string            `json:"state"`
	Warnings           []TransferWarning `json:"warnings,omitempty"`
	EvidenceReferences []string          `json:"evidence_references"`
	CreatedAt          time.Time         `json:"created_at"`
	UpdatedAt          time.Time         `json:"updated_at"`
}

// TransferBlockedError reports that one or more pre-handover clearance checks
// still block approval. It unwraps to a conflict.
type TransferBlockedError struct {
	OpenCases       []string
	UnpostedReturns []string
	OverduePeriods  []string
}

func (e *TransferBlockedError) checks() []string {
	blocking := make([]string, 0, 2)
	if len(e.OpenCases) > 0 {
		blocking = append(blocking, SuspensionCheckOpenCases)
	}
	if len(e.UnpostedReturns) > 0 {
		blocking = append(blocking, SuspensionCheckUnpostedReturns)
	}
	if len(e.OverduePeriods) > 0 {
		blocking = append(blocking, "overdue unfiled periods: "+strings.Join(e.OverduePeriods, ", "))
	}
	return blocking
}

func (e *TransferBlockedError) Error() string {
	blocking := e.checks()
	if len(blocking) == 0 {
		return "transfer is blocked by clearance checks"
	}
	return "transfer blocked by checks: " + strings.Join(blocking, ", ")
}

// Problem field pointers and reasons that name each blocker in a refused
// approval, so the sending office sees what to clear.
const (
	pointerTransferOpenCases       = "/open_cases"
	pointerTransferUnpostedReturns = "/unposted_returns"
	pointerTransferOverduePeriods  = "/overdue_periods"
	reasonTransferOpenCase         = "open_case"
	reasonTransferUnpostedReturn   = "unposted_return"
	reasonTransferOverduePeriod    = "overdue_unfiled_period"
)

// fieldErrors lists one problem field error per blocker, in the order open
// cases, unposted returns, then overdue unfiled periods.
func (e *TransferBlockedError) fieldErrors() []api.FieldError {
	out := make([]api.FieldError, 0, len(e.OpenCases)+len(e.UnpostedReturns)+len(e.OverduePeriods))
	for _, group := range []struct {
		pointer, reason string
		values          []string
	}{
		{pointerTransferOpenCases, reasonTransferOpenCase, e.OpenCases},
		{pointerTransferUnpostedReturns, reasonTransferUnpostedReturn, e.UnpostedReturns},
		{pointerTransferOverduePeriods, reasonTransferOverduePeriod, e.OverduePeriods},
	} {
		for _, value := range group.values {
			out = append(out, api.FieldError{Pointer: group.pointer, Reason: group.reason, Detail: value})
		}
	}
	return out
}

func (e *TransferBlockedError) Unwrap() error { return domain.ErrConflict }

// Is reports whether target is another TransferBlockedError.
func (e *TransferBlockedError) Is(target error) bool {
	_, ok := target.(*TransferBlockedError)
	return ok
}

// ErrTransferBlocked is the sentinel form of TransferBlockedError.
var ErrTransferBlocked = &TransferBlockedError{}

// TransferStateError reports an approval on a transfer that is not pending.
type TransferStateError struct {
	Reference string
	State     string
}

func (e *TransferStateError) Error() string {
	return fmt.Sprintf("transfer case %s is already %s", e.Reference, e.State)
}

func (e *TransferStateError) Unwrap() error { return domain.ErrConflict }

// Conflict names the transfer state rule without exposing other-party data.
func (e *TransferStateError) Conflict() domain.ConflictInfo {
	return domain.ConflictInfo{Pointer: "/transfer", Reason: domain.ReasonTransferStateRefused, Detail: "transfer case is not in a state that allows this action"}
}

// Is reports whether target is another TransferStateError.
func (e *TransferStateError) Is(target error) bool {
	_, ok := target.(*TransferStateError)
	return ok
}

// ErrTransferState is the sentinel form of TransferStateError.
var ErrTransferState = &TransferStateError{}

// ErrTransferSelfApproval reports an approval attempted by the principal who
// requested the transfer.
var ErrTransferSelfApproval = domain.NewError(domain.CodeForbidden,
	"transfer approver must be independent of the requester")

// ErrTaxpayerReserved reports that another pending workflow already holds the
// taxpayer reservation.
var ErrTaxpayerReserved = ErrReservationConflict

func (c TransferCase) transition(action string) (string, error) {
	transitions := map[string]map[string]string{
		TransferStatePending:     {ActionTransferHandedOver: TransferStateTransferred, ActionTransferWithdrawn: TransferStateWithdrawn, ActionTransferRejected: TransferStateRejected},
		TransferStateTransferred: {ActionTransferAccepted: TransferStateAccepted, ActionTransferRejected: TransferStateRejected},
	}
	next, ok := transitions[c.State][action]
	if !ok {
		return "", &TransferStateError{Reference: c.Reference, State: c.State}
	}
	return next, nil
}

func (c TransferCase) closureEvent(action string, req ReasonRequest) (historyInput, error) {
	if action != ActionTransferWithdrawn && action != ActionTransferRejected {
		return historyInput{}, &TransferStateError{Reference: c.Reference, State: c.State}
	}
	next, err := c.transition(action)
	if err != nil {
		return historyInput{}, err
	}
	reason, err := parseReasonAtRevision(req, c.Revision)
	if err != nil {
		return historyInput{}, err
	}
	office := c.FromOffice
	changed := []string{fieldState, fieldReservation}
	if c.State == TransferStateTransferred {
		office = c.ToOffice
		changed = append(changed, "acceptance_task", "dossier_grant")
	}
	return historyInput{target: c.Reference, revision: c.Revision + 1, action: action, office: office, previous: c.State, next: next, changed: changed, reason: strings.TrimSpace(reason), purpose: purposeTransfer}, nil
}
