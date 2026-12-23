// Package duplicate prevents exact identity collisions and persists review
// candidates for possible name matches and prior rejections. It provides
// transaction-scoped services for registration features; it has no HTTP
// handler of its own.
package duplicate

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
	"unicode"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Party kinds accepted in an identity key.
const (
	KindIndividual   = "individual"
	KindOrganisation = "organisation"
)

// CompanyDocumentKind is the key component used for an organisation's
// company number. Organisations have no identity document kind in the pack.
const CompanyDocumentKind = "company_number"

// Identity record states.
const (
	StatePending  = "pending"
	StateActive   = "active"
	StateArchived = "archived"
	StateRejected = "rejected"
	StateReleased = "released"
)

// Review candidate resolutions.
const (
	ResolutionOpen      = "open"
	ResolutionDistinct  = "distinct"
	ResolutionConfirmed = "confirmed"
)

// Review candidate criteria.
const (
	CriterionEmail            = "email_equal"
	CriterionPhone            = "phone_equal"
	CriterionExactIdentity    = "exact_identity"
	CriterionNameEqual        = "name_equal"
	CriterionNameSimilar      = "name_similar"
	CriterionPriorRejection   = "prior_rejection"
	CriterionBankReference    = "bank_reference_equal"
	CriterionLEI              = "lei_equal"
	WarningIncompleteIdentity = "incomplete_identity"
)

// Name match bands derived from the configured advisory and block thresholds.
const (
	MatchBandBelowAdvisory = "below_advisory"
	MatchBandAdvisory      = "advisory"
	MatchBandBlocking      = "blocking"
)

// History actions written by this slice.
const (
	HistoryActionReserved          = "identity_reserved"
	HistoryActionExchanged         = "identity_reservation_exchanged"
	HistoryActionConfirmed         = "party_identity_confirmed"
	HistoryActionArchived          = "party_identity_archived"
	HistoryActionRejected          = "identity_reservation_rejected"
	HistoryActionReleased          = "identity_reservation_released"
	HistoryActionReviewScreened    = "review_candidates_screened"
	HistoryActionCandidateResolved = "review_candidate_resolved"
)

// ErrDuplicateIdentity reports an exact identity collision without naming the
// candidate or party that holds the key.
var ErrDuplicateIdentity = domain.NewConflict(domain.ReasonDuplicateIdentity, "/identity", "identity key already in use")

// ErrIncompleteIdentity reports that a submission lacks a full identity key.
var ErrIncompleteIdentity = domain.NewError(domain.CodeInvalid, "identity key is incomplete")

// Subject is the identity and name information supplied by a caller. A
// partial draft may omit identity fields; a full key requires kind, issuer,
// document kind and number (or kind, issuer and company number for an
// organisation).
type Subject struct {
	Kind          string   `json:"kind,omitempty"`
	Issuer        string   `json:"issuer,omitempty"`
	DocumentKind  string   `json:"document_kind,omitempty"`
	Number        string   `json:"number,omitempty"`
	OfficialName  string   `json:"official_name,omitempty"`
	TradingName   string   `json:"trading_name,omitempty"`
	BirthDate     string   `json:"birth_date,omitempty"`
	Gender        string   `json:"gender,omitempty"`
	TradeNumber   string   `json:"trade_number,omitempty"`
	TradingNames  []string `json:"trading_names,omitempty"`
	Locality      string   `json:"locality,omitempty"`
	BankReference string   `json:"bank_reference,omitempty"`
	LEI           string   `json:"lei,omitempty"`
}

// Names carries the official name and optional alias used by the name rule.
type Names struct {
	OfficialName string
	TradingName  string
	TradingNames []string
}

// Key is a normalised full identity key. The key includes kind so a person's
// document and an organisation's company number never collide.
type Key struct {
	Kind         string `json:"kind"`
	Issuer       string `json:"issuer"`
	DocumentKind string `json:"document_kind"`
	Number       string `json:"number"`
}

// EntryResult reports the outcome of an entry comparison. A partial key is
// warned without reserving anything.
type EntryResult struct {
	Complete bool   `json:"complete"`
	Warning  string `json:"warning,omitempty"`
}

// Reservation is one stored identity record. Internal references and party
// references are never shown to applicants through a refusal.
type Reservation struct {
	Reference    string    `json:"reference"`
	Key          Key       `json:"key"`
	OfficialName string    `json:"official_name,omitempty"`
	TradingName  string    `json:"trading_name,omitempty"`
	BirthDate    string    `json:"birth_date,omitempty"`
	Gender       string    `json:"gender,omitempty"`
	TradeNumber  string    `json:"trade_number,omitempty"`
	TradingNames []string  `json:"trading_names,omitempty"`
	Locality     string    `json:"locality,omitempty"`
	Application  string    `json:"application"`
	Revision     int       `json:"revision"`
	Lineage      string    `json:"lineage"`
	Party        string    `json:"party,omitempty"`
	Office       string    `json:"office"`
	State        string    `json:"state"`
	PackVersion  string    `json:"pack_version"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// NameFieldScore is one field-level comparison shown side by side to a
// scoped reviewer for a possible name match.
type NameFieldScore struct {
	Highlight        string `json:"highlight,omitempty"`
	Field            string `json:"field"`
	ApplicationValue string `json:"application_value"`
	CandidateValue   string `json:"candidate_value"`
	Score            int    `json:"score"`
}

// ComparisonField describes an unscored identity field in the protected review.
type ComparisonField struct {
	Field            string `json:"field"`
	ApplicationValue string `json:"application_value"`
	CandidateValue   string `json:"candidate_value"`
	Highlight        string `json:"highlight"`
}

// Candidate is one persisted possible match for an application revision.
type Candidate struct {
	Comparison           []ComparisonField `json:"comparison,omitempty"`
	RegistrationStatus   string            `json:"registration_status,omitempty"`
	TaxpayerReference    string            `json:"taxpayer_reference,omitempty"`
	NextStep             string            `json:"next_step,omitempty"`
	Application          string            `json:"application"`
	Revision             int               `json:"revision"`
	CandidateReference   string            `json:"candidate_reference"`
	CandidateKind        string            `json:"candidate_kind"`
	CandidateApplication string            `json:"candidate_application"`
	Criterion            string            `json:"criterion"`
	Reason               string            `json:"reason"`
	Corroboration        []string          `json:"corroboration"`
	Score                int               `json:"score"`
	MatchBand            string            `json:"match_band"`
	FieldScores          []NameFieldScore  `json:"field_scores"`
	Office               string            `json:"office"`
	Resolution           string            `json:"resolution"`
	Reviewer             string            `json:"reviewer,omitempty"`
	ResolutionSignature  string            `json:"resolution_signature,omitempty"`
	ResolutionReason     string            `json:"resolution_reason,omitempty"`
	ResolvedAt           *time.Time        `json:"resolved_at,omitempty"`
	PackVersion          string            `json:"pack_version"`
	CreatedAt            time.Time         `json:"created_at"`
}

// permitsResolution restricts signed clearance to undecided candidates.
func (c Candidate) permitsResolution(next string) bool {
	transitions := map[string][]string{ResolutionOpen: {ResolutionDistinct, ResolutionConfirmed}}
	return slices.Contains(transitions[c.Resolution], next)
}

// Blocks reports whether an open or confirmed candidate prevents approval.
// Advisory candidates are comparisons only and never block the application.
func (c Candidate) Blocks() bool {
	return c.MatchBand == "" || c.MatchBand == MatchBandBlocking
}

// EntryCommand asks whether a supplied key collides at entry.
type EntryCommand struct {
	Application string
	Subject     Subject
	Actor       domain.PrincipalID
	Office      string
	RequestID   string
}

// ReservationCommand reserves an exact identity key inside a submission
// transaction. ExcludeParty is set for a verified same-party conversion or
// amendment so that party's own identity and proposals are ignored.
type ReservationCommand struct {
	Application  string
	Revision     int
	Lineage      string
	Party        string
	ExcludeParty string
	Subject      Subject
	Actor        domain.PrincipalID
	Office       string
	RequestID    string
}

// CheckCommand performs a final exact-key recheck.
type CheckCommand struct {
	Application  string
	Revision     int
	ExcludeParty string
	Subject      Subject
	Actor        domain.PrincipalID
	Office       string
	RequestID    string
}

// ScreeningCommand evaluates and persists review candidates for one revision.
type ScreeningCommand struct {
	Application     string
	Revision        int
	Lineage         string
	ExcludeParty    string
	SkipProfileKeys bool
	Subject         Subject
	Actor           domain.PrincipalID
	Office          string
	RequestID       string
}

// Screening is the candidate list persisted for an application revision.
type Screening struct {
	Application   string      `json:"application"`
	Revision      int         `json:"revision"`
	Candidates    []Candidate `json:"candidates"`
	NewCandidates int         `json:"new_candidates"`
}

// ResolveCommand records an independent checker resolution for one candidate.
type ResolveCommand struct {
	Subject            Subject
	Lineage            string
	ExcludeParty       string
	Application        string
	Revision           int
	CandidateReference string
	Resolution         string
	Reason             string
	Actor              auth.Principal
	Contributors       []domain.PrincipalID
	RequestID          string
}

// ApprovalCommand asks whether a revision may be approved. It reruns exact
// rechecking and candidate screening in the caller's transaction.
type ApprovalCommand struct {
	Application     string
	Revision        int
	Lineage         string
	ExcludeParty    string
	SkipProfileKeys bool
	Subject         Subject
	Actor           domain.PrincipalID
	Office          string
	RequestID       string
}

// ApprovalCheck is the result of the final approval gate.
type ApprovalCheck struct {
	Allowed       bool        `json:"allowed"`
	Held          bool        `json:"held"`
	Open          int         `json:"open"`
	Confirmed     int         `json:"confirmed"`
	NewCandidates int         `json:"new_candidates"`
	Candidates    []Candidate `json:"candidates"`
}

// PartyCommand confirms a pending reservation into an active party identity.
type PartyCommand struct {
	Application string
	Revision    int
	Party       string
	Actor       domain.PrincipalID
	Office      string
	RequestID   string
}

// TransitionCommand moves an existing identity record to a lifecycle state.
type TransitionCommand struct {
	Application string
	Party       string
	Revision    int
	Reason      string
	Actor       domain.PrincipalID
	Office      string
	RequestID   string
}

// NormalizeKey normalises a subject into a full identity key. The second
// result is false when the key is still partial; nil error is returned in
// that case so partial drafts warn without reserving. Unknown kinds or
// issuers and malformed numbers return domain.ErrInvalid.
func NormalizeKey(subject Subject, pack *countrypack.Pack) (Key, bool, error) {
	kind := strings.ToLower(strings.TrimSpace(subject.Kind))
	if kind == "" {
		return Key{}, false, nil
	}
	if kind != KindIndividual && kind != KindOrganisation {
		return Key{}, false, domain.ErrInvalid
	}
	issuer := strings.ToUpper(strings.TrimSpace(subject.Issuer))
	docKind := strings.ToLower(strings.TrimSpace(subject.DocumentKind))
	if kind == KindOrganisation && docKind == "" {
		docKind = CompanyDocumentKind
	}
	rawNumber := strings.TrimSpace(subject.Number)
	if issuer == "" || docKind == "" || rawNumber == "" {
		return Key{}, false, nil
	}
	number, err := normalizeIdentifier(subject.Number)
	if err != nil || number == "" {
		return Key{}, false, domain.ErrInvalid
	}
	if err := validateKeyIssuer(kind, issuer, docKind, pack); err != nil {
		return Key{}, false, err
	}
	return Key{Kind: kind, Issuer: issuer, DocumentKind: docKind, Number: number}, true, nil
}

func validateKeyIssuer(kind, issuer, docKind string, pack *countrypack.Pack) error {
	if pack == nil {
		return domain.ErrInvalid
	}
	if kind == KindOrganisation {
		if docKind != CompanyDocumentKind || !hasJurisdiction(pack, issuer) {
			return domain.ErrInvalid
		}
		return nil
	}
	for _, d := range pack.Identity.DocumentKinds {
		if d.Code != docKind {
			continue
		}
		for _, allowed := range d.Issuers {
			if allowed == issuer {
				return nil
			}
		}
		return domain.ErrInvalid
	}
	return domain.ErrInvalid
}

func hasJurisdiction(pack *countrypack.Pack, code string) bool {
	for _, j := range pack.Jurisdictions {
		if j.Code == code {
			return true
		}
	}
	return false
}

func normalizeIdentifier(s string) (string, error) {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == ' ' || r == '-':
		case r >= 'a' && r <= 'z':
			b.WriteRune(r - 'a' + 'A')
		case r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			b.WriteRune(r)
		default:
			return "", fmt.Errorf("invalid identifier character")
		}
	}
	return b.String(), nil
}

// NormalizeName applies the pack's Unicode compatibility normalisation, case
// folding, punctuation replacement and whitespace collapse.
func NormalizeName(s string) string {
	folded := cases.Fold().String(norm.NFKC.String(s))
	var b strings.Builder
	pendingSpace := false
	for _, r := range folded {
		if unicode.IsSpace(r) || unicode.IsPunct(r) {
			if b.Len() > 0 {
				pendingSpace = true
			}
			continue
		}
		if pendingSpace {
			b.WriteByte(' ')
			pendingSpace = false
		}
		b.WriteRune(r)
	}
	return b.String()
}

type namePair struct {
	left       string
	right      string
	leftLabel  string
	rightLabel string
	field      string
}

type nameValue struct{ field, label, value string }

func (n Names) values() []nameValue {
	values := []nameValue{{"official_name", "official name", NormalizeName(n.OfficialName)}, {"trading_name", "alias", NormalizeName(n.TradingName)}}
	for i, name := range n.TradingNames {
		values = append(values, nameValue{fmt.Sprintf("trading_names/%d", i), "alias", NormalizeName(name)})
	}
	return values
}

func namePairs(left, right Names) []namePair {
	a, b := left.values(), right.values()
	var pairs []namePair
	for _, l := range a {
		for _, r := range b {
			if l.value != "" && r.value != "" {
				pairs = append(pairs, namePair{l.value, r.value, l.label, "candidate " + r.label, l.field + ":" + r.field})
			}
		}
	}
	return pairs
}

func bothLongEnough(left, right string, minLength int) bool {
	return len([]rune(left)) >= minLength && len([]rune(right)) >= minLength
}

// NameMatchResult carries the deterministic comparison outcome for one name
// pair set, including every field score shown side by side during review.
type NameMatchResult struct {
	Criterion   string
	Reason      string
	Score       int
	Band        string
	FieldScores []NameFieldScore
	Matched     bool
}

// CompareNames applies the pack's similarity thresholds to the official names
// and any aliases. It returns the criterion and a safe reason when the names
// match.
func CompareNames(pack *countrypack.Pack, left, right Names) (string, string, bool) {
	result := ScoreNames(pack, left, right)
	return result.Criterion, result.Reason, result.Matched
}

// ScoreNames returns the deterministic similarity score for personal,
// registered and trading names. Exact equality always matches; otherwise the
// highest field similarity must reach the pack's advisory threshold.
func ScoreNames(pack *countrypack.Pack, left, right Names) NameMatchResult {
	return scoreNames(pack, left, right, nil)
}

// Only the strongest name pair contributes, regardless of how many aliases match.
func scoreNames(pack *countrypack.Pack, left, right Names, extra []NameFieldScore) NameMatchResult {
	advisory, blocking := nameThresholds(pack)
	var best namePair
	score := 0
	var fields []NameFieldScore
	for _, pair := range namePairs(left, right) {
		points := pair.points(pack)
		fields = append(fields, NameFieldScore{Field: pair.field, ApplicationValue: pair.left, CandidateValue: pair.right, Score: points})
		if points > score || pair.left == pair.right {
			score, best = points, pair
		}
	}
	for _, field := range extra {
		score = min(100, score+field.Score)
	}
	result := NameMatchResult{Score: score, Band: bandForScore(score, advisory, blocking), FieldScores: append(fields, extra...)}
	if score < advisory {
		return result
	}
	result.Matched = true
	result.Criterion = CriterionNameSimilar
	result.Reason = fmt.Sprintf("%s resembles %s with similarity score %d", best.leftLabel, best.rightLabel, score)
	if best.left == best.right {
		result.Criterion = CriterionNameEqual
		result.Reason = best.leftLabel + " equals " + best.rightLabel
	}
	return result
}

func (p namePair) points(pack *countrypack.Pack) int {
	if p.left == p.right {
		return 100
	}
	if pack == nil || !bothLongEnough(p.left, p.right, pack.NameComparison.MinLengthForEdit) {
		return 0
	}
	rules := pack.Similarity
	score := (jaroWinklerScore(p.left, p.right)*rules.SimilarityWeight + 50) / 100
	if score < rules.PhoneticWeight && sameSound(p.left, p.right) {
		return rules.PhoneticWeight
	}
	return score
}

func nameThresholds(pack *countrypack.Pack) (advisory, blocking int) {
	if pack == nil {
		return 100, 100
	}
	advisory = pack.NameComparison.AdvisoryThreshold
	blocking = pack.NameComparison.BlockThreshold
	if advisory <= 0 || blocking <= 0 || advisory >= blocking {
		return 100, 100
	}
	return advisory, blocking
}

func bandForScore(score, advisory, blocking int) string {
	switch {
	case score >= blocking:
		return MatchBandBlocking
	case score >= advisory:
		return MatchBandAdvisory
	default:
		return MatchBandBelowAdvisory
	}
}

func jaroWinklerScore(left, right string) int {
	a := []rune(left)
	b := []rune(right)
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	matches, transpositions, ok := jaroMatches(a, b)
	if !ok {
		return 0
	}
	jaro := (float64(matches)/float64(len(a)) +
		float64(matches)/float64(len(b)) +
		(float64(matches)-float64(transpositions)/2)/float64(matches)) / 3
	winkler := jaro
	if jaro > 0.7 {
		winkler = jaro + 0.1*float64(prefixLength(a, b))*(1-jaro)
	}
	return int(math.Round(winkler * 100))
}

func jaroMatches(a, b []rune) (matched, transpositions int, found bool) {
	window := max(len(a), len(b))/2 - 1
	if window < 0 {
		window = 0
	}
	usedA := make([]bool, len(a))
	usedB := make([]bool, len(b))
	matched = countMatchingRunes(a, b, window, usedA, usedB)
	if matched == 0 {
		return 0, 0, false
	}
	matchedB := matchedRunes(b, usedB, matched)
	return matched, countTranspositions(a, matchedB, usedA), true
}

func countMatchingRunes(a, b []rune, window int, usedA, usedB []bool) int {
	matched := 0
	for i := range a {
		for j := max(i-window, 0); j < min(i+window+1, len(b)); j++ {
			if usedB[j] || a[i] != b[j] {
				continue
			}
			usedA[i], usedB[j] = true, true
			matched++
			break
		}
	}
	return matched
}

func matchedRunes(b []rune, usedB []bool, matched int) []rune {
	out := make([]rune, 0, matched)
	for j := range b {
		if usedB[j] {
			out = append(out, b[j])
		}
	}
	return out
}

func countTranspositions(a, matchedB []rune, usedA []bool) int {
	index := 0
	transpositions := 0
	for i := range a {
		if !usedA[i] {
			continue
		}
		if a[i] != matchedB[index] {
			transpositions++
		}
		index++
	}
	return transpositions
}

func prefixLength(a, b []rune) int {
	prefix := 0
	for prefix < min(4, len(a), len(b)) && a[prefix] == b[prefix] {
		prefix++
	}
	return prefix
}

// NormalizeBankReference trims and normalises a bank reference token to the
// canonical uppercase form used for exact duplicate screening.
func NormalizeBankReference(s string) string {
	return normalizeScreeningKey(s)
}

// NormalizeLEI trims and normalises a Legal Entity Identifier to the canonical
// uppercase form used for exact duplicate screening.
func NormalizeLEI(s string) string {
	return normalizeScreeningKey(s)
}

func normalizeScreeningKey(s string) string {
	normalized, err := normalizeIdentifier(strings.TrimSpace(s))
	if err != nil {
		return ""
	}
	return normalized
}

func corroboration(subject Subject, rec Reservation) []string {
	out := make([]string, 0, 2)
	if strings.TrimSpace(subject.BirthDate) != "" &&
		strings.TrimSpace(subject.BirthDate) == strings.TrimSpace(rec.BirthDate) {
		out = append(out, "birth_date")
	}
	if strings.TrimSpace(subject.Locality) != "" &&
		strings.EqualFold(strings.TrimSpace(subject.Locality), strings.TrimSpace(rec.Locality)) {
		out = append(out, "locality")
	}
	return out
}
