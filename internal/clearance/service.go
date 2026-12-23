package clearance

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// Option configures a clearance Service.
type Option func(*Service)

// WithLogger sets the service logger.
func WithLogger(logger *slog.Logger) Option {
	return func(s *Service) {
		if logger != nil {
			s.logger = logger
		}
	}
}

// Service commits clearance cases, routes task notices and escalates overdue
// unacknowledged work.
type Service struct {
	store  *store.Store
	pack   *countrypack.Pack
	clock  clock.Clock
	logger *slog.Logger
}

// NewService builds a clearance service from its dependencies.
func NewService(st *store.Store, pack *countrypack.Pack, c clock.Clock, opts ...Option) *Service {
	if c == nil {
		c = clock.RealClock{}
	}
	s := &Service{
		store:  st,
		pack:   pack,
		clock:  c,
		logger: slog.New(slog.DiscardHandler),
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

func (s *Service) taskSLADays() int {
	if s.pack != nil && s.pack.Scheduling.TaskNoticeSLADays > 0 {
		return s.pack.Scheduling.TaskNoticeSLADays
	}
	return defaultTaskNoticeSLADays
}

func validateEnqueue(req EnqueueRequest) error {
	if strings.TrimSpace(req.CaseRef) == "" || strings.TrimSpace(req.RetryKey) == "" ||
		strings.TrimSpace(req.Destination) == "" || strings.TrimSpace(req.Action) == "" {
		return ErrInvalidTaskNotice
	}
	return nil
}

// CommitCaseTx writes the case and each required task notice through the
// caller's transaction. Replaying the same case commit under the same retry key
// returns the already-recorded notices instead of creating duplicates.
func (s *Service) CommitCaseTx(ctx context.Context, tx pgx.Tx, cmd CaseCommand) (Case, error) {
	if tx == nil {
		return Case{}, fmt.Errorf("commit clearance case: transaction unavailable")
	}
	if err := validateCaseCommand(cmd); err != nil {
		return Case{}, err
	}
	now := cmd.At
	if now.IsZero() {
		now = s.clock.Now()
	}
	return s.commitCaseTx(ctx, tx, cmd, now.UTC())
}

func validateCaseCommand(cmd CaseCommand) error {
	if strings.TrimSpace(cmd.Reference) == "" || strings.TrimSpace(cmd.RetryKey) == "" {
		return ErrInvalidTaskNotice
	}
	for _, task := range cmd.Tasks {
		if strings.TrimSpace(task.Destination) == "" || strings.TrimSpace(task.Action) == "" {
			return ErrInvalidTaskNotice
		}
	}
	return nil
}

func (s *Service) commitCaseTx(ctx context.Context, tx pgx.Tx, cmd CaseCommand, now time.Time) (Case, error) {
	tag, err := tx.Exec(ctx,
		`INSERT INTO clearance_case (reference, retry_key, state, revision, created_at, updated_at)
		 VALUES ($1, $2, 'open', 1, $3, $3)
		 ON CONFLICT (reference) DO NOTHING`,
		cmd.Reference, cmd.RetryKey, now,
	)
	if err != nil {
		return Case{}, fmt.Errorf("insert clearance case: %w", err)
	}
	if tag.RowsAffected() == 1 {
		if err := audit.RecordClearanceCreation(ctx, tx, cmd.Reference, now); err != nil {
			return Case{}, err
		}
	}
	row, err := loadCase(ctx, tx, cmd.Reference)
	if err != nil {
		return Case{}, err
	}
	tasks := make([]TaskNotice, 0, len(cmd.Tasks))
	for _, task := range cmd.Tasks {
		detail := task.TaskDetail
		if detail.At.IsZero() {
			detail.At = now
		}
		notice, _, err := s.enqueueTaskTx(ctx, tx, EnqueueRequest{
			TaskDetail: detail,
			CaseRef:    cmd.Reference, RetryKey: cmd.RetryKey,
			Destination: task.Destination, Action: task.Action,
		})
		if err != nil {
			return Case{}, err
		}
		tasks = append(tasks, notice)
	}
	return Case{
		Reference: row.Reference,
		RetryKey:  row.RetryKey,
		State:     row.State,
		Revision:  row.Revision,
		Tasks:     tasks,
		CreatedAt: row.CreatedAt,
		UpdatedAt: row.UpdatedAt,
	}, nil
}

// EnqueueTaskTx records a task notice through the caller's transaction. The
// unique idempotency key makes a retried enqueue return the existing notice
// rather than failing on the constraint.
func (s *Service) EnqueueTaskTx(ctx context.Context, tx pgx.Tx, req EnqueueRequest) (TaskNotice, bool, error) {
	if tx == nil {
		return TaskNotice{}, false, fmt.Errorf("enqueue task notice: transaction unavailable")
	}
	return s.enqueueTaskTx(ctx, tx, req)
}

func (s *Service) enqueueTaskTx(ctx context.Context, tx pgx.Tx, req EnqueueRequest) (TaskNotice, bool, error) {
	if err := validateEnqueue(req); err != nil {
		return TaskNotice{}, false, err
	}
	now := req.At
	if now.IsZero() {
		now = s.clock.Now()
	}
	now = now.UTC()
	deadline := req.Deadline
	if deadline.IsZero() {
		deadline = now.Add(time.Duration(s.taskSLADays()) * 24 * time.Hour)
	}
	subject := req.SubjectRef
	if subject == "" {
		subject = req.CaseRef
	}
	key := req.IdempotencyKey
	if key == "" {
		key = TaskIdempotencyKey(subject, req.RetryKey, req.Destination, req.Action)
	}
	notice, created, err := insertTaskNotice(ctx, tx, req, key, now, deadline.UTC())
	if err != nil {
		return TaskNotice{}, false, err
	}
	if created {
		state := AcknowledgementPending
		if req.EscalatedEventID != "" {
			state = EscalationEscalated
		}
		if err := audit.RecordTaskCreation(ctx, tx, notice.ID, state, req.CorrelationReference, now); err != nil {
			return TaskNotice{}, false, err
		}
	}
	if req.QueueOnly || req.EscalatedEventID != "" {
		return notice, created, nil
	}
	correlation := req.CorrelationReference
	if correlation == "" {
		correlation = req.OwnerNoticeEventID
	}
	if _, err := outbox.AppendTaskEvent(ctx, tx, outbox.TaskEvent{
		SchemaVersion:        outbox.TaskEventSchemaVersion,
		EventType:            req.EventType,
		TaskID:               notice.ID,
		Destination:          notice.Destination,
		IdempotencyKey:       notice.IdempotencyKey,
		OrderingKey:          TaskOrderingKey(subject),
		CorrelationReference: correlation,
		BasisReference:       req.BasisReference,
		Payload: outbox.TaskPayload{
			CaseReference:      subject,
			Action:             notice.Action,
			Deadline:           notice.Deadline,
			TaxType:            req.TaxType,
			Registration:       req.Registration,
			ReturnReference:    req.ReturnReference,
			OwnerNoticeEventID: req.OwnerNoticeEventID,
			RefundReference:    req.RefundReference,
		},
		Time: now,
	}); err != nil {
		return TaskNotice{}, false, fmt.Errorf("append task event: %w", err)
	}
	return notice, created, nil
}

// AcknowledgeNotice records acknowledgement once. Repeating it succeeds
// without changing the first timestamp, and acknowledging an already-escalated
// notice leaves the escalation intact.
func (s *Service) AcknowledgeNotice(ctx context.Context, noticeID int64) (TaskNotice, error) {
	if s.store == nil {
		return TaskNotice{}, fmt.Errorf("acknowledge task notice: store unavailable")
	}
	if noticeID <= 0 {
		return TaskNotice{}, ErrInvalidTaskNotice
	}
	now := s.clock.Now().UTC()
	var notice TaskNotice
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		var changed bool
		notice, changed, err = acknowledgeRow(ctx, tx, noticeID, now)
		if err != nil || !changed {
			return err
		}
		return audit.WriteState(ctx, tx, audit.StateChange{Target: fmt.Sprint(noticeID), Kind: "task_notice", Action: "task_acknowledged", Before: "pending", After: notice.AcknowledgementState, At: now})
	})
	if err != nil {
		return TaskNotice{}, err
	}
	s.logger.InfoContext(ctx, "task notice acknowledged",
		slog.Int64("notice_id", notice.ID),
		slog.String("case_ref", notice.CaseRef),
		slog.String("destination", notice.Destination))
	return notice, nil
}

// GetNotice reads one task notice by id.
func (s *Service) GetNotice(ctx context.Context, noticeID int64) (TaskNotice, error) {
	if s.store == nil {
		return TaskNotice{}, fmt.Errorf("load task notice: store unavailable")
	}
	if noticeID <= 0 {
		return TaskNotice{}, ErrInvalidTaskNotice
	}
	return selectTaskNotice(ctx, s.store, noticeID)
}
