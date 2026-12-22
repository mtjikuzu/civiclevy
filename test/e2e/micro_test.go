package e2e

import (
	"net/http"
	"net/http/httputil"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

const (
	mobilePath = "/register/micro"
	ussdPath   = "/register/ussd"
)

func TestMicroMobileWithoutScriptsEveryScreenBelow50KBReturnsOneReference(t *testing.T) {
	t.Parallel()
	microJourney(t, mobilePath)
}

func TestMicroUSSDUnder50KBFinalRetrySubmitsOnce(t *testing.T) {
	t.Parallel()
	microJourney(t, ussdPath)
}

func microScreen(t *testing.T, a *app, path string, form url.Values) string {
	t.Helper()
	method := http.MethodPost
	if form == nil {
		method = http.MethodGet
	}
	req, err := http.NewRequestWithContext(t.Context(), method, a.baseURL+path, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request, err := httputil.DumpRequestOut(req, true)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := a.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	wire, err := httputil.DumpResponse(resp, true)
	if err != nil {
		t.Fatal(err)
	}
	_, body, _ := strings.Cut(string(wire), "\r\n\r\n")
	// All styling is inline. Fail on any additional resource instead of
	// silently excluding it from the measured headers and payload.
	if resp.StatusCode != http.StatusOK || len(wire)+len(request) >= 50000 || regexp.MustCompile(`(?i)<(script|link|img|iframe|object|video|audio|embed)|url\(|@import| src=`).MatchString(body) {
		t.Fatalf("%s screen %d bytes: %s", path, len(wire)+len(request), wire)
	}
	t.Logf("%s screen %d bytes", path, len(wire)+len(request))
	return body
}

func microJourney(t *testing.T, path string) {
	t.Helper()
	a := startApp(t, newTestDatabase(t, "micro").url)
	page := microScreen(t, a, path, nil)
	if !strings.Contains(page, "Micro trader") {
		t.Fatal(page)
	}
	key := regexp.MustCompile(`(?:name="key" value="|Session )([A-Z2-7]+)`).FindStringSubmatch(page)
	if len(key) != 2 {
		t.Fatal(page)
	}
	form := url.Values{"token": {testTokenApplicant1}, "key": {key[1]}}
	var ref string
	for _, answer := range []string{"Ada", "Lovelace", "1990-01-01", "000000001", "PROOF12345", "1 Main St", "Town", "NORTH", "12345", "+12345678", "6201", "50000.00", "0", "1"} {
		page = microScreen(t, a, path, form)
		r, rev := microSession(t, path, page)
		if ref != "" && ref != r {
			t.Fatalf("reference changed: %s", page)
		}
		ref = r
		form = url.Values{"token": {testTokenApplicant1}, "reference": {ref}, "revision": {rev}, "answer": {answer}}
	}
	if path == mobilePath && !strings.Contains(page, `name="action" value="submit"`) {
		t.Fatal(page)
	}
	if path == ussdPath && !strings.Contains(page, "Enter 1 to submit") {
		t.Fatal(page)
	}
	form.Set("action", "submit")
	result := microScreen(t, a, path, form)
	if strings.Count(result, ref) != 1 || !strings.Contains(result, "Submitted") {
		t.Fatal(result)
	}
	if path == ussdPath && microScreen(t, a, path, form) != result {
		t.Fatal("retry changed receipt")
	}
	if n := readJSONCount(t, a.store, `SELECT count(*) FROM party_application WHERE submitted_at IS NOT NULL`); n != 1 {
		t.Fatalf("submitted %d", n)
	}
}

func microSession(t *testing.T, path, page string) (string, string) {
	t.Helper()
	pattern := `name="reference" value="(draft-\w+)"\s*>\s*<input type="hidden" name="revision" value="(\d+)"`
	if path == mobilePath && (!strings.Contains(page, `name="answer"`) || !strings.Contains(page, `name="token" value="applicant-1"`)) {
		t.Fatal(page)
	}
	if path == ussdPath {
		pattern = `^CON (draft-\w+) (\d+)`
	}
	match := regexp.MustCompile(pattern).FindStringSubmatch(page)
	if len(match) != 3 {
		t.Fatal(page)
	}
	return match[1], match[2]
}

func TestMicroResumeAcrossChannelsSharesValidationAndRevision(t *testing.T) {
	t.Parallel()
	a := startApp(t, newTestDatabase(t, "microresume").url)
	start := url.Values{"token": {testTokenApplicant1}, "key": {"resume-test"}}
	ref, rev := microSession(t, mobilePath, microScreen(t, a, mobilePath, start))
	form := url.Values{"reference": {ref}, "token": {testTokenApplicant2}}
	if page := microScreen(t, a, ussdPath, form); strings.Contains(page, ref) {
		t.Fatal("another applicant resumed the draft")
	}
	form.Set("token", testTokenApplicant1)
	if page := microScreen(t, a, ussdPath, form); !strings.Contains(page, "Given names") {
		t.Fatal(page)
	}
	form.Set("revision", rev)
	form.Set("answer", "123")
	for _, path := range []string{ussdPath, mobilePath} {
		page := microScreen(t, a, path, form)
		if !strings.Contains(page, "must not contain digits") {
			t.Fatal(page)
		}
	}
	form.Set("answer", "Ada")
	page := microScreen(t, a, ussdPath, form)
	if !strings.Contains(page, "Family name") {
		t.Fatal(page)
	}
	if stale := microScreen(t, a, mobilePath, form); !strings.Contains(stale, "Draft changed") || !strings.Contains(stale, "Family name") {
		t.Fatal(stale)
	}
}
