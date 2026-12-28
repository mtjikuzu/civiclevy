package duplicate

import (
	"errors"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

func TestNormalizeKeyNormalisesSpacingCaseAndIssuers(t *testing.T) {
	t.Parallel()
	_ = t.Context()
	c := clock.NewFixedClock(fixedInstant)
	pack, err := testpack.Default(c)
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
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	assertNameNormalisation(t)
	cases := nameRuleCases(pack)
	for _, tc := range cases {
		assertNameRuleCase(t, tc)
	}
}

func assertNameNormalisation(t *testing.T) {
	t.Helper()
	if got := NormalizeName("  Example,  HOLDINGS--Ltd! "); got != "example holdings ltd" {
		t.Fatalf("NormalizeName punctuation = %q", got)
	}
	if got := NormalizeName("ＡＢＣ　Straße"); got != "abc strasse" {
		t.Fatalf("NormalizeName compatibility = %q", got)
	}
	if got := NormalizeName("---"); got != "" {
		t.Fatalf("NormalizeName punctuation only = %q", got)
	}
}

type nameRuleCase struct {
	name          string
	pack          *countrypack.Pack
	left          Names
	right         Names
	wantCriterion string
	wantMatched   bool
	wantReason    string
	wantBand      string
	wantScoreMin  int
	wantScoreMax  int
}

func assertNameRuleCase(t *testing.T, tc nameRuleCase) {
	t.Helper()
	result := ScoreNames(tc.pack, tc.left, tc.right)
	if result.Matched != tc.wantMatched {
		t.Fatalf("%s: matched = %v, want %v (criterion %q reason %q score %d)", tc.name, result.Matched, tc.wantMatched, result.Criterion, result.Reason, result.Score)
	}
	if result.Criterion != tc.wantCriterion {
		t.Fatalf("%s: criterion = %q, want %q", tc.name, result.Criterion, tc.wantCriterion)
	}
	if tc.wantReason != "" && result.Reason != tc.wantReason {
		t.Fatalf("%s: reason = %q, want %q", tc.name, result.Reason, tc.wantReason)
	}
	if tc.wantBand != "" && result.Band != tc.wantBand {
		t.Fatalf("%s: band = %q, want %q (score %d)", tc.name, result.Band, tc.wantBand, result.Score)
	}
	if result.Score < tc.wantScoreMin || result.Score > tc.wantScoreMax {
		t.Fatalf("%s: score = %d, want %d..%d", tc.name, result.Score, tc.wantScoreMin, tc.wantScoreMax)
	}
	criterion, reason, matched := CompareNames(tc.pack, tc.left, tc.right)
	if criterion != result.Criterion || reason != result.Reason || matched != result.Matched {
		t.Fatalf("%s: CompareNames = %q/%q/%v, want %+v", tc.name, criterion, reason, matched, result)
	}
}

func nameRuleCases(pack *countrypack.Pack) []nameRuleCase {
	return []nameRuleCase{
		{
			name: "equal after punctuation and case fold", pack: pack,
			left: Names{OfficialName: "Example, Holdings Ltd!"}, right: Names{OfficialName: " example holdings ltd "},
			wantCriterion: CriterionNameEqual, wantMatched: true, wantScoreMin: 100, wantScoreMax: 100,
			wantReason: "official name equals candidate official name", wantBand: MatchBandBlocking,
		},
		{
			name: "single substitution in long name scores above block", pack: pack,
			left: Names{OfficialName: "Katherine Johnson"}, right: Names{OfficialName: "Katharine Johnson"},
			wantCriterion: CriterionNameSimilar, wantMatched: true, wantScoreMin: 95, wantScoreMax: 100, wantBand: MatchBandBlocking,
		},
		{
			name: "single insertion in long name scores above block", pack: pack,
			left: Names{OfficialName: "Katherine"}, right: Names{OfficialName: "Katherinne"},
			wantCriterion: CriterionNameSimilar, wantMatched: true, wantScoreMin: 95, wantScoreMax: 100, wantBand: MatchBandBlocking,
		},
		{
			name: "single deletion in long name scores above block", pack: pack,
			left: Names{OfficialName: "Katherine"}, right: Names{OfficialName: "Katherin"},
			wantCriterion: CriterionNameSimilar, wantMatched: true, wantScoreMin: 95, wantScoreMax: 100, wantBand: MatchBandBlocking,
		},
		{
			name: "two edits score advisory", pack: pack,
			left: Names{OfficialName: "Katherine Johnson"}, right: Names{OfficialName: "Kathoxine Johnson"},
			wantCriterion: CriterionNameSimilar, wantMatched: true, wantScoreMin: 80, wantScoreMax: 94, wantBand: MatchBandAdvisory,
		},
		{
			name: "one edit in short name below minimum does not qualify", pack: pack,
			left: Names{OfficialName: "Ada"}, right: Names{OfficialName: "Aba"},
			wantMatched: false, wantBand: MatchBandBelowAdvisory, wantScoreMax: 100,
		},
		{
			name: "short names require equality", pack: pack,
			left: Names{OfficialName: "Ada"}, right: Names{OfficialName: "ada!"},
			wantCriterion: CriterionNameEqual, wantMatched: true, wantScoreMin: 100, wantScoreMax: 100, wantBand: MatchBandBlocking,
		},
		{
			name: "five characters allows similarity", pack: pack,
			left: Names{OfficialName: "Adaaa"}, right: Names{OfficialName: "Adaba"},
			wantCriterion: CriterionNameSimilar, wantMatched: true, wantScoreMin: 80, wantScoreMax: 100,
		},
		{
			name: "alias matches candidate official name", pack: pack,
			left: Names{OfficialName: "Different", TradingName: "Katherine"}, right: Names{OfficialName: "KATHERINE"},
			wantCriterion: CriterionNameEqual, wantMatched: true, wantScoreMin: 100, wantScoreMax: 100,
			wantReason: "alias equals candidate official name", wantBand: MatchBandBlocking,
		},
		{
			name: "alias similarity matches candidate alias", pack: pack,
			left: Names{OfficialName: "Alpha", TradingName: "Exco Tradin"}, right: Names{OfficialName: "Omega", TradingName: "Exco Trading"},
			wantCriterion: CriterionNameSimilar, wantMatched: true, wantScoreMin: 95, wantScoreMax: 100, wantBand: MatchBandBlocking,
		},
		{
			name: "official similarity matches candidate alias", pack: pack,
			left: Names{OfficialName: "Exco Tradin"}, right: Names{TradingName: "Exco Trading"},
			wantCriterion: CriterionNameSimilar, wantMatched: true, wantScoreMin: 95, wantScoreMax: 100, wantBand: MatchBandBlocking,
		},
		{
			name: "different names below advisory do not match", pack: pack,
			left: Names{OfficialName: "Alpha"}, right: Names{OfficialName: "Omega"},
			wantMatched: false, wantBand: MatchBandBelowAdvisory, wantScoreMax: 100,
		},
		{
			name: "disjoint names score zero", pack: pack,
			left: Names{OfficialName: "aaaaa"}, right: Names{OfficialName: "bbbbb"},
			wantMatched: false, wantBand: MatchBandBelowAdvisory, wantScoreMin: 0, wantScoreMax: 0,
		},
		{
			name: "empty names score zero", pack: pack,
			left: Names{OfficialName: "    "}, right: Names{OfficialName: "Example"},
			wantMatched: false, wantBand: MatchBandBelowAdvisory, wantScoreMin: 0, wantScoreMax: 0,
		},
		{
			name: "nil pack falls back to exact equality", pack: nil,
			left: Names{OfficialName: "Ada"}, right: Names{OfficialName: "Aba"},
			wantMatched: false, wantBand: MatchBandBelowAdvisory, wantScoreMax: 100,
		},
		{
			name: "configured threshold suppresses similarity",
			pack: &countrypack.Pack{NameComparison: countrypack.NameComparison{MinLengthForEdit: 8}},
			left: Names{OfficialName: "Helena"}, right: Names{OfficialName: "Helina"},
			wantMatched: false, wantBand: MatchBandBelowAdvisory,
		},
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
