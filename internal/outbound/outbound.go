// Package outbound queues cross-module requests in the transaction that
// approves the registry change that implied them.
package outbound

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const requestSchema = "Request"

// Request kinds stored in the outbound queue.
const (
	KindYearEndChange          = "year_end_change"
	KindSectorTransfer         = "sector_transfer"
	KindCertificateReplacement = "certificate_replacement"
)

// Destinations and actions consumed by downstream modules.
const (
	DestinationFiling         = "filing"
	DestinationSectorTransfer = "sector_transfer"
	DestinationCertificate    = "certificate"

	ActionYearEndChange          = "year_end_change"
	ActionSectorTransfer         = "sector_transfer"
	ActionCertificateReplacement = "certificate_replacement"
)

// Request is one queued outbound request. Key is derived deterministically
// from the amendment or transfer and the kind so replaying an approval converges.
type Request struct {
	domain.PayloadSchema
	ID              int64           `json:"id"`
	Key             string          `json:"request_key"`
	Amendment       string          `json:"amendment"`
	Transfer        string          `json:"transfer,omitempty"`
	Party           string          `json:"party"`
	Taxpayer        string          `json:"taxpayer"`
	Kind            string          `json:"kind"`
	Destination     string          `json:"destination"`
	Action          string          `json:"action"`
	PreviousYearEnd string          `json:"previous_year_end,omitempty"`
	NewYearEnd      string          `json:"new_year_end,omitempty"`
	PreviousSector  string          `json:"previous_sector,omitempty"`
	NewSector       string          `json:"new_sector,omitempty"`
	ChangedFields   []string        `json:"changed_fields,omitempty"`
	Payload         json.RawMessage `json:"payload,omitempty"`
	CreatedAt       time.Time       `json:"created_at"`
}

// RequestKey derives the stable key for one amendment and request kind. Length
// prefixes keep distinct inputs unambiguous.
func RequestKey(amendment, kind string) string {
	name := fmt.Sprintf("outbound|%d:%s|%d:%s", len(amendment), amendment, len(kind), kind)
	sum := sha256.Sum256([]byte(name))
	return "out-" + hex.EncodeToString(sum[:])
}

// YearEndChangeRequest builds the Filing request for a financial year-end
// move, carrying both the previous and the new year end.
func YearEndChangeRequest(amendment, partyRef, taxpayerRef, previous, next string, createdAt time.Time) Request {
	return Request{
		PayloadSchema:   domain.VersionOne(requestSchema),
		Key:             RequestKey(amendment, KindYearEndChange),
		Amendment:       amendment,
		Party:           partyRef,
		Taxpayer:        taxpayerRef,
		Kind:            KindYearEndChange,
		Destination:     DestinationFiling,
		Action:          ActionYearEndChange,
		PreviousYearEnd: previous,
		NewYearEnd:      next,
		CreatedAt:       createdAt,
	}
}

// SectorTransferRequest builds the transfer request for a move into a
// designated large-taxpayer sector.
func SectorTransferRequest(amendment, partyRef, taxpayerRef, previous, next string, createdAt time.Time) Request {
	return Request{
		PayloadSchema:  domain.VersionOne(requestSchema),
		Key:            RequestKey(amendment, KindSectorTransfer),
		Amendment:      amendment,
		Party:          partyRef,
		Taxpayer:       taxpayerRef,
		Kind:           KindSectorTransfer,
		Destination:    DestinationSectorTransfer,
		Action:         ActionSectorTransfer,
		PreviousSector: previous,
		NewSector:      next,
		CreatedAt:      createdAt,
	}
}

// CertificateReplacementRequest builds the certificate replacement queue item
// for a changed certificate-printed field.
func CertificateReplacementRequest(amendment, partyRef, taxpayerRef string, changedFields []string, createdAt time.Time) Request {
	fields := append([]string(nil), changedFields...)
	return Request{
		PayloadSchema: domain.VersionOne(requestSchema),
		Key:           RequestKey(amendment, KindCertificateReplacement),
		Amendment:     amendment,
		Party:         partyRef,
		Taxpayer:      taxpayerRef,
		Kind:          KindCertificateReplacement,
		Destination:   DestinationCertificate,
		Action:        ActionCertificateReplacement,
		ChangedFields: fields,
		CreatedAt:     createdAt,
	}
}

func (r Request) payload() ([]byte, error) {
	values := map[string]any{}
	switch r.Kind {
	case KindYearEndChange:
		values["previous_year_end"] = r.PreviousYearEnd
		values["new_year_end"] = r.NewYearEnd
	case KindSectorTransfer:
		values["previous_sector"] = r.PreviousSector
		values["new_sector"] = r.NewSector
	case KindCertificateReplacement:
		fields := r.ChangedFields
		if fields == nil {
			fields = []string{}
		}
		values["changed_fields"] = fields
	}
	data, err := json.Marshal(values)
	if err != nil {
		return nil, fmt.Errorf("encode outbound request payload: %w", err)
	}
	return data, nil
}

// ValidateSchema checks the contract before consuming a queued request.
func (r Request) ValidateSchema() error { return r.CheckSchema(requestSchema) }

func (r Request) valid() error {
	if err := r.ValidateSchema(); err != nil {
		return err
	}
	if r.Key == "" || r.Amendment == "" || r.Party == "" || r.Kind == "" ||
		r.Destination == "" || r.Action == "" || r.CreatedAt.IsZero() {
		return fmt.Errorf("invalid outbound request for amendment %q kind %q", r.Amendment, r.Kind)
	}
	switch r.Kind {
	case KindYearEndChange, KindSectorTransfer, KindCertificateReplacement:
		return nil
	default:
		return fmt.Errorf("unknown outbound request kind %q", r.Kind)
	}
}
