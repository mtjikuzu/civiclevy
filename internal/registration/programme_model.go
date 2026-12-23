package registration

import (
	"slices"
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

const (
	programmePurpose  = "programme_application"
	programmeReviewed = "reviewed"
	programmePrefix   = "programme:"
	programmeLocked   = string(party.StateProgramme)
)

type programmeSubmission struct {
	Revision  *int     `json:"revision"`
	Programme string   `json:"programme"`
	Checklist []string `json:"checklist"`
}

type programmeReview struct {
	Revision *int   `json:"revision"`
	Decision string `json:"decision"`
	Reason   string `json:"reason,omitempty"`
}

type programmeApplication struct {
	Reference     string            `json:"reference"`
	Programme     string            `json:"programme"`
	Checklist     []string          `json:"checklist"`
	Digests       map[string]string `json:"evidence"`
	Revision      int               `json:"revision"`
	State         string            `json:"state"`
	Reason        string            `json:"reason,omitempty"`
	Accreditation string            `json:"accreditation,omitempty"`
	ApprovedOn    string            `json:"approved_on,omitempty"`
	ValidThrough  string            `json:"valid_through,omitempty"`

	reviewer, approver                        domain.PrincipalID
	taxpayer, party, office, segment, edition string
	evidenceRevision                          int
}

func (a *programmeApplication) transition(next string, revision *int) error {
	var issues issueList
	rev := parseRevisionValue(revision, &issues)
	if len(issues) > 0 {
		return validationError(issues)
	}
	moves := map[string][]string{
		"":                {StateSubmitted},
		StateReturned:     {StateSubmitted},
		StateSubmitted:    {StateReturned, programmeReviewed},
		programmeReviewed: {StateApproved},
	}
	if !slices.Contains(moves[a.State], next) {
		return domain.NewConflict(domain.ReasonProgrammeStateRefused, pointerState, "programme application state does not allow this action")
	}
	expected := a.Revision
	if next == StateSubmitted {
		expected = a.evidenceRevision
	}
	if rev != expected {
		return domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, "programme application revision does not match")
	}
	a.State = next
	a.Revision++
	return nil
}

func (r programmeReview) nextState() (string, error) {
	switch r.Decision {
	case "pass":
		return programmeReviewed, nil
	case "refer":
		if strings.TrimSpace(r.Reason) == "" {
			return "", validationError(issueList{{Pointer: "/reason", Reason: reasonMissing, Detail: "Give a reason for referral."}})
		}
		return StateReturned, nil
	default:
		return "", validationError(issueList{{Pointer: "/decision", Reason: reasonInvalidValue, Detail: "Expected pass or refer."}})
	}
}

func (a *programmeApplication) checkProofs(rule countrypack.ProgrammePolicy, verified map[string]string) error {
	var issues issueList
	for _, item := range rule.Checklist {
		if !slices.Contains(a.Checklist, item) {
			issues.add("/checklist/"+item, reasonMissing, "Complete this check.")
		}
	}
	if len(a.Checklist) != len(rule.Checklist) {
		issues.add("/checklist", reasonInvalidValue, "Supply each required check exactly once.")
	}
	proofs := make(map[string]string, len(rule.Evidence))
	for _, slot := range rule.Evidence {
		digest := verified[slot]
		if digest == "" || a.Digests != nil && digest != a.Digests[slot] {
			issues.add("/evidence/"+slot, "unverified_evidence", "Provide a verified attachment for "+slot+".")
		}
		proofs[slot] = digest
	}
	if len(issues) > 0 {
		return validationError(issues)
	}
	a.Digests = proofs
	return nil
}
