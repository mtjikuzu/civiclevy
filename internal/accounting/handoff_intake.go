package accounting

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Refusal reasons the handoff intake adds before any journal work.
const (
	handoffRefusalAmountScaleInvalid = "amount_scale_invalid"
	handoffRefusalHandoffReference   = "handoff_reference_conflict"
	handoffRefusalPeriodInvalid      = "period_invalid"
	handoffRefusalTaxTypeUnknown     = "tax_type_unknown"
)

// HandoffIntake checks Filing's instructions in the caller's transaction.
type HandoffIntake struct {
	Pack  *countrypack.Pack
	Clock clock.Clock
}

// HandoffResult carries either the applied journal or a business refusal.
type HandoffResult struct {
	Request   LiabilityHandoffRequested
	JournalID int64
	AppliedAt time.Time
	Replayed  bool
	Refusal   string
}

// Apply calls apply only for a new, valid handoff. It must return the journal
// ID from the same transaction. A posting error retains the request so the
// receiver can refuse a conflict after rolling back to its savepoint. Other
// errors abort delivery. Refusals never become replay results.
func (i HandoffIntake) Apply(ctx context.Context, tx pgx.Tx, raw []byte,
	apply func(context.Context, pgx.Tx, LiabilityHandoffRequested) (int64, error),
) (HandoffResult, error) {
	request, err := ReadLiabilityHandoffRequested(raw)
	if errors.Is(err, domain.ErrUnknownVersion) {
		// The dispatcher persists the literal error string in dead letters.
		return HandoffResult{}, domain.ErrUnknownVersion
	}
	if err != nil {
		return HandoffResult{}, domain.ErrMalformedPayload
	}
	digest, err := instructionDigest(raw)
	if err != nil {
		return HandoffResult{}, err
	}
	result := HandoffResult{Request: request}
	key := result.key()
	previous, err := key.lookup(ctx, tx)
	if err != nil {
		return HandoffResult{}, err
	}
	switch {
	case previous.digest == digest:
		result.JournalID, result.AppliedAt = previous.journalID, previous.appliedAt
		result.Replayed = true
		return result, nil
	case previous.digest != "":
		result.Refusal = handoffRefusalHandoffReference
	default:
		result.Refusal = request.refusalReason(i.Pack)
	}
	if result.Refusal != "" {
		return result, result.recordRefusal(ctx, tx, i.Clock.Now())
	}
	if apply == nil {
		return HandoffResult{}, errors.New("missing handoff handler")
	}
	result.JournalID, err = apply(ctx, tx, request)
	if err != nil {
		return HandoffResult{Request: request}, err
	}
	result.AppliedAt = i.Clock.Now().UTC().Truncate(time.Microsecond)
	return result, key.recordApplied(ctx, tx, digest, result.JournalID, result.AppliedAt)
}

func (r LiabilityHandoffRequested) refusalReason(pack *countrypack.Pack) string {
	if !pack.HasTaxType(r.TaxType) {
		return handoffRefusalTaxTypeUnknown
	}
	start, startErr := time.Parse(time.DateOnly, r.PeriodStart)
	end, endErr := time.Parse(time.DateOnly, r.PeriodEnd)
	if startErr != nil || endErr != nil || !start.Before(end) {
		return handoffRefusalPeriodInvalid
	}
	for _, e := range r.Entries {
		if e.Currency != pack.Currency {
			return ErrCurrencyNotLedgerCurrency.Error()
		}
		_, fraction, _ := strings.Cut(e.Amount, ".")
		if len(fraction) > pack.FractionalDigits {
			return handoffRefusalAmountScaleInvalid
		}
	}
	return ""
}

// Match the simulation's digest over the full payload, including additive
// fields. JSON object order and whitespace may change in the outbox.
func instructionDigest(raw []byte) (string, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var fields map[string]any
	if err := decoder.Decode(&fields); err != nil {
		return "", err
	}
	canonical, err := json.Marshal(fields)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(canonical)), nil
}
