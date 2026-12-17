package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func TestGuideWalkthroughIsSelfSufficient(t *testing.T) {
	t.Parallel()
	guide := string(Guide())
	spec, ops := validateDocument(t)
	tokens, tokenSet := parseGuideTokens(t, guide)
	for token := range tokenSet {
		if !regexp.MustCompile(`^[a-z][a-z0-9-]{1,31}$`).MatchString(token) {
			t.Fatalf("documented token %q does not look clearly synthetic", token)
		}
	}
	steps := parseGuideWalkthrough(t, guide)
	if len(steps) != 7 {
		t.Fatalf("walkthrough has %d steps, want 7", len(steps))
	}
	expectedSteps := []struct {
		Method string
		Path   string
	}{
		{"POST", "/api/v1/parties/drafts"},
		{"POST", "/api/v1/registrations/{}/submit"},
		{"POST", "/api/v1/parties/drafts"},
		{"POST", "/api/v1/registrations/{}/submit"},
		{"GET", "/api/v1/registrations/{}"},
		{"POST", "/api/v1/registrations/{}/candidates/{}/resolve"},
		{"POST", "/api/v1/registrations/{}/approve"},
	}
	for index, step := range steps {
		if step.Method != expectedSteps[index].Method || normalizePath(step.Path) != expectedSteps[index].Path {
			t.Fatalf("step %d = %s %s, want %s %s", step.Number, step.Method, step.Path,
				expectedSteps[index].Method, expectedSteps[index].Path)
		}
		assertGuideStepSynthetic(t, step, tokenSet)
		opKey := step.Method + " " + normalizePath(step.Path)
		op, ok := ops[opKey]
		if !ok {
			t.Fatalf("step %d operation %s is not documented in OpenAPI", step.Number, opKey)
		}
		if step.Body != "" {
			examples := requestExampleValues(t, spec, op)
			matched := false
			for _, example := range examples {
				if jsonEqual(t, step.BodyObj, example) {
					matched = true
					break
				}
			}
			if !matched {
				t.Fatalf("step %d body differs from every OpenAPI request example for %s", step.Number, op.OpID)
			}
		}
		if !operationHasExample(t, spec, op.Op) {
			t.Fatalf("step %d operation %s has no OpenAPI example", step.Number, op.OpID)
		}
	}

	env := newTestEnv(t, tokens)

	responses := make(map[int]map[string]any)
	for _, step := range steps {
		path := substituteStepPlaceholders(t, step.Path, responses)
		body := substituteBodyPlaceholders(t, step.Body, responses)
		req := httptest.NewRequestWithContext(t.Context(), step.Method, path, strings.NewReader(body))
		for name, value := range step.Headers {
			req.Header.Set(name, value)
		}
		rec := httptest.NewRecorder()
		env.server.ServeHTTP(rec, req)

		key := step.Method + " " + normalizePath(step.Path)
		op := ops[key]
		expectedStatus := http.StatusOK
		if _, isCreated := asMap(t, op.Op["responses"])["201"]; isCreated {
			expectedStatus = http.StatusCreated
		}
		if rec.Code != expectedStatus {
			t.Fatalf("step %d %s %s status = %d, want %d; body=%s",
				step.Number, step.Method, path, rec.Code, expectedStatus, rec.Body.String())
		}
		if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, "application/json") {
			t.Fatalf("step %d Content-Type = %q, want application/json", step.Number, got)
		}
		var decoded map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &decoded); err != nil {
			t.Fatalf("step %d response is not a JSON object: %v; body=%s", step.Number, err, rec.Body.String())
		}
		responses[step.Number] = decoded
		assertStepResponseSchema(t, spec, op, step, rec.Code, decoded)
		assertStepState(t, step.Number, decoded)
	}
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
		if state := asString(t, response["state"]); state != "submitted" {
			t.Fatalf("step 2 state = %q, want submitted", state)
		}
	case 4:
		if state := asString(t, response["state"]); state != "held" {
			t.Fatalf("step 4 state = %q, want held", state)
		}
		holds := stringList(t, response["holds"])
		found := false
		for _, hold := range holds {
			if hold == "possible_match" {
				found = true
			}
		}
		if !found {
			t.Fatalf("step 4 holds = %v, want possible_match", holds)
		}
	case 5:
		candidates, ok := response["candidates"].([]any)
		if !ok || len(candidates) == 0 {
			t.Fatalf("step 5 candidates = %v, want at least one", response["candidates"])
		}
		candidate := asMap(t, candidates[0])
		if asString(t, candidate["candidate_reference"]) == "" {
			t.Fatal("step 5 first candidate has no candidate_reference")
		}
	case 6:
		if state := asString(t, response["state"]); state != "submitted" {
			t.Fatalf("step 6 state = %q, want submitted", state)
		}
		if holds := stringList(t, response["holds"]); len(holds) != 0 {
			t.Fatalf("step 6 holds = %v, want empty", holds)
		}
	case 7:
		if state := asString(t, response["state"]); state != "completed" {
			t.Fatalf("step 7 state = %q, want completed", state)
		}
		taxpayer := asMap(t, response["taxpayer"])
		if asString(t, taxpayer["tin"]) == "" {
			t.Fatal("step 7 completed application has no taxpayer TIN")
		}
		if asString(t, response["party"]) == "" {
			t.Fatal("step 7 completed application has no party reference")
		}
	}
}
