package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
)

func TestGuideWalkthroughIsSelfSufficient(t *testing.T) {
	t.Parallel()
	guide := string(Guide())
	spec, ops := validateDocument(t)
	tokens, tokenSet := parseGuideTokens(t, guide)
	assertGuideTokensSynthetic(t, tokenSet)
	steps := parseGuideWalkthrough(t, guide)
	assertGuideStepShape(t, steps, []string{"POST", "POST", "POST", "POST", "GET", "POST", "POST"}, []string{
		"/api/v1/parties/drafts",
		"/api/v1/registrations/{}/submit",
		"/api/v1/parties/drafts",
		"/api/v1/registrations/{}/submit",
		"/api/v1/registrations/{}",
		"/api/v1/registrations/{}/candidates/{}/resolve",
		"/api/v1/registrations/{}/approve",
	})
	for _, step := range steps {
		assertGuideStepDocumented(t, spec, ops, step, tokenSet)
	}
	executeGuideSteps(t, steps, ops, tokens, spec)
}

func assertGuideTokensSynthetic(t *testing.T, tokenSet map[string]bool) {
	t.Helper()
	for token := range tokenSet {
		if !regexp.MustCompile(`^[a-z][a-z0-9-]{1,31}$`).MatchString(token) {
			t.Fatalf("documented token %q does not look clearly synthetic", token)
		}
	}
}

func assertGuideStepShape(t *testing.T, steps []guideStep, expectedMethods, expectedPaths []string) {
	t.Helper()
	if len(steps) != 7 {
		t.Fatalf("walkthrough has %d steps, want 7", len(steps))
	}
	for index, step := range steps {
		if step.Method != expectedMethods[index] || normalizePath(step.Path) != expectedPaths[index] {
			t.Fatalf("step %d = %s %s, want %s %s", step.Number, step.Method, step.Path,
				expectedMethods[index], expectedPaths[index])
		}
	}
}

func assertGuideStepDocumented(t *testing.T, spec map[string]any, ops map[string]specOperation, step guideStep, tokenSet map[string]bool) {
	t.Helper()
	assertGuideStepSynthetic(t, step, tokenSet)
	opKey := step.Method + " " + normalizePath(step.Path)
	op, ok := ops[opKey]
	if !ok {
		t.Fatalf("step %d operation %s is not documented in OpenAPI", step.Number, opKey)
	}
	if step.Body != "" {
		assertStepBodyMatchesExample(t, spec, op, step)
	}
	if !operationHasExample(t, spec, op.Op) {
		t.Fatalf("step %d operation %s has no OpenAPI example", step.Number, op.OpID)
	}
}

func assertStepBodyMatchesExample(t *testing.T, spec map[string]any, op specOperation, step guideStep) {
	t.Helper()
	examples := requestExampleValues(t, spec, op)
	for _, example := range examples {
		if jsonEqual(t, step.BodyObj, example) {
			return
		}
	}
	t.Fatalf("step %d body differs from every OpenAPI request example for %s", step.Number, op.OpID)
}

func executeGuideSteps(t *testing.T, steps []guideStep, ops map[string]specOperation, tokens map[string]auth.Principal, spec map[string]any) {
	t.Helper()
	env := newTestEnv(t, tokens)
	responses := make(map[int]map[string]any)
	for _, step := range steps {
		executeGuideStep(t, env, spec, ops, step, responses)
	}
}

func executeGuideStep(t *testing.T, env *testEnv, spec map[string]any, ops map[string]specOperation, step guideStep, responses map[int]map[string]any) {
	t.Helper()
	path := substituteStepPlaceholders(t, step.Path, responses)
	body := substituteBodyPlaceholders(t, step.Body, responses)
	req := httptest.NewRequestWithContext(t.Context(), step.Method, path, strings.NewReader(body))
	for name, value := range step.Headers {
		req.Header.Set(name, value)
	}
	rec := httptest.NewRecorder()
	env.server.ServeHTTP(rec, req)

	op := ops[step.Method+" "+normalizePath(step.Path)]
	expectedStatus := expectedGuideStatus(t, op)
	assertGuideStatus(t, step, path, rec, expectedStatus)
	if step.Method != http.MethodGet {
		assertMutationEvidence(t, env, op, rec.Header().Get("X-Request-Id"))
	}
	assertGuideContentType(t, step, rec)
	decoded := decodeGuideResponse(t, step.Number, rec)
	responses[step.Number] = decoded
	assertStepResponseSchema(t, spec, op, step, rec.Code, decoded)
	assertStepState(t, step.Number, decoded)
}

func expectedGuideStatus(t *testing.T, op specOperation) int {
	t.Helper()
	if _, isCreated := asMap(t, op.Op["responses"])["201"]; isCreated {
		return http.StatusCreated
	}
	return http.StatusOK
}

func assertGuideStatus(t *testing.T, step guideStep, path string, rec *httptest.ResponseRecorder, expectedStatus int) {
	t.Helper()
	if rec.Code != expectedStatus {
		t.Fatalf("step %d %s %s status = %d, want %d; body=%s",
			step.Number, step.Method, path, rec.Code, expectedStatus, rec.Body.String())
	}
}

func assertGuideContentType(t *testing.T, step guideStep, rec *httptest.ResponseRecorder) {
	t.Helper()
	if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, "application/json") {
		t.Fatalf("step %d Content-Type = %q, want application/json", step.Number, got)
	}
}

func decodeGuideResponse(t *testing.T, step int, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var decoded map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &decoded); err != nil {
		t.Fatalf("step %d response is not a JSON object: %v; body=%s", step, err, rec.Body.String())
	}
	return decoded
}

func assertGuideStepSynthetic(t *testing.T, step guideStep, tokenSet map[string]bool) {
	t.Helper()
	allowedHeaders := map[string]bool{
		"X-Synthetic-Principal": true,
		"Content-Type":          true,
		"Idempotency-Key":       true,
	}
	for name, value := range step.Headers {
		if !allowedHeaders[name] {
			t.Fatalf("step %d uses undocumented header %q", step.Number, name)
		}
		if name == "X-Synthetic-Principal" {
			if !tokenSet[value] {
				t.Fatalf("step %d uses token %q not printed in the page token table", step.Number, value)
			}
			continue
		}
		assertNoRealLookingSecret(t, "step header "+name, value)
	}
	assertNoRealLookingSecret(t, "step path", step.Path)
	if step.BodyObj != nil {
		scanExampleValue(t, "step body", step.BodyObj)
	}
	if strings.Contains(strings.ToLower(step.Body), "authorization") {
		t.Fatalf("step %d body mentions authorization", step.Number)
	}
}

func substituteStepPlaceholders(t *testing.T, input string, responses map[int]map[string]any) string {
	t.Helper()
	return stepPlaceholderPattern.ReplaceAllStringFunc(input, func(match string) string {
		parts := stepPlaceholderPattern.FindStringSubmatch(match)
		index, err := strconv.Atoi(parts[1])
		if err != nil {
			t.Fatalf("parse placeholder %q: %v", match, err)
		}
		response, ok := responses[index]
		if !ok {
			t.Fatalf("placeholder %q refers to missing step %d response", match, index)
		}
		switch parts[2] {
		case "reference":
			return asString(t, response["reference"])
		case "candidate":
			candidates, ok := response["candidates"].([]any)
			if !ok || len(candidates) == 0 {
				t.Fatalf("placeholder %q: step %d response has no candidates", match, index)
			}
			candidate := asMap(t, candidates[0])
			return asString(t, candidate["candidate_reference"])
		default:
			t.Fatalf("unsupported placeholder %q", match)
			return ""
		}
	})
}

func substituteBodyPlaceholders(t *testing.T, body string, responses map[int]map[string]any) string {
	t.Helper()
	if body == "" {
		return body
	}
	return substituteStepPlaceholders(t, body, responses)
}

func assertStepResponseSchema(t *testing.T, spec map[string]any, op specOperation, step guideStep, status int, decoded map[string]any) {
	t.Helper()
	responses := asMap(t, op.Op["responses"])
	rawResponse, ok := responses[strconv.Itoa(status)]
	if !ok {
		t.Fatalf("step %d status %d is not documented for %s", step.Number, status, op.OpID)
	}
	response := asMap(t, rawResponse)
	if ref, ok := response["$ref"].(string); ok {
		response = asMap(t, resolveLocalRef(t, spec, ref))
	}
	content, ok := response["content"]
	if !ok {
		t.Fatalf("step %d documented response %d has no content", step.Number, status)
	}
	media := asMap(t, asMap(t, content)["application/json"])
	schema := asMap(t, media["schema"])
	if failures := validateValueAgainstSchema(spec, schema, decoded, "$", 0); len(failures) > 0 {
		for _, failure := range failures {
			t.Errorf("step %d response schema error: %s", step.Number, failure)
		}
		t.Fatalf("step %d response does not match documented schema", step.Number)
	}
}

func assertStepState(t *testing.T, step int, response map[string]any) {
	t.Helper()
	switch step {
	case 2:
		assertStepStateValue(t, step, response, "submitted")
	case 4:
		assertStepHeldState(t, response)
	case 5:
		assertStepCandidate(t, response)
	case 6:
		assertStepSubmittedWithoutHolds(t, response)
	case 7:
		assertStepCompleted(t, response)
	}
}

func assertStepStateValue(t *testing.T, step int, response map[string]any, want string) {
	t.Helper()
	if state := asString(t, response["state"]); state != want {
		t.Fatalf("step %d state = %q, want %s", step, state, want)
	}
}

func assertStepHeldState(t *testing.T, response map[string]any) {
	t.Helper()
	assertStepStateValue(t, 4, response, "held")
	holds := stringList(t, response["holds"])
	if !slices.Contains(holds, "possible_match") {
		t.Fatalf("step 4 holds = %v, want possible_match", holds)
	}
}

func assertStepCandidate(t *testing.T, response map[string]any) {
	t.Helper()
	candidates, ok := response["candidates"].([]any)
	if !ok || len(candidates) == 0 {
		t.Fatalf("step 5 candidates = %v, want at least one", response["candidates"])
	}
	candidate := asMap(t, candidates[0])
	if asString(t, candidate["candidate_reference"]) == "" {
		t.Fatal("step 5 first candidate has no candidate_reference")
	}
}

func assertStepSubmittedWithoutHolds(t *testing.T, response map[string]any) {
	t.Helper()
	assertStepStateValue(t, 6, response, "submitted")
	if holds := stringList(t, response["holds"]); len(holds) != 0 {
		t.Fatalf("step 6 holds = %v, want empty", holds)
	}
}

func assertStepCompleted(t *testing.T, response map[string]any) {
	t.Helper()
	assertStepStateValue(t, 7, response, "completed")
	taxpayer := asMap(t, response["taxpayer"])
	if asString(t, taxpayer["tin"]) == "" {
		t.Fatal("step 7 completed application has no taxpayer TIN")
	}
	if asString(t, response["party"]) == "" {
		t.Fatal("step 7 completed application has no party reference")
	}
}

// Match each successful command in the documented journey to the audit
// committed by the running router, using the server's correlation ID.
func assertMutationEvidence(t *testing.T, env *testEnv, op specOperation, requestID string) {
	t.Helper()
	var found bool
	err := env.db.QueryRow(t.Context(), `SELECT EXISTS(
 SELECT FROM mutation_audit WHERE correlation_reference=$1
 AND actor<>'' AND role<>'' AND channel<>'' AND reason<>'' AND ip_address<>''
 AND (version_reference<>'' OR field_path<>'')
 )`, requestID).Scan(&found)
	if err != nil || !found || requestID == "" {
		t.Fatalf("%s missing mutation evidence for request %q: %v", op.OpID, requestID, err)
	}
}
