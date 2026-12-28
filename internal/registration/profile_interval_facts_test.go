package registration

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/protected"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

type failingProfileChangeDB struct{ store.DBTX }

func (failingProfileChangeDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, errors.New("write failed")
}

func TestProfileIntervalChangeStorageErrors(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	input := profileIntervalRecordInput{
		Party: "party-x", Revision: 1, Application: "app-x", EffectiveDate: "2026-12-15",
	}
	rows := []profileEffectiveChangeRow{{fieldPath: "/profile/family_name", before: []byte("a"), after: []byte("b")}}
	at := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	if err := insertProfileEffectiveChanges(ctx, failingProfileChangeDB{}, input, at, rows); err == nil {
		t.Fatal("insertProfileEffectiveChanges on failing store = nil, want error")
	}
	if err := insertProfileEffectiveChanges(ctx, nil, input, at, nil); err != nil {
		t.Fatalf("insertProfileEffectiveChanges with no rows = %v, want nil", err)
	}
	svc := &Service{}
	if _, _, err := svc.sealProfileEffectiveChange(fieldDifference{
		FieldPath: "/profile/family_name", Before: []byte("a"), After: []byte("b"),
	}); err == nil {
		t.Fatal("sealProfileEffectiveChange without a key = nil, want error")
	}
}

// ProfileFieldFact is one indexed protected field change as the tests read
// it back from storage. Production only writes these rows, sealed, as part of
// recording a profile revision, and exposes the effective profile through the
// taxpayer history route. Values redact themselves when formatted or logged.
type ProfileFieldFact struct {
	Party         string          `json:"party"`
	Revision      int             `json:"revision"`
	FieldPath     string          `json:"field_path"`
	EffectiveDate string          `json:"effective_date"`
	RecordedAt    time.Time       `json:"recorded_at"`
	Application   string          `json:"application,omitempty"`
	ChangeSet     string          `json:"change_set,omitempty"`
	Before        protected.Value `json:"before"`
	After         protected.Value `json:"after"`
}

func (f ProfileFieldFact) safeText() string {
	return "ProfileFieldFact{party:" + f.Party + ", revision:" + fmt.Sprintf("%d", f.Revision) +
		", field_path:" + f.FieldPath + ", effective_date:" + f.EffectiveDate +
		", recorded_at:" + f.RecordedAt.In(time.UTC).Format(time.RFC3339) +
		", before:" + redactedFieldChange + ", after:" + redactedFieldChange + "}"
}

// String returns a redacted representation.
func (f ProfileFieldFact) String() string {
	return f.safeText()
}

// Format redacts protected values for every fmt verb.
func (f ProfileFieldFact) Format(state fmt.State, _ rune) {
	_, _ = io.WriteString(state, f.safeText())
}

// GoString returns a redacted Go-syntax representation for %#v.
func (f ProfileFieldFact) GoString() string {
	return f.safeText()
}

// LogValue redacts protected values for slog.
func (f ProfileFieldFact) LogValue() slog.Value {
	return slog.StringValue(f.safeText())
}

// profileChangeFacts reads every stored profile field change visible for the
// effective date and recording cutoff and opens the sealed values. A zero
// cutoff considers every recorded fact.
func profileChangeFacts(t *testing.T, s *testServer, partyRef, effectiveDate string,
	cutoff time.Time) []ProfileFieldFact {
	t.Helper()
	rows, err := s.store.Query(t.Context(),
		`SELECT party, revision, field_path, to_char(effective_date, 'YYYY-MM-DD'),
		        recorded_at, application, change_set, before_ciphertext, after_ciphertext
		 FROM profile_effective_change
		 WHERE party = $1
		   AND effective_date <= $2::date
		   AND ($3::timestamptz IS NULL OR recorded_at <= $3)
		 ORDER BY field_path, recorded_at DESC, effective_date DESC, revision DESC`,
		partyRef, effectiveDate, profileCutoffArg(cutoff))
	if err != nil {
		t.Fatalf("query profile change facts: %v", err)
	}
	defer rows.Close()
	facts := make([]ProfileFieldFact, 0)
	for rows.Next() {
		var fact ProfileFieldFact
		var beforeCipher, afterCipher []byte
		if err := rows.Scan(&fact.Party, &fact.Revision, &fact.FieldPath, &fact.EffectiveDate,
			&fact.RecordedAt, &fact.Application, &fact.ChangeSet, &beforeCipher, &afterCipher); err != nil {
			t.Fatalf("scan profile change fact: %v", err)
		}
		fact.RecordedAt = fact.RecordedAt.UTC()
		before, err := s.svc.protectedKey.Open(beforeCipher)
		if err != nil {
			t.Fatalf("open before value for %s: %v", fact.FieldPath, err)
		}
		after, err := s.svc.protectedKey.Open(afterCipher)
		if err != nil {
			t.Fatalf("open after value for %s: %v", fact.FieldPath, err)
		}
		fact.Before, fact.After = protected.NewValue(before), protected.NewValue(after)
		facts = append(facts, fact)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate profile change facts: %v", err)
	}
	return facts
}
