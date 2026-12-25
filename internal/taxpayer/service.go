package taxpayer

import (
	"context"
	"crypto/rand"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/publiclimit"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	refusalTarget               = "permanent-tin"
	refusalReasonRangeExhausted = "range_exhausted"
	channelService              = "service"
	purposePermanentTIN         = "permanent_tin"
)

// Service allocates permanent TINs using the configured country pack rule.
type Service struct {
	store  *store.Store
	rule   countrypack.TINRule
	pack   *countrypack.Pack
	window publiclimit.Window
	audit  *audit.Writer
	clock  clock.Clock
}

// NewService builds the allocator from a validated country pack and store.
func NewService(st *store.Store, pack *countrypack.Pack, writer *audit.Writer, c clock.Clock) *Service {
	return &Service{store: st, pack: pack, rule: pack.TINRule(), audit: writer, clock: c}
}

// Reserve assigns a permanent TIN to cmd.Party in its own completion
// transaction. A retry for the same subject returns its prior record.
func (s *Service) Reserve(ctx context.Context, cmd Command) (Record, error) {
	if err := cmd.validate(); err != nil {
		return Record{}, err
	}
	var out Record
	var outcomeErr error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rec, err := s.ReserveTx(ctx, tx, cmd)
		if errors.Is(err, ErrExhausted) || errors.Is(err, domain.ErrTINReuseForbidden) {
			outcomeErr = err
			return nil
		}
		if err != nil {
			return err
		}
		out = rec
		return nil
	})
	if err != nil {
		return Record{}, err
	}
	if outcomeErr != nil {
		return Record{}, outcomeErr
	}
	return out, nil
}

// ReserveTx assigns a TIN inside tx so another feature's completion
// transaction can include the allocation, taxpayer row and history atomically.
func (s *Service) ReserveTx(ctx context.Context, tx pgx.Tx, cmd Command) (Record, error) {
	if err := cmd.validate(); err != nil {
		return Record{}, err
	}
	rec, err := s.reserveInTx(ctx, tx, cmd)
	var reason string
	switch {
	case errors.Is(err, ErrExhausted):
		reason = refusalReasonRangeExhausted
	case errors.Is(err, domain.ErrTINReuseForbidden):
		reason = domain.ReasonTINReuseForbidden
	default:
		return rec, err
	}
	if auditErr := s.recordFailure(ctx, tx, cmd, reason); auditErr != nil {
		return Record{}, auditErr
	}
	return Record{}, err
}

func (s *Service) recordFailure(ctx context.Context, tx pgx.Tx, cmd Command, reason string) error {
	return s.audit.RecordActionFailed(ctx, tx, audit.Event{
		Actor:       cmd.Actor,
		Office:      cmd.Office,
		Channel:     channelService,
		Purpose:     purposePermanentTIN,
		Correlation: cmd.RequestID,
		Target:      refusalTarget,
		TargetKind:  refusalTarget,
		Reason:      reason,
	})
}

func (s *Service) reserveInTx(ctx context.Context, tx pgx.Tx, cmd Command) (Record, error) {
	existing, found, err := loadTaxpayerByParty(ctx, tx, cmd.Party)
	if err != nil {
		return Record{}, err
	}
	if found {
		return existing, nil
	}

	nextSerial, err := lockNextSerial(ctx, tx)
	if err != nil {
		return Record{}, err
	}

	// Recheck after taking the allocation lock so a concurrent request for the
	// same subject returns the committed record instead of colliding.
	existing, found, err = loadTaxpayerByParty(ctx, tx, cmd.Party)
	if err != nil {
		return Record{}, err
	}
	if found {
		return existing, nil
	}

	return s.issueNextTIN(ctx, tx, cmd, nextSerial)
}

func (s *Service) issueNextTIN(ctx context.Context, tx pgx.Tx, cmd Command, nextSerial int64) (Record, error) {
	serial := nextSerial
	if serial < s.rule.MinSerial() {
		serial = s.rule.MinSerial()
	}
	for serial <= s.rule.MaxSerial() {
		issued, skipped, err := s.rule.Issue(serial)
		if err != nil {
			return Record{}, err
		}
		if !skipped {
			record, stored, err := s.tryInsertTIN(ctx, tx, cmd, issued, serial)
			if err != nil {
				return Record{}, err
			}
			if stored {
				return record, nil
			}
		}
		if serial == s.rule.MaxSerial() {
			break
		}
		serial++
	}
	return Record{}, ErrExhausted
}

// tryInsertTIN persists issued when it is not already used in the register.
// stored reports whether the record was persisted.
func (s *Service) tryInsertTIN(ctx context.Context, tx pgx.Tx, cmd Command, issued string, serial int64) (Record, bool, error) {
	status, err := store.TINStatus(ctx, tx, issued)
	if err != nil {
		return Record{}, false, err
	}
	if domain.TerminalTaxpayerStatus(status) {
		// A later command must not get stuck on this permanently unavailable serial.
		if err := advanceSequence(ctx, tx, serial+1); err != nil {
			return Record{}, false, err
		}
		return Record{}, false, domain.ErrTINReuseForbidden
	}
	if status != "" {
		return Record{}, false, nil
	}
	record, err := s.persist(ctx, tx, cmd, issued, serial)
	if err != nil {
		return Record{}, false, err
	}
	return record, true, nil
}

func (s *Service) persist(ctx context.Context, tx pgx.Tx, cmd Command, issued string, serial int64) (Record, error) {
	tin, err := domain.NewTIN(issued, s.rule)
	if err != nil {
		return Record{}, err
	}
	now := s.clock.Now().UTC()
	rec := Record{
		Reference:    newReference(),
		Party:        cmd.Party,
		TIN:          tin,
		RegisteredOn: now.Format("2006-01-02"),
		Status:       StatusActive,
		CreatedAt:    now,
	}
	if err := insertTaxpayer(ctx, tx, rec); err != nil {
		return Record{}, err
	}
	if err := advanceSequence(ctx, tx, serial+1); err != nil {
		return Record{}, err
	}
	if err := s.audit.WriteHistory(ctx, tx, audit.HistoryRecord{
		Target:               rec.Reference,
		TargetRevision:       1,
		Action:               HistoryActionTINAssigned,
		Actor:                cmd.Actor,
		Office:               cmd.Office,
		Outcome:              "success",
		NextState:            rec.Status,
		ChangedFields:        []string{"party", "tin", "status"},
		Purpose:              "permanent_tin",
		Channel:              "service",
		CorrelationReference: cmd.RequestID,
	}); err != nil {
		return Record{}, err
	}
	return rec, nil
}

func newReference() string {
	return "taxpayer-" + strings.ToLower(rand.Text())
}
