package party

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/jackc/pgx/v5"
	"golang.org/x/text/cases"

	"github.com/mtjikuzu/civiclevy/internal/store"
)

func normalizeContact(c *Contact) {
	if c.Email != nil {
		v := cases.Fold().String(strings.TrimSpace(*c.Email))
		c.Email = &v
	}
	if c.Phone != nil {
		v := strings.NewReplacer(" ", "", "-", "", "(", "", ")", "").Replace(strings.TrimSpace(*c.Phone))
		if strings.HasPrefix(v, "00") {
			v = "+" + v[2:]
		}
		c.Phone = &v
	}
}

type contactSnapshot struct {
	Cipher []byte `json:"cipher"`
	Email  string `json:"email,omitempty"`
	Phone  string `json:"phone,omitempty"`
}

type contactValues struct {
	Email *string `json:"email,omitempty"`
	Phone *string `json:"phone,omitempty"`
}

type databaseProfile struct {
	profileSnapshot
	Channels *contactSnapshot `json:"channels,omitempty"`
}

// DatabaseJSON seals the primary channels only at the persistence boundary.
// In-memory diffs continue comparing actual values, independent of random nonces.
func (p Profile) DatabaseJSON(db store.DBTX) ([]byte, error) {
	if p.Contact == nil || (p.Contact.Phone == nil && p.Contact.Email == nil) {
		return p.StoredJSON()
	}
	c := *p.Contact
	normalizeContact(&c)
	key := store.ProfileKey(db)
	raw, err := json.Marshal(contactValues{c.Email, c.Phone})
	if err != nil {
		return nil, err
	}
	cipher, err := key.Seal(raw)
	if err != nil {
		return nil, err
	}
	channels := &contactSnapshot{Cipher: cipher}
	if c.Email != nil {
		channels.Email = key.BlindIndex("email", *c.Email)
	}
	if c.Phone != nil {
		channels.Phone = key.BlindIndex("phone", *c.Phone)
	}
	c.Phone, c.Email = nil, nil
	p.Contact = &c
	return json.Marshal(databaseProfile{profileSnapshot{p.eidHash, storedProfile(p), p.OwnershipCipher}, channels})
}

// DecodeProfile opens a persisted profile for the authorized service path.
func DecodeProfile(db store.DBTX, data []byte, p *Profile) error {
	var snapshot databaseProfile
	if err := json.Unmarshal(data, &snapshot); err != nil {
		return err
	}
	*p = Profile(snapshot.storedProfile)
	p.eidHash = snapshot.EIDHash
	p.OwnershipCipher = snapshot.Ownership
	if snapshot.Channels == nil {
		return nil
	}
	values, err := OpenChannels(db, snapshot.Channels.Cipher)
	if err != nil {
		return err
	}
	if p.Contact == nil {
		p.Contact = &Contact{}
	}
	p.Contact.Email, p.Contact.Phone = values.Email, values.Phone
	return nil
}

// OpenChannels opens a pair selected by a scoped contact report.
func OpenChannels(db store.DBTX, cipher []byte) (Contact, error) {
	raw, err := store.ProfileKey(db).Open(cipher)
	if err != nil {
		return Contact{}, err
	}
	var c Contact
	err = json.Unmarshal(raw, &c)
	return c, err
}

// BackfillContacts upgrades old snapshots with the runtime key, which must
// never appear in migration SQL. Preserve unrelated JSON fields verbatim.
func BackfillContacts(ctx context.Context, st *store.Store) error {
	return st.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		for _, table := range []struct{ read, write string }{
			{`SELECT application,revision,profile FROM party_application_version WHERE profile->'contact' ?| array['email','phone'] FOR UPDATE`, `UPDATE party_application_version SET profile=(profile #- '{contact,email}' #- '{contact,phone}') || jsonb_build_object('channels',$3::jsonb->'channels') WHERE application=$1 AND revision=$2`},
			{`SELECT party,revision,profile FROM party_profile_version WHERE profile->'contact' ?| array['email','phone'] FOR UPDATE`, `UPDATE party_profile_version SET profile=(profile #- '{contact,email}' #- '{contact,phone}') || jsonb_build_object('channels',$3::jsonb->'channels') WHERE party=$1 AND revision=$2`},
		} {
			if err := upgradeContacts(ctx, tx, table.read, table.write); err != nil {
				return err
			}
		}
		return nil
	})
}

func upgradeContacts(ctx context.Context, tx pgx.Tx, read, write string) error {
	rows, err := tx.Query(ctx, read)
	if err != nil {
		return err
	}
	type legacy struct {
		Ref      string
		Revision int
		Profile  []byte
	}
	snapshots, err := pgx.CollectRows(rows, pgx.RowToStructByPos[legacy])
	if err != nil {
		return err
	}
	for _, row := range snapshots {
		var p Profile
		if err := json.Unmarshal(row.Profile, &p); err != nil {
			return err
		}
		encoded, err := p.DatabaseJSON(tx)
		if err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, write, row.Ref, row.Revision, encoded); err != nil {
			return err
		}
	}
	return nil
}
