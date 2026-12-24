package filing

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

// Assignment is the office and segment in force for a registration.
type Assignment struct {
	Office  string
	Segment string
}

// RegistrationAssignmentOn reads the assignment in force for a registration on
// day from Filing's dated assignment facts. A day before the earliest recorded
// fact uses that earliest fact, because the view was bootstrapped at a later
// day without rewriting history. When no dated fact exists yet, the current
// view row answers.
func RegistrationAssignmentOn(ctx context.Context, tx pgx.Tx, registrationReference, day string) (Assignment, error) {
	if !validDay(day) {
		return Assignment{}, fmt.Errorf("invalid assignment day %q", day)
	}
	assignment, err := assignmentFactOn(ctx, tx, registrationReference, day)
	if err == nil {
		return assignment, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return Assignment{}, err
	}
	assignment, err = earliestAssignmentFact(ctx, tx, registrationReference)
	if err == nil {
		return assignment, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return Assignment{}, err
	}
	return currentAssignment(ctx, tx, registrationReference)
}

func assignmentFactOn(ctx context.Context, tx pgx.Tx, ref, day string) (Assignment, error) {
	var out Assignment
	err := tx.QueryRow(ctx,
		`SELECT COALESCE(value->>'office', ''), COALESCE(value->>'segment', '')
		 FROM registration_view_fact
		 WHERE registration_reference = $1 AND kind = $2 AND effective_from <= $3
		 ORDER BY effective_from DESC, id DESC LIMIT 1`,
		ref, FactAssignment, day).Scan(&out.Office, &out.Segment)
	if err != nil {
		return Assignment{}, err
	}
	return out, nil
}

func earliestAssignmentFact(ctx context.Context, tx pgx.Tx, ref string) (Assignment, error) {
	var out Assignment
	err := tx.QueryRow(ctx,
		`SELECT COALESCE(value->>'office', ''), COALESCE(value->>'segment', '')
		 FROM registration_view_fact
		 WHERE registration_reference = $1 AND kind = $2
		 ORDER BY effective_from ASC, id ASC LIMIT 1`,
		ref, FactAssignment).Scan(&out.Office, &out.Segment)
	if err != nil {
		return Assignment{}, err
	}
	return out, nil
}

func currentAssignment(ctx context.Context, tx pgx.Tx, ref string) (Assignment, error) {
	var out Assignment
	err := tx.QueryRow(ctx,
		`SELECT office, segment FROM registration_view WHERE registration_reference = $1`,
		ref).Scan(&out.Office, &out.Segment)
	if err != nil {
		return Assignment{}, fmt.Errorf("read current assignment for %s: %w", ref, err)
	}
	return out, nil
}

// RegistrationSegmentOn returns the segment in force for a registration on
// day. Segment-keyed filing rules (escalation day, electronic filing) resolve
// their segment through this one lookup so a change applies from its day.
func RegistrationSegmentOn(ctx context.Context, tx pgx.Tx, registrationReference, day string) (string, error) {
	assignment, err := RegistrationAssignmentOn(ctx, tx, registrationReference, day)
	if err != nil {
		return "", err
	}
	return assignment.Segment, nil
}

// StaffScopeAllows reports whether the actor's active office and segment scope
// cover the registration assignment, matching the registry's staff scope rule.
func StaffScopeAllows(actor auth.Principal, assignment Assignment, pack *countrypack.Pack) bool {
	if actor.Office == "" || string(actor.Office) != assignment.Office || !actor.OfficeScoped(actor.Office) {
		return false
	}
	if pack == nil {
		return len(actor.Segments) == 0 || slices.Contains(actor.Segments, assignment.Segment)
	}
	return pack.CoversAssignment(assignment.Office, assignment.Segment, actor.Districts, actor.Segments)
}

// RequestOffices returns the offices that may see a request. A request keeps
// the office it was proposed in. While it is open, the subject registration's
// current office also sees it, so a transfer leaves the work visible to both
// offices until the request is decided.
func RequestOffices(proposedOffice, currentOffice string, open bool) []string {
	offices := make([]string, 0, 2)
	if proposedOffice != "" {
		offices = append(offices, proposedOffice)
	}
	if open && currentOffice != "" && currentOffice != proposedOffice {
		offices = append(offices, currentOffice)
	}
	return offices
}

// RequestInOfficeScope reports whether office may see a request under
// RequestOffices.
func RequestInOfficeScope(proposedOffice, currentOffice, office string, open bool) bool {
	return office != "" && slices.Contains(RequestOffices(proposedOffice, currentOffice, open), office)
}

// RequestDecidableBy reports whether office may decide a request. Only an open
// request can be decided, and either office that sees it may decide it.
func RequestDecidableBy(proposedOffice, currentOffice, office string, open bool) bool {
	return open && RequestInOfficeScope(proposedOffice, currentOffice, office, true)
}
