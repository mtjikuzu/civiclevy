package payments

import (
	"context"
	"log/slog"
	"maps"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	// PaymentHealthPath is the operational health read for Payments.
	PaymentHealthPath = "/api/v1/payment-health"

	paymentHealthTargetKind   = "payment_health"
	paymentHealthRoleDetail   = "Payments staff may read Payments health."
	paymentHealthLookupWindow = time.Hour
	paymentHealthShareWindow  = 30 * 24 * time.Hour

	paymentHealthReasonsField = "by_reason"
	paymentHealthSecondsField = "age_seconds"
	paymentHealthCountField   = "count"
	paymentHealthShareField   = "share"
)

// PaymentHealth is the current operational health of the Payments module.
type PaymentHealth struct {
	ReferenceLookupsRefusedLastHour     map[string]int64 `json:"reference_lookups_refused_last_hour"`
	OldestUnprocessedBankLineAgeSeconds int64            `json:"oldest_unprocessed_bank_line_age_seconds"`
	UndeliveredOutboxMessages           int64            `json:"undelivered_outbox_messages"`
	UnansweredInstructions              int64            `json:"unanswered_instructions"`
	PayoutInstructionRejectionShare     string           `json:"payout_instruction_rejection_share"`
}

// BankLineBacklog reports the load instant of the oldest reported bank line
// for one account whose report cursor is after afterLineID.
type BankLineBacklog interface {
	OldestLoadedLineAfter(ctx context.Context, bankAccount string, afterLineID int64) (time.Time, bool, error)
}

// PaymentHealthDeps are the dependencies for the Payments health service.
type PaymentHealthDeps struct {
	Store *Store
	Pack  *countrypack.Pack
	Clock clock.Clock
	Lines BankLineBacklog
}

// PaymentHealthService reads Payments operational health and logs changes.
type PaymentHealthService struct {
	store *Store
	pack  *countrypack.Pack
	clock clock.Clock
	lines BankLineBacklog
	mu    sync.Mutex
	last  PaymentHealth
	seen  bool
}

// NewPaymentHealthService builds the Payments health service.
func NewPaymentHealthService(deps PaymentHealthDeps) *PaymentHealthService {
	return &PaymentHealthService{
		store: deps.Store, pack: deps.Pack, clock: deps.Clock, lines: deps.Lines,
	}
}

func (s *PaymentHealthService) available() bool {
	return s != nil && s.store != nil && s.pack != nil && s.clock != nil && s.lines != nil
}

// Read computes the health snapshot for one authenticated caller and records
// the protected read. Successful reads emit a structured log line for each
// metric whose value changed since the previous read.
func (s *PaymentHealthService) Read(ctx context.Context, actor auth.Principal,
	requestID string,
) (PaymentHealth, error) {
	if !s.available() {
		return PaymentHealth{}, domain.ErrUnavailable
	}
	writer := audit.NewWriter(s.clock)
	event := audit.Event{
		Actor: actor.ID, Office: string(actor.Office), Channel: audit.ChannelStaff,
		Purpose: audit.PurposeReadProgress, Correlation: requestID,
		Target: paymentHealthTargetKind, TargetKind: paymentHealthTargetKind,
	}
	allowed := hasPaymentStaffRole(actor)
	var health PaymentHealth
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if !allowed {
			event.Reason = string(domain.ReasonRoleMissing)
			return writer.RecordReadDenied(ctx, tx, event)
		}
		snapshot, err := s.snapshot(ctx, tx, s.clock.Now().UTC())
		if err != nil {
			return err
		}
		health = snapshot
		return writer.RecordRead(ctx, tx, event)
	})
	if err != nil {
		return PaymentHealth{}, err
	}
	if !allowed {
		return PaymentHealth{}, domain.NewForbidden(domain.ReasonRoleMissing, paymentHealthRolesPointer,
			paymentHealthRoleDetail)
	}
	s.logChanges(ctx, health)
	return health, nil
}

const paymentHealthRolesPointer = "/roles"

func (s *PaymentHealthService) snapshot(ctx context.Context, tx pgx.Tx,
	now time.Time,
) (PaymentHealth, error) {
	refusals, err := loadReferenceLookupRefusals(ctx, tx, now.Add(-paymentHealthLookupWindow))
	if err != nil {
		return PaymentHealth{}, err
	}
	counts, err := loadHealthInstructionCounts(ctx, tx, now.Add(-paymentHealthShareWindow))
	if err != nil {
		return PaymentHealth{}, err
	}
	age, err := s.bankLineAge(ctx, tx, now)
	if err != nil {
		return PaymentHealth{}, err
	}
	return PaymentHealth{
		ReferenceLookupsRefusedLastHour:     refusals,
		OldestUnprocessedBankLineAgeSeconds: age,
		UndeliveredOutboxMessages:           counts.undelivered,
		UnansweredInstructions:              counts.unanswered,
		PayoutInstructionRejectionShare:     reportShare(counts.refused, counts.sent),
	}, nil
}

func (s *PaymentHealthService) bankLineAge(ctx context.Context, tx pgx.Tx, now time.Time) (int64, error) {
	cursors, err := loadBankLineCursors(ctx, tx)
	if err != nil {
		return 0, err
	}
	var oldest time.Time
	found := false
	for _, bank := range s.pack.Accounting.BankAccounts {
		loaded, ok, err := s.lines.OldestLoadedLineAfter(ctx, bank.Code, cursors[bank.Code])
		if err != nil {
			return 0, err
		}
		if ok && (!found || loaded.Before(oldest)) {
			oldest, found = loaded, true
		}
	}
	if !found {
		return 0, nil
	}
	return positiveAgeSeconds(now, oldest), nil
}

func positiveAgeSeconds(now, loaded time.Time) int64 {
	age := now.Sub(loaded)
	if age <= 0 {
		return 0
	}
	return int64(age / time.Second)
}

func (s *PaymentHealthService) logChanges(ctx context.Context, current PaymentHealth) {
	s.mu.Lock()
	if !s.seen {
		s.last = current
		s.seen = true
		s.mu.Unlock()
		return
	}
	previous := s.last
	s.last = current
	s.mu.Unlock()
	logger := api.LoggerFrom(ctx)
	if !maps.Equal(previous.ReferenceLookupsRefusedLastHour,
		current.ReferenceLookupsRefusedLastHour) {
		logger.InfoContext(ctx, "payment reference lookups refused changed",
			slog.Any(paymentHealthReasonsField, current.ReferenceLookupsRefusedLastHour))
	}
	if previous.OldestUnprocessedBankLineAgeSeconds != current.OldestUnprocessedBankLineAgeSeconds {
		logger.InfoContext(ctx, "oldest unprocessed bank line age changed",
			slog.Int64(paymentHealthSecondsField, current.OldestUnprocessedBankLineAgeSeconds))
	}
	if previous.UndeliveredOutboxMessages != current.UndeliveredOutboxMessages {
		logger.InfoContext(ctx, "undelivered outbox messages changed",
			slog.Int64(paymentHealthCountField, current.UndeliveredOutboxMessages))
	}
	if previous.UnansweredInstructions != current.UnansweredInstructions {
		logger.InfoContext(ctx, "unanswered instructions changed",
			slog.Int64(paymentHealthCountField, current.UnansweredInstructions))
	}
	if previous.PayoutInstructionRejectionShare != current.PayoutInstructionRejectionShare {
		logger.InfoContext(ctx, "payout instruction rejection share changed",
			slog.String(paymentHealthShareField, current.PayoutInstructionRejectionShare))
	}
}
