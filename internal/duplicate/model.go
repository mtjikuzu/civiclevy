// Package duplicate prevents exact identity collisions and persists review
// candidates for possible name matches and prior rejections. It provides
// transaction-scoped services for registration features; it has no HTTP
// handler of its own.
package duplicate

import (
	"fmt"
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
	CriterionNameEqual        = "name_equal"
	CriterionNameSingleEdit   = "name_single_edit"
	CriterionPriorRejection   = "prior_rejection"
	CriterionBankReference    = "bank_reference_equal"
	CriterionLEI              = "lei_equal"
	WarningIncompleteIdentity = "incomplete_identity"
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
var ErrDuplicateIdentity = domain.NewError(domain.CodeConflict, "identity key already in use")

// ErrIncompleteIdentity reports that a submission lacks a full identity key.
var ErrIncompleteIdentity = domain.NewError(domain.CodeInvalid, "identity key is incomplete")

// Subject is the identity and name information supplied by a caller. A
// partial draft may omit identity fields; a full key requires kind, issuer,
// document kind and number (or kind, issuer and company number for an
// organisation).
type Subject struct {
	Kind          string `json:"kind,omitempty"`
	Issuer        string `json:"issuer,omitempty"`
	DocumentKind  string `json:"document_kind,omitempty"`
	Number        string `json:"number,omitempty"`
	OfficialName  string `json:"official_name,omitempty"`
	TradingName   string `json:"trading_name,omitempty"`
	BirthDate     string `json:"birth_date,omitempty"`
	Locality      string `json:"locality,omitempty"`
	BankReference string `json:"bank_reference,omitempty"`
	LEI           string `json:"lei,omitempty"`
}

// Names carries the official name and optional alias used by the name rule.
type Names struct {
	OfficialName string
	TradingName  string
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

// Candidate is one persisted possible match for an application revision.
type Candidate struct {
	Application          string     `json:"application"`
	Revision             int        `json:"revision"`
	CandidateReference   string     `json:"candidate_reference"`
	CandidateKind        string     `json:"candidate_kind"`
	CandidateApplication string     `json:"candidate_application"`
	Criterion            string     `json:"criterion"`
	Reason               string     `json:"reason"`
	Corroboration        []string   `json:"corroboration"`
	Office               string     `json:"office"`
	Resolution           string     `json:"resolution"`
	Reviewer             string     `json:"reviewer,omitempty"`
	ResolutionReason     string     `json:"resolution_reason,omitempty"`
	ResolvedAt           *time.Time `json:"resolved_at,omitempty"`
	PackVersion          string     `json:"pack_version"`
	CreatedAt            time.Time  `json:"created_at"`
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

// CompareNames applies the pack's name rule to the official names and any
// aliases. It returns the criterion and a safe reason when the names match.
func CompareNames(pack *countrypack.Pack, left, right Names) (string, string, bool) {
	minLength := 0
	if pack != nil {
		minLength = pack.NameComparison.MinLengthForEdit
	}
	pairs := namePairs(left, right)
	singleEditReason := ""
	for _, pair := range pairs {
		if pair.left == "" || pair.right == "" {
			continue
		}
		if pair.left == pair.right {
			return CriterionNameEqual, pair.leftLabel + " equals " + pair.rightLabel, true
		}
		if singleEditReason == "" && bothLongEnough(pair.left, pair.right, minLength) &&
			withinOneEdit([]rune(pair.left), []rune(pair.right)) {
			singleEditReason = pair.leftLabel + " differs by one edit from " + pair.rightLabel
		}
	}
	if singleEditReason != "" {
		return CriterionNameSingleEdit, singleEditReason, true
	}
	return "", "", false
}

type namePair struct {
	left       string
	right      string
	leftLabel  string
	rightLabel string
}

func namePairs(left, right Names) []namePair {
	lo := NormalizeName(left.OfficialName)
	la := NormalizeName(left.TradingName)
	ro := NormalizeName(right.OfficialName)
	ra := NormalizeName(right.TradingName)
	return []namePair{
		{left: lo, right: ro, leftLabel: "official name", rightLabel: "candidate official name"},
		{left: lo, right: ra, leftLabel: "official name", rightLabel: "candidate alias"},
		{left: la, right: ro, leftLabel: "alias", rightLabel: "candidate official name"},
		{left: la, right: ra, leftLabel: "alias", rightLabel: "candidate alias"},
	}
}

func bothLongEnough(left, right string, minLength int) bool {
	return len([]rune(left)) >= minLength && len([]rune(right)) >= minLength
}

func withinOneEdit(left, right []rune) bool {
	switch {
	case len(left) == len(right):
		return oneSubstitution(left, right)
	case len(left)+1 == len(right):
		return oneInsertion(left, right)
	case len(right)+1 == len(left):
		return oneInsertion(right, left)
	default:
		return false
	}
}

func oneSubstitution(left, right []rune) bool {
	differences := 0
	for i := range left {
		if left[i] != right[i] {
			differences++
		}
		if differences > 1 {
			return false
		}
	}
	return differences == 1
}

func oneInsertion(shorter, longer []rune) bool {
	shortIndex := 0
	longIndex := 0
	skipped := false
	for shortIndex < len(shorter) && longIndex < len(longer) {
		if shorter[shortIndex] == longer[longIndex] {
			shortIndex++
			longIndex++
			continue
		}
		if skipped {
			return false
		}
		skipped = true
		longIndex++
	}
	return true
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
