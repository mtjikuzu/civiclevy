package registration

import (
	"errors"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/approval"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestE0gProposerAndRecommenderLeaveDecisionPending(t *testing.T) {
	t.Parallel()
	f := proposeFrequency(t, tokenMakerA)
	ref := strings.TrimPrefix(f.path, frequencyPath+"/")
	f.act(t, tokenSupervisor, recommendCadence, 1, 200)
	for _, step := range []struct {
		token, action, state string
		status               int
		revision             int64
	}{
		{"maker-dual", approveCadence, frequencyEscalated, 403, 2},
		{"dual", rejectCadence, frequencyEscalated, 403, 2},
		{commissionerToken, approveCadence, frequencyApproved, 200, 3},
	} {
		t.Log(step.token, step.action)
		f.act(t, step.token, step.action, 2, step.status)
		requireEqual(t, "state", scalarString(t, f.store, "SELECT state FROM vat_frequency_change WHERE reference=$1", ref), step.state)
		requireEqual(t, "revision", scalarInt(t, f.store, "SELECT revision FROM vat_frequency_change WHERE reference=$1", ref), step.revision)
		requireEqual(t, "history", scalarInt(t, f.store, "SELECT count(*) FROM history_record WHERE target=$1", ref), step.revision)
	}
}

func TestE0gPinnedChainCommitsOneRacingDecision(t *testing.T) {
	t.Parallel()
	f := proposeFrequency(t, tokenOwner)
	ref := strings.TrimPrefix(f.path, frequencyPath+"/")
	edition := f.pack.Edition
	f.pack.Edition = "later"
	f.pack.Taxes.VAT.FrequencyGuard.Approver = "checker"
	f.pack.Taxes.VAT.FrequencyGuard.Chain[0].Role = "checker"
	f.pack.Taxes.VAT.FrequencyGuard.Chain[1].Role = "checker"
	f.act(t, tokenSupervisor, recommendCadence, 1, 200)
	requireEqual(t, "pinned edition", scalarString(t, f.store, "SELECT guard->>'pack_version' FROM vat_frequency_change WHERE reference=$1", ref), edition)
	requireEqual(t, "no early instruction", scalarInt(t, f.store, "SELECT count(*) FROM filing_frequency_instruction WHERE change_ref=$1", ref), 0)
	start := make(chan struct{})
	results := make(chan error, 2)
	for _, id := range []domain.PrincipalID{"first", "second"} {
		actor := testPrincipals()[commissionerToken]
		actor.ID = id
		go func() {
			<-start
			_, err := f.svc.changeFrequency(t.Context(), frequencyCommand{actor: actor, requestID: string(id), reference: ref, frequencyAction: frequencyAction{Action: approveCadence, ExpectedRevision: 2}})
			results <- err
		}()
	}
	close(start)
	a, b := <-results, <-results
	if a != nil {
		a, b = b, a
	}
	requireTrue(t, "one approval and one stale revision", a == nil && errors.Is(b, domain.ErrConflict))
	for _, check := range []struct {
		name, query string
		want        int64
	}{
		{"approved", "SELECT count(*) FROM vat_frequency_change WHERE reference=$1 AND state='approved' AND revision=3 AND decided_by IN ('first','second')", 1},
		{"history", "SELECT count(*) FROM history_record WHERE target=$1 AND action='frequency_approve'", 1},
		{"instruction", "SELECT count(*) FROM filing_frequency_instruction WHERE change_ref=$1", 1},
	} {
		requireEqual(t, check.name, scalarInt(t, f.store, check.query, ref), check.want)
	}
}

func TestE0gFrequencyVotesRequireIntactSubmittedChain(t *testing.T) {
	t.Parallel()
	supervisor := approval.Level{Role: "supervisor", Minimum: 1}
	final := approval.Level{Role: "commissioner", Minimum: 1}
	chain := []approval.Level{supervisor, final}
	for _, tc := range []struct {
		name, action, recommender string
		levels                    []approval.Level
		want                      error
	}{
		{"independent recommendation", recommendCadence, "reviewer", chain, nil},
		{"self recommendation", recommendCadence, "maker", chain, domain.ErrForbidden},
		{"missing schedule", recommendCadence, "reviewer", nil, domain.ErrForbidden},
		{"truncated schedule", recommendCadence, "reviewer", chain[:1], domain.ErrForbidden},
		{"wrong order", recommendCadence, "reviewer", []approval.Level{final, supervisor}, domain.ErrForbidden},
		{"missing recommendation", approveCadence, "", chain, domain.ErrForbidden},
		{"incomplete approval", approveCadence, "reviewer", []approval.Level{supervisor, final, final}, domain.ErrForbidden},
		{"independent rejection", rejectCadence, "reviewer", chain, nil},
	} {
		c := frequencyChange{proposer: "maker", recommender: tc.recommender, decider: "decider"}
		c.guard.Chain = tc.levels
		requireEqual(t, tc.name, c.evaluateFrequencyVotes(tc.action), tc.want)
	}
}
