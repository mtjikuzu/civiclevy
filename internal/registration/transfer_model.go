package registration

import (
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

// Transfer case states. E5a only opens a pending case; later slices decide it.
const (
	TransferStatePending = "pending"
)

// Transfer trigger sources recorded on each opened case.
const (
	TransferTriggerRelocation               = "relocation"
	TransferTriggerOfficerSegmentChange     = "officer_segment_change"
	TransferTriggerStrategicSectorPromotion = "strategic_sector_promotion"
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
)

// History actions written for transfer cases.
const (
	ActionTransferCaseOpened     = "transfer_case_opened"
	ActionTransferSegmentChanged = "transfer_segment_changed"
)

// TransferCase is one pending transfer opened in the taxpayer's current home
// office with the proposed destination attached for review. The home office is
// never changed by opening a case.
type TransferCase struct {
	Reference          string    `json:"reference"`
	Taxpayer           string    `json:"taxpayer"`
	Party              string    `json:"party"`
	FromOffice         string    `json:"from_office"`
	ToOffice           string    `json:"to_office"`
	FromSegment        string    `json:"from_segment,omitempty"`
	ToSegment          string    `json:"to_segment,omitempty"`
	TriggerSource      string    `json:"trigger_source"`
	State              string    `json:"state"`
	DistrictVerified   bool      `json:"district_verified"`
	CompanyVerified    bool      `json:"company_verified"`
	SourceKey          string    `json:"source_key,omitempty"`
	DestinationCountry string    `json:"destination_country,omitempty"`
	DestinationRegion  string    `json:"destination_region,omitempty"`
	Reason             string    `json:"reason,omitempty"`
	Revision           int       `json:"revision"`
	CreatedAt          time.Time `json:"created_at"`
	UpdatedAt          time.Time `json:"updated_at"`
}

// RelocationRequest asks to move a taxpayer to a destination physical address.
type RelocationRequest struct {
	Address party.Address `json:"address"`
	Reason  string        `json:"reason,omitempty"`
}

// SegmentChangeRequest applies an officer-initiated segment change.
type SegmentChangeRequest struct {
	Segment string `json:"segment"`
	Office  string `json:"office,omitempty"`
	Reason  string `json:"reason,omitempty"`
}

// transferVerificationError reports a relocation whose destination district or
// simulated company record could not be verified. No case or reservation opens.
type transferVerificationError struct {
	Reason string
}

func (e *transferVerificationError) Error() string {
	return "transfer verification failed: " + e.Reason
}

// ErrTaxpayerReserved reports that another pending workflow already holds the
// taxpayer reservation.
var ErrTaxpayerReserved = domain.NewError(domain.CodeConflict, "taxpayer is already reserved")
