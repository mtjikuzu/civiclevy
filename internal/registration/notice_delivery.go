package registration

import (
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
)

const (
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
	return (channel == "sms" || channel == "email") && recipient != "" && body != ""
}

func (n noticeDelivery) status(now time.Time, p countrypack.NoticeDeliveryPolicy) noticeStatus {
	status := n.noticeStatus
	status.Retryable = n.State == noticeFailed && n.Next != nil && n.Attempts < p.MaxAttempts && now.Before(*n.expires)
	if !status.Retryable {
		status.Next = nil
	}
	return status
}

func (n noticeDelivery) due(now time.Time, p countrypack.NoticeDeliveryPolicy) bool {
	return n.status(now, p).Retryable && !now.Before(*n.Next)
}

func (n noticeDelivery) transition(state string, now time.Time, p countrypack.NoticeDeliveryPolicy) (noticeDelivery, error) {
	switch n.State {
	case "pending", noticeFailed:
		if (n.Channel != "email" && n.Channel != "sms") || (n.State == noticeFailed && !n.due(now, p)) || (state != noticeSent && state != noticeFailed) {
			return n, ErrStateConflict
		}
		if n.Attempts == 0 {
			expiry := now.Add(time.Duration(p.WindowHours) * time.Hour)
			n.expires = &expiry
		}
		n.Attempts++
	case noticeSent:
		if state != noticeDelivered && state != noticeFailed {
			return n, ErrStateConflict
		}
	default:
		return n, ErrStateConflict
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
