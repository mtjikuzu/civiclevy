package registration

import (
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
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
	Reference                      string `json:"reference"`
	Registration                   string `json:"registration"`
	Previous                       string `json:"previous_frequency"`
	Frequency                      string `json:"frequency"`
	Start                          string `json:"start"`
	Effective                      string `json:"effective_start,omitempty"`
	State                          string `json:"state"`
	Revision                       int    `json:"revision"`
	proposer, recommender, decider string
	guard                          countrypack.TaxDecision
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
		return domain.ErrConflict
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
