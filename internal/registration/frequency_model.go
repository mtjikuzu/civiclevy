package registration

import (
	"time"

	"github.com/mtjikuzu/civiclevy/internal/approval"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	sameFrequency      = "same_frequency"
	frequencyInterval  = "frequency_interval"
	frequencyReversion = "frequency_reversion"
	frequencyTurnover  = "frequency_turnover"
	frequencyPointer   = "/frequency"
	frequencyPending   = "pending"
	frequencyReturned  = "returned"
	frequencyEscalated = "commissioner_escalation"
	frequencyApproved  = "approved"
	frequencyRejected  = "rejected"
	frequencyWithdrawn = "withdrawn"
	proposeCadence     = "propose"
	recommendCadence   = "recommend"
	returnCadence      = "return"
	reviseCadence      = "revise"
	withdrawCadence    = "withdraw"
	approveCadence     = "approve"
	rejectCadence      = "reject"
)

type frequencyProposal struct {
	Registration     string `json:"registration"`
	ExpectedRevision int    `json:"expected_revision"`
	Frequency        string `json:"frequency"`
	Start            string `json:"start"`
}

type frequencyAction struct {
	Action           string `json:"action"`
	ExpectedRevision int    `json:"expected_revision"`
	Start            string `json:"start,omitempty"`
}

type frequencyChange struct {
	Warning                        string `json:"warning,omitempty"`
	Reference                      string `json:"reference"`
	Registration                   string `json:"registration"`
	Previous                       string `json:"previous_frequency"`
	Frequency                      string `json:"frequency"`
	Start                          string `json:"start"`
	Effective                      string `json:"effective_start,omitempty"`
	State                          string `json:"state"`
	Revision                       int    `json:"revision"`
	proposer, recommender, decider string
	guard                          countrypack.FrequencyDecision
}

var frequencyTransitions = map[string]map[string]string{
	"":                 {proposeCadence: frequencyPending},
	frequencyPending:   {recommendCadence: frequencyEscalated, returnCadence: frequencyReturned, withdrawCadence: frequencyWithdrawn},
	frequencyReturned:  {reviseCadence: frequencyPending, withdrawCadence: frequencyWithdrawn},
	frequencyEscalated: {approveCadence: frequencyApproved, rejectCadence: frequencyRejected, withdrawCadence: frequencyWithdrawn},
}

func (c *frequencyChange) transition(req frequencyAction, actor string) error {
	next := frequencyTransitions[c.State][req.Action]
	if next == "" {
		return domain.NewConflict(domain.ReasonFrequencyConflict, "/frequency_change", "frequency change state does not allow this action")
	}
	switch req.Action {
	case recommendCadence:
		c.recommender = actor
	case approveCadence, rejectCadence:
		c.decider = actor
	case reviseCadence:
		c.Start = req.Start
	}
	c.State = next
	c.Revision++
	return nil
}

func validateFrequencyStart(start string) error {
	day, err := parseDay(start)
	if err != nil || day.Day() != 1 {
		return validationError(issueList{{Pointer: "/start", Reason: reasonInvalidDate, Detail: "start must be the first day of a calendar month"}})
	}
	return nil
}

// A change must start on a boundary shared by the old and new schedules.
// Months through the open period are immutable, even on delayed approval.
func firstUnopenedStart(requested, previous, next string, open time.Time) string {
	start, _ := parseDay(requested)
	afterOpen := time.Date(open.Year(), open.Month()+1, 1, 0, 0, 0, 0, time.UTC)
	if start.Before(afterOpen) {
		start = afterOpen
	}
	if previous == "quarterly" || next == "quarterly" {
		for (start.Month()-1)%3 != 0 {
			start = start.AddDate(0, 1, 0)
		}
	}
	return start.Format(isoDateLayout)
}

type frequencyApproval struct {
	previous string
	at       time.Time
}

func (last frequencyApproval) issues(requested string, now time.Time, days int32, packs ...*countrypack.Pack) issueList {
	var issues issueList
	if last.at.IsZero() {
		return nil
	}
	var pack *countrypack.Pack
	if len(packs) > 0 {
		pack = packs[0]
	}
	next := localDay(pack, last.at.AddDate(0, 0, int(days)))
	if localDay(pack, now) < next {
		issues.add(frequencyPointer, frequencyInterval, "minimum interval ends on "+next)
	}
	if requested == last.previous {
		issues.add(frequencyPointer, frequencyReversion, "cannot revert to the previous frequency")
	}
	return issues
}

// Replay the participants recorded by the transition against the submitted guard.
func (c frequencyChange) evaluateFrequencyVotes(action string) error {
	final := action == approveCadence || action == rejectCadence
	if action != recommendCadence && !final {
		return nil
	}
	supervisor, commissioner := string(auth.RoleSupervisor), string(auth.RoleCommissioner)
	review := approval.Review{
		Schedule: approval.Schedule{Chain: c.guard.Chain},
		Roles:    []string{supervisor, commissioner},
		Maker:    domain.PrincipalID(c.proposer),
	}
	votes := []approval.Vote{{Signer: domain.PrincipalID(c.recommender), Role: supervisor}}
	want := approval.Progress{NextRole: commissioner, Remaining: 1}
	if final {
		want = approval.Progress{Complete: true}
		votes = append(votes, approval.Vote{Signer: domain.PrincipalID(c.decider), Role: commissioner})
	}
	progress, err := review.Evaluate(votes)
	if err != nil || progress != want {
		return domain.ErrForbidden
	}
	return nil
}
