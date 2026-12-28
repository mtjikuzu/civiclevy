package duplicate

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

var fixedInstant = time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

func newTestService(t *testing.T) (*Service, *store.Store, *countrypack.Pack) {
	t.Helper()
	return newTestServiceWith(t, nil)
}

func newTestServiceWith(t *testing.T, mutate func(*countrypack.Pack)) (*Service, *store.Store, *countrypack.Pack) {
	t.Helper()
	c := clock.NewFixedClock(fixedInstant)
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	if mutate != nil {
		copyPack := *pack
		mutate(&copyPack)
		pack = &copyPack
	}
	st := storetest.NewRegistryAdmin(t)
	svc := NewService(st, pack, nil, c)
	return svc, st, pack
}

func individualSubject(number, official string) Subject {
	return Subject{
		Kind:         KindIndividual,
		Issuer:       "HOME",
		DocumentKind: "card",
		Number:       number,
		OfficialName: official,
		BirthDate:    "1980-01-01",
		Locality:     "Town",
	}
}

func organisationSubject(number, official, alias string) Subject {
	return Subject{
		Kind:         KindOrganisation,
		Issuer:       "HOME",
		Number:       number,
		OfficialName: official,
		TradingName:  alias,
		Locality:     "Town",
	}
}

func passportSubject(issuer, number, official string) Subject {
	return Subject{
		Kind:         KindIndividual,
		Issuer:       issuer,
		DocumentKind: "passport",
		Number:       number,
		OfficialName: official,
	}
}

func reservationCommand(application string, revision int, subject Subject) ReservationCommand {
	return ReservationCommand{
		Application: application,
		Revision:    revision,
		Subject:     subject,
		Actor:       domain.PrincipalID("principal-maker"),
		Office:      "A",
		RequestID:   "req-" + application,
	}
}

func screeningCommand(application string, revision int, subject Subject) ScreeningCommand {
	return ScreeningCommand{
		Application: application,
		Revision:    revision,
		Subject:     subject,
		Actor:       domain.PrincipalID("principal-service"),
		Office:      "A",
		RequestID:   "req-screen-" + application,
	}
}

func approvalCommand(application string, revision int, subject Subject) ApprovalCommand {
	return ApprovalCommand{
		Application: application,
		Revision:    revision,
		Subject:     subject,
		Actor:       domain.PrincipalID("principal-service"),
		Office:      "A",
		RequestID:   "req-approve-" + application,
	}
}

func scalarInt(t *testing.T, s *store.Store, query string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := s.QueryRow(t.Context(), query, args...).Scan(&n); err != nil {
		t.Fatalf("scalarInt %q: %v", query, err)
	}
	return n
}

func scalarString(t *testing.T, s *store.Store, query string, args ...any) string {
	t.Helper()
	var value string
	if err := s.QueryRow(t.Context(), query, args...).Scan(&value); err != nil {
		t.Fatalf("scalarString %q: %v", query, err)
	}
	return value
}

func withTx(t *testing.T, st *store.Store, fn func(context.Context, pgx.Tx) error) error {
	t.Helper()
	return st.WithTx(t.Context(), fn)
}

func assertReservationEqual(t *testing.T, want, got Reservation) {
	t.Helper()
	if want.Reference != got.Reference || want.Key != got.Key ||
		want.OfficialName != got.OfficialName || want.TradingName != got.TradingName ||
		want.BirthDate != got.BirthDate || want.Locality != got.Locality ||
		want.Application != got.Application || want.Revision != got.Revision ||
		want.Lineage != got.Lineage || want.Party != got.Party || want.Office != got.Office ||
		want.State != got.State || want.PackVersion != got.PackVersion ||
		!want.CreatedAt.Equal(got.CreatedAt) || !want.UpdatedAt.Equal(got.UpdatedAt) {
		t.Fatalf("reservation mismatch: got %+v, want %+v", got, want)
	}
}

func freshReservation(t *testing.T, st *store.Store, application string) Reservation {
	t.Helper()
	var r Reservation
	err := st.QueryRow(t.Context(),
		`SELECT `+reservationColumns+` FROM identity_record WHERE application = $1 ORDER BY updated_at DESC, reference LIMIT 1`,
		application,
	).Scan(
		&r.Reference, &r.Key.Kind, &r.Key.Issuer, &r.Key.DocumentKind, &r.Key.Number,
		&r.OfficialName, &r.TradingName, &r.BirthDate, &r.Locality, &r.Application,
		&r.Revision, &r.Lineage, &r.Party, &r.Office, &r.State, &r.PackVersion,
		&r.CreatedAt, &r.UpdatedAt, &r.Gender, &r.TradeNumber, &r.TradingNames,
	)
	if err != nil {
		t.Fatalf("fresh read identity record %q: %v", application, err)
	}
	return r
}

func freshCandidate(t *testing.T, st *store.Store, application string, revision int, reference string) Candidate {
	t.Helper()
	var c Candidate
	var resolvedAt *time.Time
	var fieldScoresJSON []byte
	err := st.QueryRow(t.Context(),
		`SELECT `+candidateColumns+` FROM review_candidate
		 WHERE application = $1 AND revision = $2 AND candidate_reference = $3`,
		application, revision, reference,
	).Scan(
		&c.Application, &c.Revision, &c.CandidateReference, &c.CandidateKind,
		&c.CandidateApplication, &c.Criterion, &c.Reason, &c.Corroboration,
		&c.Score, &c.MatchBand, &fieldScoresJSON,
		&c.Office, &c.Resolution, &c.Reviewer, &c.ResolutionReason, &c.ResolutionSignature,
		&resolvedAt, &c.PackVersion, &c.CreatedAt,
	)
	if err != nil {
		t.Fatalf("fresh read review candidate %q: %v", reference, err)
	}
	if err := json.Unmarshal(fieldScoresJSON, &c.FieldScores); err != nil {
		t.Fatalf("fresh decode candidate field scores %q: %v", reference, err)
	}
	c.ResolvedAt = resolvedAt
	return c
}
