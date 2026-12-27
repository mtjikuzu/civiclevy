package wiring

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/server"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func TestStatementIssuePostDeliveryCreatesPostalNoticeWithDocument(t *testing.T) {
	t.Parallel()
	_, registry, filing, ledger := openAccountingModuleStores(t)
	c, pack := wiringPack(t)
	seedAccountingOwner(t, registry, c.Now())
	if _, err := registry.Exec(t.Context(), `UPDATE party_profile_version SET profile = jsonb_set(
		profile, '{addresses}', '[{"use":"physical","first_line":"1 Main St","locality":"Town"}]'::jsonb)
		WHERE party='party-wiring-accounting'`); err != nil {
		t.Fatal(err)
	}
	env := fullEnvironment(t)
	svc, err := Build(registry, pack, c, func(key string) string { return env[key] },
		slog.New(slog.DiscardHandler), WithFilingStore(filing), WithAccountingStore(ledger))
	if err != nil {
		t.Fatal(err)
	}
	h := server.New(c, registry, nil, auth.NewSyntheticResolver(DemoPrincipals()), Routes(pack, svc)...)
	if _, err := ledger.Exec(t.Context(), `WITH v AS (
		INSERT INTO registration_view VALUES ($1,'vat',$2,'A','active','active',1)
		RETURNING registration_reference,tax_type,taxpayer_reference
	) INSERT INTO taxpayer_account(registration_reference,tax_type,taxpayer_reference,currency)
	SELECT registration_reference,tax_type,taxpayer_reference,$3 FROM v`,
		wiringRegistration, wiringTaxpayer, pack.Currency); err != nil {
		t.Fatal(err)
	}
	got := serve(t, h, http.MethodPost, accounting.StatementIssuesPath, "accounting-a",
		`{"taxpayer_reference":"`+wiringTaxpayer+`","from":"2026-01-01","to":"2026-12-31","channel":"post"}`)
	var issue accounting.StatementIssue
	if got.Code != http.StatusOK || json.Unmarshal(got.Body.Bytes(), &issue) != nil || issue.IssueReference == "" {
		t.Fatalf("issue statement = %d %s", got.Code, got.Body)
	}
	assertAccountingDispatch(t, svc.Dispatcher, 1, 0)
	assertAccountingDispatch(t, svc.Dispatcher, 0, 0)
	var noticeID int64
	var channel, recipient, body string
	err = registry.QueryRow(t.Context(), `SELECT id,channel,recipient,body FROM owner_notice
		WHERE family=$1 AND channel=$2`, "statement_issued", "letter").Scan(&noticeID, &channel, &recipient, &body)
	if err != nil || channel != "letter" || !strings.Contains(recipient, "1 Main St") ||
		!strings.Contains(body, issue.IssueReference) || !strings.Contains(body, issue.DocumentSHA256) {
		t.Fatalf("postal notice = %d %s %q %q err=%v", noticeID, channel, recipient, body, err)
	}
	var sealed []byte
	if err := registry.QueryRow(t.Context(),
		`SELECT sealed_pdf FROM letter_print_queue WHERE notice_id=$1`, noticeID).Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	document, err := store.ProfileKey(registry).Open(sealed)
	if err != nil || !bytes.Equal(document, issue.Document) {
		t.Fatalf("queued statement document differs: err=%v len=%d", err, len(document))
	}
}
