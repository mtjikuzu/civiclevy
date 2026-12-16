package duplicate

import (
	"errors"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestNormalizeKeyNormalisesSpacingCaseAndIssuers(t *testing.T) {
	t.Parallel()
	_ = t.Context()
	c := clock.NewFixedClock(fixedInstant)
	pack, err := countrypack.Default(c)
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	cases := []struct {
		name         string
		subject      Subject
		pack         *countrypack.Pack
		wantKey      Key
		wantComplete bool
		wantErr      error
	}{
		{
			name:         "individual normalises spacing and case",
			subject:      Subject{Kind: " INDIVIDUAL ", Issuer: " home ", DocumentKind: " CARD ", Number: " 000 000-001 "},
			pack:         pack,
			wantKey:      Key{Kind: KindIndividual, Issuer: "HOME", DocumentKind: "card", Number: "000000001"},
			wantComplete: true,
		},
		{
			name:         "organisation defaults document kind",
			subject:      Subject{Kind: KindOrganisation, Issuer: "home", Number: "00 001-234"},
			pack:         pack,
			wantKey:      Key{Kind: KindOrganisation, Issuer: "HOME", DocumentKind: CompanyDocumentKind, Number: "00001234"},
			wantComplete: true,
		},
		{
			name:         "passport outside home issuer",
			subject:      passportSubject("away", "ab 123-456", "Ada"),
			pack:         pack,
			wantKey:      Key{Kind: KindIndividual, Issuer: "AWAY", DocumentKind: "passport", Number: "AB123456"},
			wantComplete: true,
		},
		{
			name:         "partial draft is incomplete",
			subject:      Subject{Kind: KindIndividual, Issuer: "HOME", DocumentKind: "card", Number: "   "},
			pack:         pack,
			wantComplete: false,
		},
		{
			name:         "empty kind is incomplete",
			subject:      Subject{Number: "000000001"},
			pack:         pack,
			wantComplete: false,
		},
		{
			name:    "invalid kind",
			subject: Subject{Kind: "trust", Issuer: "HOME", Number: "1"},
			pack:    pack,
			wantErr: domain.ErrInvalid,
		},
		{
			name:    "invalid number character",
			subject: Subject{Kind: KindIndividual, Issuer: "HOME", DocumentKind: "card", Number: "000/001"},
			pack:    pack,
			wantErr: domain.ErrInvalid,
		},
		{
			name:    "unknown document kind",
			subject: Subject{Kind: KindIndividual, Issuer: "HOME", DocumentKind: "licence", Number: "000000001"},
			pack:    pack,
			wantErr: domain.ErrInvalid,
		},
		{
			name:    "issuer not authorised for document kind",
			subject: Subject{Kind: KindIndividual, Issuer: "AWAY", DocumentKind: "card", Number: "000000001"},
			pack:    pack,
			wantErr: domain.ErrInvalid,
		},
		{
			name:    "organisation unknown issuer",
			subject: Subject{Kind: KindOrganisation, Issuer: "NOPE", Number: "00001234"},
			pack:    pack,
			wantErr: domain.ErrInvalid,
		},
		{
			name:    "organisation unexpected document kind",
			subject: Subject{Kind: KindOrganisation, Issuer: "HOME", DocumentKind: "card", Number: "00001234"},
			pack:    pack,
			wantErr: domain.ErrInvalid,
		},
		{
			name:    "nil pack rejects complete key",
			subject: Subject{Kind: KindOrganisation, Issuer: "HOME", Number: "00001234"},
			pack:    nil,
			wantErr: domain.ErrInvalid,
		},
	}
	for _, tc := range cases {
		key, complete, keyErr := NormalizeKey(tc.subject, tc.pack)
		if !errors.Is(keyErr, tc.wantErr) {
			t.Fatalf("%s: error = %v, want %v", tc.name, keyErr, tc.wantErr)
		}
		if complete != tc.wantComplete {
			t.Fatalf("%s: complete = %v, want %v", tc.name, complete, tc.wantComplete)
		}
		if complete && key != tc.wantKey {
			t.Fatalf("%s: key = %+v, want %+v", tc.name, key, tc.wantKey)
		}
	}
}

func TestNameRuleNormalisationAndThresholds(t *testing.T) {
	t.Parallel()
	_ = t.Context()
	c := clock.NewFixedClock(fixedInstant)
	pack, err := countrypack.Default(c)
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	if got := NormalizeName("  Example,  HOLDINGS--Ltd! "); got != "example holdings ltd" {
		t.Fatalf("NormalizeName punctuation = %q", got)
	}
	if got := NormalizeName("ＡＢＣ　Straße"); got != "abc strasse" {
		t.Fatalf("NormalizeName compatibility = %q", got)
	}
	if got := NormalizeName("---"); got != "" {
		t.Fatalf("NormalizeName punctuation only = %q", got)
	}
	cases := []struct {
		name          string
		pack          *countrypack.Pack
		left          Names
		right         Names
		wantCriterion string
		wantMatched   bool
		wantReason    string
	}{
		{
			name:          "equal after punctuation and case fold",
			pack:          pack,
			left:          Names{OfficialName: "Example, Holdings Ltd!"},
			right:         Names{OfficialName: " example holdings ltd "},
			wantCriterion: CriterionNameEqual,
			wantMatched:   true,
			wantReason:    "official name equals candidate official name",
		},
		{
			name:          "single substitution in long name",
			pack:          pack,
			left:          Names{OfficialName: "Katherine Johnson"},
			right:         Names{OfficialName: "Katharine Johnson"},
			wantCriterion: CriterionNameSingleEdit,
			wantMatched:   true,
		},
		{
			name:          "single insertion in long name",
			pack:          pack,
			left:          Names{OfficialName: "Katherine"},
			right:         Names{OfficialName: "Katherinne"},
			wantCriterion: CriterionNameSingleEdit,
			wantMatched:   true,
		},
		{
			name:          "single deletion in long name",
			pack:          pack,
			left:          Names{OfficialName: "Katherine"},
			right:         Names{OfficialName: "Katherin"},
			wantCriterion: CriterionNameSingleEdit,
			wantMatched:   true,
		},
		{
			name:        "two edits do not qualify",
			pack:        pack,
			left:        Names{OfficialName: "Katherine Johnson"},
			right:       Names{OfficialName: "Kathoxine Johnson"},
			wantMatched: false,
		},
		{
			name:        "one edit in short name does not qualify",
			pack:        pack,
			left:        Names{OfficialName: "Ada"},
			right:       Names{OfficialName: "Aba"},
			wantMatched: false,
		},
		{
			name:          "short names require equality",
			pack:          pack,
			left:          Names{OfficialName: "Ada"},
			right:         Names{OfficialName: "ada!"},
			wantCriterion: CriterionNameEqual,
			wantMatched:   true,
		},
		{
			name:          "exactly five characters allows one edit",
			pack:          pack,
			left:          Names{OfficialName: "Adaaa"},
			right:         Names{OfficialName: "Adaba"},
			wantCriterion: CriterionNameSingleEdit,
			wantMatched:   true,
		},
		{
			name:          "alias matches candidate official name",
			pack:          pack,
			left:          Names{OfficialName: "Different", TradingName: "Katherine"},
			right:         Names{OfficialName: "KATHERINE"},
			wantCriterion: CriterionNameEqual,
			wantMatched:   true,
			wantReason:    "alias equals candidate official name",
		},
		{
			name:          "alias single edit matches candidate alias",
			pack:          pack,
			left:          Names{OfficialName: "Alpha", TradingName: "Exco Tradin"},
			right:         Names{OfficialName: "Omega", TradingName: "Exco Trading"},
			wantCriterion: CriterionNameSingleEdit,
			wantMatched:   true,
			wantReason:    "alias differs by one edit from candidate alias",
		},
		{
			name:          "official single edit matches candidate alias",
			pack:          pack,
			left:          Names{OfficialName: "Exco Tradin"},
			right:         Names{TradingName: "Exco Trading"},
			wantCriterion: CriterionNameSingleEdit,
			wantMatched:   true,
			wantReason:    "official name differs by one edit from candidate alias",
		},
		{
			name:        "different names do not match",
			pack:        pack,
			left:        Names{OfficialName: "Alpha"},
			right:       Names{OfficialName: "Omega"},
			wantMatched: false,
		},
		{
			name:          "nil pack falls back to zero threshold",
			pack:          nil,
			left:          Names{OfficialName: "Ada"},
			right:         Names{OfficialName: "Aba"},
			wantCriterion: CriterionNameSingleEdit,
			wantMatched:   true,
		},
		{
			name:        "configured threshold suppresses single edit",
			pack:        &countrypack.Pack{NameComparison: countrypack.NameComparison{MinLengthForEdit: 8}},
			left:        Names{OfficialName: "Helena"},
			right:       Names{OfficialName: "Helina"},
			wantMatched: false,
		},
	}
	for _, tc := range cases {
		criterion, reason, matched := CompareNames(tc.pack, tc.left, tc.right)
		if matched != tc.wantMatched {
			t.Fatalf("%s: matched = %v, want %v (criterion %q reason %q)", tc.name, matched, tc.wantMatched, criterion, reason)
		}
		if criterion != tc.wantCriterion {
			t.Fatalf("%s: criterion = %q, want %q", tc.name, criterion, tc.wantCriterion)
		}
		if tc.wantReason != "" && reason != tc.wantReason {
			t.Fatalf("%s: reason = %q, want %q", tc.name, reason, tc.wantReason)
		}
	}
}

func TestCorroborationRecordsOnlyEqualValues(t *testing.T) {
	t.Parallel()
	_ = t.Context()
	rec := Reservation{BirthDate: "1980-01-01", Locality: "Town"}
	if got := corroboration(Subject{BirthDate: "1980-01-01", Locality: " town "}, rec); strings.Join(got, ",") != "birth_date,locality" {
		t.Fatalf("corroboration equal = %v", got)
	}
	if got := corroboration(Subject{BirthDate: "1990-01-01", Locality: "City"}, rec); len(got) != 0 {
		t.Fatalf("corroboration different = %v", got)
	}
	if got := corroboration(Subject{}, rec); len(got) != 0 {
		t.Fatalf("corroboration empty = %v", got)
	}
}
