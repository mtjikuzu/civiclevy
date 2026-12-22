package party

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/micro"
)

func TestFieldOfficerAndSignedEnvelope(t *testing.T) {
	t.Parallel()
	pack, err := countrypack.Default(clock.NewFixedClock(fixedInstant))
	if err != nil {
		t.Fatal(err)
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	svc := &Service{pack: pack, fieldKeys: map[string][]byte{"maker": pub}}
	actor := auth.Principal{ID: "maker", Office: "A", Offices: []auth.Office{"A"}, Roles: []auth.Role{auth.RoleMaker}}
	for _, tc := range []struct {
		name   string
		change func(*auth.Principal, *micro.Packet)
		want   error
	}{
		{"matching", func(*auth.Principal, *micro.Packet) {}, nil},
		{"other officer", func(_ *auth.Principal, p *micro.Packet) { p.Officer = "other" }, domain.ErrForbidden},
		{"other office", func(_ *auth.Principal, p *micro.Packet) { p.Office = "B" }, domain.ErrForbidden},
		{"scope revoked", func(a *auth.Principal, _ *micro.Packet) { a.Offices = nil }, domain.ErrForbidden},
		{"applicant", func(a *auth.Principal, _ *micro.Packet) { a.Roles = []auth.Role{auth.RoleApplicant} }, domain.ErrForbidden},
		{"unregistered", func(a *auth.Principal, _ *micro.Packet) { a.ID = "unknown" }, domain.ErrForbidden},
		{"changed replay key", func(_ *auth.Principal, p *micro.Packet) { p.ID = "other" }, invalidPacket("invalid_packet")},
	} {
		a := actor
		p := micro.Packet{ID: "one", Officer: "maker", Office: "A"}
		tc.change(&a, &p)
		raw, _ := json.Marshal(p)
		_, err := svc.verifyPacket(a, append(ed25519.Sign(priv, raw), raw...), "one")
		if errors.Is(tc.want, domain.ErrForbidden) || tc.want == nil {
			if !errors.Is(err, tc.want) {
				t.Fatalf("%s: %v", tc.name, err)
			}
		} else if !errors.As(err, new(*ValidationError)) {
			t.Fatalf("%s: %v", tc.name, err)
		}
	}
}

func TestFieldPacketSchema(t *testing.T) {
	t.Parallel()
	pack, err := countrypack.Default(clock.NewFixedClock(fixedInstant))
	if err != nil {
		t.Fatal(err)
	}
	svc := &Service{pack: pack}
	for _, tc := range []struct {
		name   string
		change func(*micro.Packet)
		reason string
	}{
		{"old form", func(p *micro.Packet) { p.Edition = "expired" }, "stale_schema"},
		{"future capture", func(p *micro.Packet) { p.Captured = fixedInstant.Add(time.Hour) }, "invalid_packet"},
		{"no profile", func(p *micro.Packet) { delete(p.Draft, "profile") }, "invalid_packet"},
		{"missing identity", func(p *micro.Packet) { delete(p.Draft["profile"].(map[string]any), "identity") }, "invalid_packet"},
		{"override", func(p *micro.Packet) { p.Draft["owner"] = "other" }, "invalid_packet"},
		{"wrong type", func(p *micro.Packet) { p.Draft["profile"].(map[string]any)[micro.EmployeeCount] = "many" }, "invalid_packet"},
	} {
		p := micro.Packet{Draft: micro.NewDraft(), Edition: pack.Edition, Captured: fixedInstant}
		profile := p.Draft["profile"].(map[string]any)
		for _, f := range micro.Fields(pack) {
			f.Target(profile)[f.Key] = "value"
		}
		profile[micro.EmployeeCount] = 0
		tc.change(&p)
		_, err := svc.fieldDraft(auth.Principal{}, p, "ref", fixedInstant)
		var validation *ValidationError
		if !errors.As(err, &validation) || validation.Issues[0].Reason != tc.reason {
			t.Fatalf("%s: %v", tc.name, err)
		}
	}
}

func TestFieldKeyConfiguration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		config string
		valid  bool
	}{{"", true}, {"{", false}, {`{"officer":"YQ=="}`, false}} {
		if err := new(Service).SetFieldKeys(tc.config); (err == nil) != tc.valid {
			t.Fatal(tc.config, err)
		}
	}
}

func TestFieldPacketClaimRollsBackAndConflictingDeliveryPreservesCapture(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	const officer = "principal-maker-a"
	if err = s.svc.SetFieldKeys(mustJSON(t, map[string][]byte{officer: pub})); err != nil {
		t.Fatal(err)
	}
	p := micro.Packet{ID: rand.Text(), Officer: officer, Office: "A", Captured: fixedInstant, Draft: micro.NewDraft()}
	profile := p.Draft["profile"].(map[string]any)
	answers := validIndividual()
	for _, f := range micro.Fields(s.svc.pack) {
		f.Target(profile)[f.Key] = f.Target(answers)[f.Key]
	}
	current := s.svc.pack.Edition
	for _, step := range []struct {
		name, edition, given string
		status               int
		count                int64
	}{
		{"stale form", "expired", "Ada", 422, 0},
		{"current form", current, "Ada", 200, 1},
		{"changed content", current, "Other", 409, 1},
		{"original replay", current, "Ada", 200, 1},
	} {
		t.Log(step.name)
		p.Edition = step.edition
		profile["given_names"] = step.given
		raw := []byte(mustJSON(t, p))
		body := mustJSON(t, map[string][]byte{"signed": append(ed25519.Sign(priv, raw), raw...)})
		rec := s.request(t, tokenMakerA, "POST", fieldPath, body, p.ID)
		assertStatus(t, rec, step.status)
		if n := scalarInt(t, s.store, "SELECT count(*) FROM field_packet"); n != step.count {
			t.Fatalf("packet claims = %d", n)
		}
		if n := scalarInt(t, s.store, "SELECT count(*) FROM party_application_version WHERE profile->>'given_names'='Ada' AND revision=1"); n != step.count {
			t.Fatalf("original revisions = %d", n)
		}
	}
}
