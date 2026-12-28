package filing

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/approval"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

func f2gInternalPack(t *testing.T) *countrypack.Pack {
	t.Helper()
	pack, err := testpack.Default(clock.NewFixedClock(time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatalf("load reference pack: %v", err)
	}
	return pack
}

func TestF2gPinAndLoadApprovalErrors(t *testing.T) {
	t.Parallel()
	pack := f2gInternalPack(t)
	if _, err := pinFilingApproval(nil, "extension"); err == nil {
		t.Fatal("nil pack accepted")
	}
	if _, err := pinFilingApproval(pack, "missing"); err == nil {
		t.Fatal("missing approval kind accepted")
	}
	valid, err := pinFilingApproval(pack, "extension")
	if err != nil {
		t.Fatalf("pin extension: %v", err)
	}
	if _, err := loadPinnedApproval(Request{Reference: "r", Kind: "extension", Schedule: valid}, pack); err != nil {
		t.Fatalf("load valid schedule: %v", err)
	}
	cases := []struct {
		name string
		req  Request
		pack *countrypack.Pack
	}{
		{"nil pack", Request{Reference: "r", Kind: "extension", Schedule: valid}, nil},
		{"bad json", Request{Reference: "r", Kind: "extension", Schedule: []byte("{")}, pack},
		{"missing kind", Request{Reference: "r", Kind: "missing", Schedule: []byte("{}")}, pack},
		{"bad chain", Request{Reference: "r", Kind: "extension",
			Schedule: []byte(`{"chain":[{"role":"unknown","minimum":1}]}`)}, pack},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := loadPinnedApproval(tc.req, tc.pack); err == nil {
				t.Fatal("invalid pinned approval accepted")
			}
		})
	}
}

func TestF2gApprovalVotesAndLevelErrors(t *testing.T) {
	t.Parallel()
	chain := []approval.Level{{Role: string(auth.RoleChecker), Minimum: 2}}
	if _, err := approvalVotes(chain, []storedVote{{level: 1, voter: "a", decision: "reject"}}); err == nil {
		t.Fatal("rejected vote treated as an approval")
	}
	review := approval.Review{
		Schedule: approval.Schedule{Chain: chain},
		Roles:    []string{string(auth.RoleChecker)},
		Maker:    "maker",
	}
	checker := auth.Principal{ID: "checker", Roles: []auth.Role{auth.RoleChecker}}
	if _, err := nextDecisionLevel(review, nil, checker); err != nil {
		t.Fatalf("first level: %v", err)
	}
	if _, err := nextDecisionLevel(review, []storedVote{{level: 1, voter: "checker", decision: "approve"}}, checker); err == nil {
		t.Fatal("same voter accepted twice")
	}
	if _, err := nextDecisionLevel(review, []storedVote{{level: 1, voter: "maker", decision: "approve"}}, checker); !isSeparation(err) {
		t.Fatalf("maker vote error = %v, want separation", err)
	}
	complete := review
	complete.Schedule.Chain = []approval.Level{{Role: string(auth.RoleChecker), Minimum: 1}}
	if _, err := nextDecisionLevel(complete, []storedVote{{level: 1, voter: "someone", decision: "approve"}}, checker); err == nil {
		t.Fatal("complete chain accepted another vote")
	}
	if err := decisionApprovalError(approval.ErrOrder); !isInvalidState(err) {
		t.Fatalf("order error = %v, want invalid_state", err)
	}
}

func isSeparation(err error) bool {
	return conflictReason(err) == domain.ReasonSeparationOfDuties
}

func isInvalidState(err error) bool {
	return conflictReason(err) == domain.ReasonInvalidState
}

func conflictReason(err error) domain.Code {
	var coded interface{ Conflict() domain.ConflictInfo }
	if !errors.As(err, &coded) {
		return ""
	}
	return coded.Conflict().Reason
}

func TestF2gDecisionServiceGuards(t *testing.T) {
	t.Parallel()
	checker := auth.Principal{ID: "checker", Roles: []auth.Role{auth.RoleChecker}}
	applicant := auth.Principal{ID: "applicant", Roles: []auth.Role{auth.RoleApplicant}}
	in := RequestDecisionInput{Decision: RequestDecisionApprove}
	if _, err := (&RequestService{}).DecideRequest(t.Context(), applicant, "r", in); err == nil {
		t.Fatal("applicant decision accepted")
	}
	if _, err := (&RequestService{}).DecideRequest(t.Context(), checker, "r", in); err == nil {
		t.Fatal("missing store accepted")
	}
	if _, err := (&RequestService{store: &store.Store{}}).DecideRequest(t.Context(), checker, "r", in); err == nil {
		t.Fatal("missing pack accepted")
	}
	emptyPack := &countrypack.Pack{Timezone: "Invalid/Zone"}
	clockAt := clock.NewFixedClock(time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC))
	if _, err := (&RequestService{store: &store.Store{}, pack: emptyPack, clock: clockAt}).DecideRequest(
		t.Context(), checker, "r", in); err == nil {
		t.Fatal("invalid pack timezone accepted")
	}
	if got := nextLevelIndex([]approval.Level{{Role: "checker", Minimum: 1}},
		[]storedVote{{level: 1, decision: RequestDecisionApprove}}); got != 0 {
		t.Fatalf("complete level index = %d, want 0", got)
	}
}

func TestF2gExtensionDecisionPayloadSchemaID(t *testing.T) {
	t.Parallel()
	raw, err := json.Marshal(ExtensionDecisionPayload{Request: "request-1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) == 0 || (ExtensionDecisionPayload{}).Schema().SchemaID != "FilingExtensionDecision" {
		t.Fatalf("payload schema = %+v raw=%s", (ExtensionDecisionPayload{}).Schema(), raw)
	}
}
