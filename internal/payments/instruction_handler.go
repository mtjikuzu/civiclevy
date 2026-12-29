package payments

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

// InstructionsPath is the collection of logged Payments instructions.
const InstructionsPath = "/api/v1/payment-instructions"

// NewInstructionHandler exposes the read of Payments instructions by state.
func NewInstructionHandler(db *Store, c clock.Clock) http.Handler {
	mux := httproute.NewMux()
	access := httproute.Access{
		Roles: paymentJobRoles, Ownership: accessNone, Office: accessNone, RequiresPrincipal: true,
		Description: "Payments staff may inspect instruction answers across the module.",
	}
	reader := instructionReader{db: db, clock: c}
	mux.Handle(InstructionsPath, reader.handle, httproute.GET(access))
	mux.HandleUnattended("/", func(w http.ResponseWriter, r *http.Request) {
		api.WriteErrorProblem(w, r, domain.ErrNotFound)
	})
	return mux
}

type instructionReader struct {
	db    *Store
	clock clock.Clock
}

func (s instructionReader) handle(w http.ResponseWriter, r *http.Request) {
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
	state := strings.TrimSpace(r.URL.Query().Get(instructionStateField))
	if !validInstructionState(state) {
		api.WriteProblem(w, r, api.Problem{
			Status: http.StatusUnprocessableEntity, Instance: api.RequestID(ctx),
			Errors: []api.FieldError{{
				Pointer: "/state", Reason: "invalid",
				Detail: "State must be sent, answered or refused.",
			}},
		})
		return
	}
	items, err := s.read(ctx, principal, api.RequestID(ctx), state)
	if err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(items)
}

func validInstructionState(state string) bool {
	return state == "" || state == InstructionStateSent ||
		state == InstructionStateAnswered || state == InstructionStateRefused
}

func (s instructionReader) read(ctx context.Context, p auth.Principal, requestID, state string,
) ([]Instruction, error) {
	if s.db == nil || s.clock == nil {
		return nil, domain.ErrUnavailable
	}
	writer := audit.NewWriter(s.clock)
	event := audit.Event{
		Actor: p.ID, Office: string(p.Office), Channel: audit.ChannelStaff,
		Purpose: audit.PurposeReadProgress, Correlation: requestID,
		TargetKind: instructionTargetKind, Target: instructionTargetKind,
	}
	allowed := mayReadPaymentJobs(p)
	var items []Instruction
	err := s.db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if !allowed {
			event.Reason = string(domain.ReasonRoleMissing)
			return writer.RecordReadDenied(ctx, tx, event)
		}
		loaded, err := readInstructions(ctx, tx, state)
		if err != nil {
			return err
		}
		items = loaded
		return writer.RecordRead(ctx, tx, event)
	})
	if err != nil {
		return nil, err
	}
	if !allowed {
		return nil, domain.NewForbidden(domain.ReasonRoleMissing, "/roles", "A Payments role is required.")
	}
	return items, nil
}
