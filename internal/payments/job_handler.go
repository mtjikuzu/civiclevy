package payments

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

// JobsPath is the collection of Payments job runs.
const (
	JobsPath               = "/api/v1/payment-jobs"
	paymentJobTargetKind   = "payment_job"
	paymentJobTargetPrefix = "payment-job-"
)

var paymentJobRoles = []string{
	RolePaymentsOfficer, RoleRefundOfficer, RoleRefundApprover, RoleCashier,
	RoleTillSupervisor, RoleCustomsOfficer, RoleRefundOperator,
}

// NewJobHandler exposes the status read for Payments background job runs.
func NewJobHandler(db *Store, c clock.Clock) http.Handler {
	mux := httproute.NewMux()
	access := httproute.Access{
		Roles: paymentJobRoles, Ownership: accessNone, Office: accessNone, RequiresPrincipal: true,
		Description: "Payments staff may inspect job progress across the module.",
	}
	reader := paymentJobReader{db: db, clock: c}
	mux.Handle(JobsPath+"/{run}", reader.handle, httproute.GET(access))
	mux.HandleUnattended("/", func(w http.ResponseWriter, r *http.Request) {
		api.WriteErrorProblem(w, r, domain.ErrNotFound)
	})
	return mux
}

type paymentJobReader struct {
	db    *Store
	clock clock.Clock
}

func (s paymentJobReader) handle(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		api.WriteProblem(w, r, api.Problem{
			Status: http.StatusMethodNotAllowed, Title: http.StatusText(http.StatusMethodNotAllowed),
		})
		return
	}
	ctx := r.Context()
	principal, ok := auth.PrincipalFrom(ctx)
	if !ok {
		api.WriteErrorProblem(w, r, domain.ErrUnauthorized)
		return
	}
	id, err := strconv.ParseInt(r.PathValue("run"), 10, 64)
	if err != nil || id <= 0 {
		api.WriteErrorProblem(w, r, domain.ErrNotFound)
		return
	}
	run, err := s.read(ctx, principal, api.RequestID(ctx), id)
	if err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(run)
}

func (s paymentJobReader) read(ctx context.Context, p auth.Principal, requestID string,
	id int64,
) (JobRun, error) {
	if s.db == nil || s.clock == nil {
		return JobRun{}, domain.ErrUnavailable
	}
	writer := audit.NewWriter(s.clock)
	event := audit.Event{
		Actor: p.ID, Office: string(p.Office), Channel: audit.ChannelStaff,
		Purpose: audit.PurposeReadProgress, Correlation: requestID,
		TargetKind: paymentJobTargetKind, Target: paymentJobTargetKind,
	}
	allowed := mayReadPaymentJobs(p)
	var run JobRun
	err := s.db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if !allowed {
			event.Reason = string(domain.ReasonRoleMissing)
			return writer.RecordReadDenied(ctx, tx, event)
		}
		loaded, err := readJobRun(ctx, tx, id, s.clock.Now().UTC())
		if err != nil {
			return err
		}
		event.Target = paymentJobTargetPrefix + strconv.FormatInt(id, 10)
		run = loaded
		return writer.RecordRead(ctx, tx, event)
	})
	if err != nil {
		return JobRun{}, err
	}
	if !allowed {
		return JobRun{}, domain.NewForbidden(domain.ReasonRoleMissing, "/roles", "A Payments role is required.")
	}
	return run, nil
}

func mayReadPaymentJobs(p auth.Principal) bool {
	for _, role := range paymentJobRoles {
		if p.HasRole(auth.Role(role)) {
			return true
		}
	}
	return false
}
