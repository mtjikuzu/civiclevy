package registration

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// StatementNoticeFamily names the owner notice for an issued statement.
const StatementNoticeFamily = "statement_issued"

const statementIssuedType = "io.civiclevy.accounting.statement_issued"

type statementIssuedPayload struct {
	domain.PayloadSchema
	IssueReference    string    `json:"issue_reference"`
	TaxpayerReference string    `json:"taxpayer_reference"`
	StatementType     string    `json:"statement_type"`
	From              string    `json:"from"`
	To                string    `json:"to"`
	Cutoff            time.Time `json:"cutoff"`
	Channel           string    `json:"channel"`
	DocumentSHA256    string    `json:"document_sha256"`
	Document          []byte    `json:"document"`
}

// ReceiveStatementNotice delivers an issued statement through the shared owner
// notice mechanism on the chosen channel. Post and print notices queue the
// statement document itself for postal dispatch.
func (r *NoticeReceiver) ReceiveStatementNotice(ctx context.Context, destination string, event delivery.Event) error {
	if event.Source != "urn:civiclevy:accounting" || event.Type != statementIssuedType ||
		event.ID == "" || event.Time.IsZero() || event.Subject == "" {
		return domain.ErrMalformedPayload
	}
	var data statementIssuedPayload
	if err := json.Unmarshal(event.Data, &data); err != nil || data.PayloadSchema != domain.VersionOne("StatementIssued") {
		return domain.ErrMalformedPayload
	}
	noticeChannel, ok := statementNoticeChannel(data.Channel)
	if !ok || len(data.Document) == 0 || !statementDigestMatches(data.Document, data.DocumentSHA256) {
		return domain.ErrMalformedPayload
	}
	for _, field := range []string{data.IssueReference, data.TaxpayerReference, data.StatementType, data.From, data.To} {
		if strings.TrimSpace(field) == "" {
			return domain.ErrMalformedPayload
		}
	}
	if data.Cutoff.IsZero() {
		return domain.ErrMalformedPayload
	}
	return r.receive(ctx, destination, noticeInput{
		id: event.ID, subject: event.Subject, eventType: event.Type, time: event.Time.UTC(),
		family: StatementNoticeFamily, taxpayerReference: data.TaxpayerReference,
		forcedChannel: noticeChannel, attachment: data.Document,
		fields: map[string]string{
			noticeReferenceField: data.IssueReference,
			noticeFieldStart:     data.From,
			noticeFieldEnd:       data.To,
			"digest":             data.DocumentSHA256,
		},
	})
}

func statementNoticeChannel(channel string) (string, bool) {
	switch strings.TrimSpace(channel) {
	case portalChannel:
		return portalChannel, true
	case channelEmail:
		return channelEmail, true
	case "post", "print":
		return letterChannel, true
	default:
		return "", false
	}
}

func statementDigestMatches(document []byte, digest string) bool {
	sum := sha256.Sum256(document)
	return hex.EncodeToString(sum[:]) == strings.ToLower(strings.TrimSpace(digest))
}
