package party

import (
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

// Guidance contains only public instructions and supported capture channels.
type Guidance struct {
	NextStep string   `json:"next_step"`
	Channels []string `json:"channels"`
}

// OwnerGuidance depends only on public lifecycle state, never on review flags.
func OwnerGuidance(state, owner, reader string) *Guidance {
	if owner == "" || reader != owner {
		return nil
	}
	var step string
	switch state {
	case string(StateDraft):
		step = "Complete the draft and submit it for review."
	case stateSubmitted:
		step = "Wait for review and check your application for updates."
	case stateHeld:
		step = "Check for requests for information and respond if asked."
	case "returned":
		step = "Correct the requested details, save the revision and resubmit."
	case "rejected":
		step = "Review the rejection reason before starting a revision."
	case "approved":
		step = "Wait for registration to finish."
	case stateCompleted:
		step = "Review your registration details and keep your reference."
	case "cancelled":
		step = "Start a new application if you still need to register."
	default:
		return nil
	}
	return &Guidance{NextStep: step, Channels: []string{sourceSelfService, sourceAssisted}}
}

// CaptureDueDate preserves the opening policy and handles pre-policy records.
func CaptureDueDate(stored string, created time.Time, pack *countrypack.Pack) string {
	if stored != "" {
		return stored
	}
	return created.UTC().AddDate(0, 0, pack.Processing.CaptureDays).Format(time.DateOnly)
}
