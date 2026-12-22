package party

import (
	"bytes"
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/protected"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func TestContactStorageUsesConfiguredKeyAcrossSavepoints(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	url := storetest.URL(t)
	st, err := store.New(ctx, url, store.WithProfileKey(protected.ProfileKey([]byte("synthetic configured material"))))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	email, phone := "  USER@example.test ", "00 1234 (5678)"
	profile := Profile{Contact: &Contact{Email: &email, Phone: &phone}}
	var encoded []byte
	err = st.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		nested, err := tx.Begin(ctx)
		if err != nil {
			return err
		}
		encoded, err = profile.DatabaseJSON(nested)
		if err != nil {
			return err
		}
		return nested.Commit(ctx)
	})
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(encoded, []byte("example.test")) || bytes.Contains(encoded, []byte("12345678")) {
		t.Fatal("plaintext in snapshot")
	}
	var restored Profile
	if err := DecodeProfile(st, encoded, &restored); err != nil {
		t.Fatal(err)
	}
	if *restored.Contact.Email != "user@example.test" || *restored.Contact.Phone != "+12345678" {
		t.Fatal("round trip failed")
	}
	other, err := store.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if err := DecodeProfile(other, encoded, &restored); err == nil {
		t.Fatal("opened with default key")
	}
	if _, err := profile.DatabaseJSON(nil); err == nil {
		t.Fatal("missing key accepted")
	}
}

func TestContactIndexesSeparateKindsAndKeys(t *testing.T) {
	t.Parallel()
	a := protected.ProfileKey([]byte("example-a"))
	b := protected.ProfileKey([]byte("example-b"))
	if a.BlindIndex("email", "same") == a.BlindIndex("phone", "same") || a.BlindIndex("email", "same") == b.BlindIndex("email", "same") {
		t.Fatal("index not bound to channel and key")
	}
}

func TestBackfillLegacyDraftPreservesUnrelatedFieldsAndIsIdempotent(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	d := createDraft(t, s, tokenOwner, "individual", "full", validIndividual())
	if _, err := s.store.Exec(t.Context(), `UPDATE party_application_version SET profile=(profile-'channels')||'{"contact":{"email":" User@Example.Test ","language":"en"},"extra":true}'::jsonb WHERE application=$1`, d.Reference); err != nil {
		t.Fatal(err)
	}
	var before string
	for range 2 {
		if err := BackfillContacts(t.Context(), s.store); err != nil {
			t.Fatal(err)
		}
		current := scalarString(t, s.store, `SELECT profile::text FROM party_application_version WHERE application=$1 AND profile->>'extra'='true' AND NOT(profile->'contact' ? 'email')`, d.Reference)
		if before != "" && current != before {
			t.Fatal("rewrote sealed draft")
		}
		var p Profile
		if err := DecodeProfile(s.store, []byte(current), &p); err != nil || *p.Contact.Email != "user@example.test" || *p.Contact.Language != "en" {
			t.Fatalf("backfill: %v", err)
		}
		before = current
	}
}
