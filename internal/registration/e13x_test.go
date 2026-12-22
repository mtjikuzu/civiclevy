package registration

import (
	"net/http"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

func TestE13xReassessmentRetainsSourceAtRevision(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	e2mForceReview(s)
	approved := completeIndividualProfile(t, s, microInformalProfile())
	e5aExec(t, s, `INSERT INTO segmentation_assessment (party, assessed_turnover, tax_paid) VALUES ($1, 10000000, 110000)`, approved.Party)
	amended := microInformalProfile()
	amended["annual_turnover"] = "60000.00"
	draft := createDraft(t, s, tokenOwner, "individual", "profile_amendment", amended)
	assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 1, ""), http.StatusOK)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(draft.Reference), reviewApproveBody(t, 1), ""), http.StatusOK)
	view := readSegmentationView(t, s, tokenAuditorA, approved.Taxpayer.TIN)
	if len(view.History) != 2 || view.History[0].Size != countrypack.SizeMicro || view.Current.SizeDecision.Size != countrypack.SizeLarge || view.Current.ServiceGroupDecision.ServiceGroup != countrypack.ServiceGroupLarge {
		t.Fatal(view)
	}
	record := readSegmentationRecord(t, s, tokenMakerA, approved.Taxpayer.TIN, 2)
	for _, c := range record.Comparisons {
		if c.Fact == "assessed_turnover" && c.Value == "10000000" && c.Met {
			return
		}
	}
	t.Fatal(record)
}
