package outbox

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	// ActionYearEndChange is the outbox action and CloudEvents type suffix for
	// an approved financial year end change.
	ActionYearEndChange = "year_end_change"
	// DestinationFiling is the local Filing destination for year end changes.
	DestinationFiling = "filing"

	stateActive = "active"
)

// YearEndChangeNotice is one approved financial year end change appended to
// the ordered outbox for Filing.
type YearEndChangeNotice struct {
	Amendment             string
	Party                 string
	Taxpayer              string
	RegistrationReference string
	PreviousYearEnd       string
	NewYearEnd            string
	EffectiveDate         string
	YearEndPeriod         *domain.YearEndPeriod
	TaxpayerRevision      int
	Actor                 string
	Office                string
	RequestID             string
	Time                  time.Time
}

// YearEndChange is the parsed year end change event consumed by Filing.
type YearEndChange struct {
	EventID               string
	Subject               string
	Amendment             string
	Taxpayer              string
	RegistrationReference string
	PreviousYearEnd       string
	NewYearEnd            string
	EffectiveDate         string
	YearEndPeriod         *domain.YearEndPeriod
	TaxpayerRevision      int
	Time                  time.Time
}

// YearEndChangeSubject returns the ordering stream for one taxpayer's year end
// changes.
func YearEndChangeSubject(taxpayer string) string {
	return "taxpayer:" + taxpayer
}

// YearEndChangeEventID derives the stable event id for one approved year end
// change so approval replays converge on one stored event.
func YearEndChangeEventID(amendment, previous, next string, revision int) string {
	name := fmt.Sprintf("year-end-change|%d:%s|%s|%s|%d", len(amendment), amendment, previous, next, revision)
	sum := sha256.Sum256([]byte(name))
	return "fye-" + hex.EncodeToString(sum[:])
}

func validYearEnd(value string) bool {
	if len(value) != 5 {
		return false
	}
	parsed, err := time.Parse("01-02", value)
	return err == nil && parsed.Format("01-02") == value
}

func (n YearEndChangeNotice) validate() error {
	if n.Amendment == "" || n.Party == "" || n.Taxpayer == "" ||
		n.PreviousYearEnd == "" || n.NewYearEnd == "" || n.TaxpayerRevision < 1 || n.Time.IsZero() {
		return fmt.Errorf("invalid year end change for amendment %q", n.Amendment)
	}
	if !validYearEnd(n.PreviousYearEnd) || !validYearEnd(n.NewYearEnd) {
		return fmt.Errorf("invalid year end dates %q to %q", n.PreviousYearEnd, n.NewYearEnd)
	}
	if n.EffectiveDate != "" && !validDay(n.EffectiveDate) {
		return fmt.Errorf("invalid year end effective date %q", n.EffectiveDate)
	}
	return nil
}

func validDay(value string) bool {
	parsed, err := time.Parse("2006-01-02", value)
	return err == nil && parsed.Format("2006-01-02") == value
}

// AppendYearEndChange appends one year end change event idempotently through
// db, which may be a pool or a transaction. Replays with the same change leave
// the existing event untouched.
func AppendYearEndChange(ctx context.Context, db store.DBTX, n YearEndChangeNotice) (Event, error) {
	if err := n.validate(); err != nil {
		return Event{}, err
	}
	subject := YearEndChangeSubject(n.Taxpayer)
	sequence, err := nextSequence(ctx, db, subject, n.TaxpayerRevision)
	if err != nil {
		return Event{}, err
	}
	event := Event{
		SpecVersion: SpecVersion,
		ID:          YearEndChangeEventID(n.Amendment, n.PreviousYearEnd, n.NewYearEnd, n.TaxpayerRevision),
		Source:      Source,
		Type:        EventType(ActionYearEndChange),
		Subject:     subject,
		Time:        n.Time.UTC(),
		Sequence:    sequence,
		Data: TransitionData{
			SchemaID:              transitionSchema,
			SchemaVersion:         1,
			Target:                n.Taxpayer,
			TargetKind:            targetKindTaxpayer,
			Revision:              n.TaxpayerRevision,
			Action:                ActionYearEndChange,
			PreviousState:         stateActive,
			NextState:             stateActive,
			ChangedFields:         []string{"/profile/financial_year_end"},
			Actor:                 n.Actor,
			Office:                n.Office,
			Purpose:               "profile_amendment",
			CorrelationReference:  n.RequestID,
			RequestReference:      n.Amendment,
			RegistrationReference: n.RegistrationReference,
			TaxpayerReference:     n.Taxpayer,
			PreviousYearEnd:       n.PreviousYearEnd,
			NewYearEnd:            n.NewYearEnd,
			EffectiveDate:         n.EffectiveDate,
			YearEndPeriod:         n.YearEndPeriod,
			TaxpayerRevision:      n.TaxpayerRevision,
			Destination:           DestinationFiling,
		},
	}
	if err := writeEvent(ctx, db, event, n.TaxpayerRevision, true); err != nil {
		return Event{}, err
	}
	return event, nil
}

// ReadYearEndChange validates and decodes one stored year end change event.
func ReadYearEndChange(event Event) (YearEndChange, error) {
	if event.ID == "" {
		return YearEndChange{}, fmt.Errorf("invalid year end event: missing event id")
	}
	if event.Type != EventType(ActionYearEndChange) {
		return YearEndChange{}, fmt.Errorf("invalid year end event %s: unexpected type %q", event.ID, event.Type)
	}
	data, err := event.CanonicalData()
	if err != nil {
		return YearEndChange{}, err
	}
	if data.RequestReference == "" || data.TaxpayerReference == "" ||
		data.PreviousYearEnd == "" || data.NewYearEnd == "" ||
		data.TaxpayerRevision < 1 || data.Revision != data.TaxpayerRevision {
		return YearEndChange{}, fmt.Errorf("invalid year end event %s: missing change fields", event.ID)
	}
	if !validYearEnd(data.PreviousYearEnd) || !validYearEnd(data.NewYearEnd) {
		return YearEndChange{}, fmt.Errorf("invalid year end event %s: invalid dates %q to %q",
			event.ID, data.PreviousYearEnd, data.NewYearEnd)
	}
	if data.EffectiveDate != "" && !validDay(data.EffectiveDate) {
		return YearEndChange{}, fmt.Errorf("invalid year end event %s: invalid effective date %q",
			event.ID, data.EffectiveDate)
	}
	return YearEndChange{
		EventID:               event.ID,
		Subject:               event.Subject,
		Amendment:             data.RequestReference,
		Taxpayer:              data.TaxpayerReference,
		RegistrationReference: data.RegistrationReference,
		PreviousYearEnd:       data.PreviousYearEnd,
		NewYearEnd:            data.NewYearEnd,
		EffectiveDate:         data.EffectiveDate,
		YearEndPeriod:         data.YearEndPeriod,
		TaxpayerRevision:      data.TaxpayerRevision,
		Time:                  event.Time.UTC(),
	}, nil
}
