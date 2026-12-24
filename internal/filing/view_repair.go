package filing

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
)

// ViewRepairJob is the claimed background job name for rebuilding a stale
// registration view from the registry snapshot.
const ViewRepairJob = "filing_view_repair"

// ViewRepairStatus describes one repair attempt.
type ViewRepairStatus string

const (
	// ViewRepairRestored means the view is ready from the snapshot.
	ViewRepairRestored ViewRepairStatus = "restored"
	// ViewRepairStale means the snapshot was missing or older than the view,
	// so the view stayed stale.
	ViewRepairStale ViewRepairStatus = "stale"
	// ViewRepairBootstrapping means a missing view was stored with missing
	// evidence and is still waiting for facts.
	ViewRepairBootstrapping ViewRepairStatus = "bootstrapping"
	// ViewRepairUnchanged means the view was no longer stale.
	ViewRepairUnchanged ViewRepairStatus = "unchanged"
	// ViewRepairSkipped means the job window was already claimed or complete.
	ViewRepairSkipped ViewRepairStatus = "skipped"
)

// ViewRepairResult is the outcome of repairing one registration view.
type ViewRepairResult struct {
	RegistrationReference string
	Status                ViewRepairStatus
}

// ViewRepairStore is the Filing store capability the repairer reads and
// updates views through.
type ViewRepairStore interface {
	ViewQueryer
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	WithTx(ctx context.Context, fn func(context.Context, pgx.Tx) error) error
}

// RepairJobKey names one claimed repair window.
type RepairJobKey struct {
	Job, Scope string
	Window     time.Time
}

// RepairJobLease is a claimed repair job window.
type RepairJobLease interface {
	Run(ctx context.Context, work func(context.Context) error) error
}

// RepairJobClaimer claims repair job windows through the shared job mechanism.
type RepairJobClaimer interface {
	Claim(ctx context.Context, key RepairJobKey, cutoff time.Time) (RepairJobLease, error)
}

// ViewRepairer rebuilds stale registration views from published snapshots.
// Each repair claims its job window before doing work.
type ViewRepairer struct {
	views  ViewRepairStore
	jobs   RepairJobClaimer
	reader SnapshotReader
	clock  clock.Clock
}

// NewViewRepairer builds a view repairer.
func NewViewRepairer(views ViewRepairStore, jobs RepairJobClaimer, reader SnapshotReader, c clock.Clock) *ViewRepairer {
	if c == nil {
		c = clock.RealClock{}
	}
	return &ViewRepairer{views: views, jobs: jobs, reader: reader, clock: c}
}

// Name implements the scheduler's daily job contract.
func (r *ViewRepairer) Name() string { return ViewRepairJob }

// RunDaily implements the scheduler's daily job contract and repairs every
// stale registration view.
func (r *ViewRepairer) RunDaily(ctx context.Context, _ string) error {
	_, err := r.RepairStaleViews(ctx)
	return err
}

// RepairStaleViews repairs every stale registration view in one daily job
// window, ordered by registration reference.
func (r *ViewRepairer) RepairStaleViews(ctx context.Context) ([]ViewRepairResult, error) {
	if err := r.ready(); err != nil {
		return nil, err
	}
	now := r.clock.Now().UTC()
	window := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	rows, err := r.views.Query(ctx,
		`SELECT registration_reference FROM registration_view
		 WHERE view_state = $1 ORDER BY registration_reference`, ViewStale)
	if err != nil {
		return nil, fmt.Errorf("list stale registration views: %w", err)
	}
	var refs []string
	for rows.Next() {
		var ref string
		if err := rows.Scan(&ref); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan stale registration view: %w", err)
		}
		refs = append(refs, ref)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("iterate stale registration views: %w", err)
	}
	rows.Close()
	results := make([]ViewRepairResult, 0, len(refs))
	var errs []error
	for _, ref := range refs {
		result, err := r.repairWithWindow(ctx, ref, window)
		if err != nil {
			errs = append(errs, fmt.Errorf("repair registration view %s: %w", ref, err))
			continue
		}
		results = append(results, result)
	}
	return results, errors.Join(errs...)
}

// RepairRegistration runs the claimed repair job on demand for one
// registration. It also rebuilds a registration whose view was never built.
func (r *ViewRepairer) RepairRegistration(ctx context.Context, ref string) (ViewRepairResult, error) {
	result := ViewRepairResult{RegistrationReference: ref}
	if err := r.ready(); err != nil {
		return result, err
	}
	if ref == "" {
		return result, errors.New("filing view repair requires a registration reference")
	}
	now := r.clock.Now().UTC()
	return r.repairWithWindow(ctx, ref, now.Truncate(time.Microsecond))
}

func (r *ViewRepairer) ready() error {
	if r == nil || r.views == nil || r.jobs == nil {
		return errors.New("filing view repairer unavailable")
	}
	if r.reader == nil {
		return errors.New("filing view repairer snapshot reader unavailable")
	}
	return nil
}

func (r *ViewRepairer) repairWithWindow(ctx context.Context, ref string, window time.Time) (ViewRepairResult, error) {
	result := ViewRepairResult{RegistrationReference: ref}
	now := r.clock.Now().UTC()
	lease, err := r.jobs.Claim(ctx,
		RepairJobKey{Job: ViewRepairJob, Scope: ref, Window: window}, now)
	if err != nil {
		return result, err
	}
	if lease == nil {
		result.Status = ViewRepairSkipped
		return result, nil
	}
	err = lease.Run(ctx, func(ctx context.Context) error {
		status, err := r.repair(ctx, ref)
		if err != nil {
			return err
		}
		result.Status = status
		return nil
	})
	if err != nil {
		return result, err
	}
	return result, nil
}

func (r *ViewRepairer) repair(ctx context.Context, ref string) (ViewRepairStatus, error) {
	existing, found, err := LoadRegistrationView(ctx, r.views, ref)
	if err != nil {
		return "", err
	}
	if found && existing.ViewState != ViewStale {
		return ViewRepairUnchanged, nil
	}
	snap, err := r.reader.RegistrationSnapshot(ctx, ref)
	if err != nil {
		return "", fmt.Errorf("read registration snapshot for %s: %w", ref, err)
	}
	if snap.RegistrationReference == "" {
		snap.RegistrationReference = ref
	}
	if snap.RegistrationReference != ref {
		return "", fmt.Errorf("registration snapshot for %s named %s", ref, snap.RegistrationReference)
	}
	now := r.clock.Now().UTC()
	cutoff := snapshotCutoff(snap, now)
	status := ViewRepairStale
	err = r.views.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		locked, lockedFound, err := loadRegistrationViewForUpdate(ctx, tx, ref)
		if err != nil {
			return err
		}
		status, err = applyRepairSnapshot(ctx, tx, snap, locked, lockedFound, now, cutoff)
		return err
	})
	if err != nil {
		return "", err
	}
	return status, nil
}

func applyRepairSnapshot(ctx context.Context, tx pgx.Tx, snap Snapshot,
	locked RegistrationView, lockedFound bool, now, cutoff time.Time,
) (ViewRepairStatus, error) {
	if lockedFound && locked.ViewState != ViewStale {
		return ViewRepairUnchanged, nil
	}
	if snap.Eligibility == SnapshotMissingEvidence || snap.Facts == nil {
		if lockedFound {
			return ViewRepairStale, nil
		}
		if err := saveBootstrappingView(ctx, tx, snap.RegistrationReference, snap, cutoff); err != nil {
			return "", err
		}
		return ViewRepairBootstrapping, nil
	}
	view := viewFromSnapshot(snap.RegistrationReference, snap, cutoff)
	if lockedFound && viewIsOlderThan(view, locked) {
		return ViewRepairStale, nil
	}
	if err := saveReadyView(ctx, tx, view, snapshotFacts(view, snap, "", now, cutoff), now); err != nil {
		return "", err
	}
	return ViewRepairRestored, nil
}
