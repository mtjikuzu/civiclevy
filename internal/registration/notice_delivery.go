package registration

import (
	"slices"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	channelSMS      = "sms"
	noticePending   = "pending"
	noticeSent      = "sent"
	noticeFailed    = "failed"
	noticeDelivered = "delivered"
	noticeCallback  = "callback"
	noticeRetry     = "retry"
)

type noticeStatus struct {
	ID        int64      `json:"id"`
	Channel   string     `json:"channel,omitempty"`
	State     string     `json:"state"`
	Attempts  int32      `json:"attempts"`
	Revision  int        `json:"revision"`
	Retryable bool       `json:"retryable"`
	Next      *time.Time `json:"next_attempt_at,omitempty"`
}

type noticeDelivery struct {
	noticeStatus
	expires         *time.Time
	recipient, body string
}

func simulateNotice(channel, recipient, body string) bool {
	return (channel == channelSMS || channel == channelEmail) && recipient != "" && body != ""
}

func (n noticeDelivery) status(now time.Time, p countrypack.NoticeDeliveryPolicy) noticeStatus {
	status := n.noticeStatus
	if n.State != noticeFailed || n.Next == nil || n.Attempts >= p.MaxAttempts || !now.Before(*n.expires) {
		status.Next = nil
	}
	status.Retryable = status.Next != nil && !now.Before(*status.Next)
	return status
}

func (n noticeDelivery) canTransition(state string, now time.Time, p countrypack.NoticeDeliveryPolicy) bool {
	transitions := map[string][]string{
		noticePending: {noticeSent, noticeFailed},
		noticeFailed:  {noticeSent, noticeFailed},
		noticeSent:    {noticeDelivered, noticeFailed},
	}
	if !slices.Contains(transitions[n.State], state) || (n.Channel != channelEmail && n.Channel != channelSMS) {
		return false
	}
	return n.State != noticeFailed || n.status(now, p).Retryable
}

func (n noticeDelivery) transition(state string, now time.Time, p countrypack.NoticeDeliveryPolicy) (noticeDelivery, error) {
	if !n.canTransition(state, now, p) {
		return n, domain.NewConflict(domain.ReasonNoticeStateRefused, "/notice", "notice state does not allow this action")
	}
	if n.State != noticeSent {
		if n.Attempts == 0 {
			expiry := now.Add(time.Duration(p.WindowHours) * time.Hour)
			n.expires = &expiry
		}
		n.Attempts++
	}
	n.State = state
	n.Revision++
	n.Next = nil
	if state == noticeFailed && n.Attempts < p.MaxAttempts {
		cfg := delivery.Config{RetryBase: time.Duration(p.BackoffMinutes) * time.Minute, RetryMax: time.Duration(p.WindowHours) * time.Hour}
		next := now.Add(cfg.RetryDelay(int(n.Attempts)))
		if next.Before(*n.expires) {
			n.Next = &next
		}
	}
	return n, nil
}
