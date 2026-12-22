package registration

import (
	"strconv"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

const reviewAction = "registration_review"

type registrationStage struct {
	action, episode string
	start           time.Time
	days            int
	pauses          []LegalReferral
}

func (a deadlineApplication) stages(d countrypack.RegistrationDeadlines, referrals []LegalReferral) []registrationStage {
	var stages []registrationStage
	for _, r := range referrals {
		if r.State == LegalReferralOpen {
			stages = append(stages, registrationStage{action: "registration_legal_opinion", episode: r.Reference, start: r.CreatedAt, days: d.LegalOpinion})
		}
	}
	if a.Returned != nil && a.ReturnRevision != nil {
		return append(stages, registrationStage{action: "registration_correction", episode: strconv.Itoa(*a.ReturnRevision), start: *a.Returned, days: d.Correction})
	}
	if a.Purpose != party.PurposeDigitalVAT && (a.State == StateHeld || a.State == StateSubmitted) {
		stages = append(stages, registrationStage{action: reviewAction, episode: strconv.Itoa(a.Revision), start: a.Submitted, days: d.Review, pauses: referrals})
	}
	return stages
}

// Consume only active intervals between successive referrals. The database
// permits one open referral at a time. Withdrawal also ends a pause.
func (s registrationStage) breached(d countrypack.RegistrationDeadlines, now time.Time) (time.Time, bool) {
	cursor := s.start.UTC()
	remaining := time.Duration(s.days) * 24 * time.Hour
	for _, r := range s.pauses {
		if due, ok := consumeBusinessTime(d, cursor, r.CreatedAt.UTC(), &remaining); ok {
			return due, now.After(due)
		}
		if r.State == LegalReferralOpen {
			return time.Time{}, false
		}
		if r.UpdatedAt.After(cursor) {
			cursor = r.UpdatedAt.UTC()
		}
	}
	return consumeBusinessTime(d, cursor, now.UTC(), &remaining)
}

// A full business day is 24 hours on the UTC pack calendar. Keep the
// fractional days on either side of a pause, even across a holiday.
func consumeBusinessTime(d countrypack.RegistrationDeadlines, from, end time.Time, remaining *time.Duration) (time.Time, bool) {
	for from.Before(end) {
		next := from.Truncate(24*time.Hour).AddDate(0, 0, 1)
		if end.Before(next) {
			next = end
		}
		if d.BusinessDay(from) {
			if *remaining < next.Sub(from) {
				return from.Add(*remaining), true
			}
			*remaining -= next.Sub(from)
		}
		from = next
	}
	return time.Time{}, false
}
