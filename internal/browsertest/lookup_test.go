package browsertest_test

import (
	"fmt"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/browsertest"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/credential"
	"github.com/mtjikuzu/civiclevy/internal/server"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
	"github.com/mtjikuzu/civiclevy/internal/taxpayer"
)

func TestLookupAnnouncesInvalidNumberAndSharedLimit(t *testing.T) {
	t.Parallel()
	c := clock.NewFixedClock(time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC))
	pack, err := countrypack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	pack.PublicLookup.PerClientPerMinute = 1
	signer, err := credential.NewSigner(pack)
	if err != nil {
		t.Fatal(err)
	}
	svc := taxpayer.NewService(storetest.New(t), pack, audit.NewWriter(c), c)
	srv := httptest.NewServer(server.New(c, nil, nil, auth.NewSyntheticResolver(nil), server.LookupPage(),
		server.WithPublicRoute(taxpayer.ValidityPath, taxpayer.NewValidityHandler(svc, signer))))
	defer srv.Close()
	browsertest.Run(t, fmt.Sprintf("await page.open(%q)\n", srv.URL+"/lookup")+`
await page.press("Tab")
await page.type("invalid")
await page.press("Enter")
await page.wait("input[aria-invalid=true]")
if (!await page.eval(() => document.activeElement.id === "number" &&
 document.querySelector("[role=alert]").textContent.includes("TIN"))) throw new Error("invalid number")
await page.press("Enter")
await page.wait("#error:not(:empty)")
if (!await page.eval(() => document.querySelector("#error").textContent.includes("60 seconds") &&
 !document.querySelector("#result").textContent)) throw new Error("retry delay")
console.log("journey passed")
`)
}
