package countrypack

import (
	"encoding/json"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/approval"
)

func loadSchedule(t *testing.T, schedule string) (*Pack, error) {
	t.Helper()
	return loadMutated(t, func(m map[string]any) {
		m["approvalSchedules"] = map[string]any{"synthetic": json.RawMessage(schedule)}
	})
}

func TestPackApprovalBandBoundary(t *testing.T) {
	t.Parallel()
	p, err := loadSchedule(t, `{"bands":[
 {"from":"0","until":"100","chain":[{"role":"checker","minimum":1}]},
 {"from":"100","chain":[{"role":"supervisor","minimum":1},{"role":"checker","minimum":2}]}
 ]}`)
	if err != nil {
		t.Fatal(err)
	}
	for amount, role := range map[string]string{"99.99": "checker", "100": "supervisor", "100.01": "supervisor"} {
		m, err := p.Money(amount)
		if err != nil {
			t.Fatal(err)
		}
		r, err := p.ApprovalReview("synthetic")
		if err != nil {
			t.Fatal(err)
		}
		r.Amount = &m
		r.Maker = "author"
		got, err := r.Evaluate(nil)
		if err != nil || got.NextRole != role {
			t.Fatalf("%s: %+v, %v", amount, got, err)
		}
	}
	if _, err := p.ApprovalReview("unknown"); err == nil {
		t.Fatal("missing schedule accepted")
	}
}

func TestPackApprovalChain(t *testing.T) {
	t.Parallel()
	p, err := loadSchedule(t, `{"chain":[{"role":"checker","minimum":1}]}`)
	if err != nil {
		t.Fatal(err)
	}
	r, err := p.ApprovalReview("synthetic")
	if err != nil {
		t.Fatal(err)
	}
	r.Maker = "author"
	got, err := r.Evaluate([]approval.Vote{{Signer: "a", Role: "checker"}})
	if err != nil || !got.Complete {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestInvalidApprovalScheduleRefusesLoad(t *testing.T) {
	t.Parallel()
	for name, schedule := range map[string]string{
		"unknown role":   `{"chain":[{"role":"unknown","minimum":1}]}`,
		"missing quorum": `{"chain":[{"role":"checker"}]}`,
		"empty":          `{}`,
		"mixed":          `{"chain":[{"role":"checker","minimum":1}],"bands":[]}`,
		"bad lower":      `{"bands":[{"from":"-1","chain":[{"role":"checker","minimum":1}]}]}`,
		"bad upper":      `{"bands":[{"from":"0","until":"1.001","chain":[{"role":"checker","minimum":1}]}]}`,
		"overlap":        `{"bands":[{"from":"0","until":"101","chain":[{"role":"checker","minimum":1}]},{"from":"100","chain":[{"role":"supervisor","minimum":2}]}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := loadSchedule(t, schedule); err == nil {
				t.Fatal("loaded invalid schedule")
			}
		})
	}
}

func TestAccountingSchedulesRequireAnAuthorizedChain(t *testing.T) {
	t.Parallel()
	for _, schedule := range []string{
		`{}`, `{" ":{"chain":[{"role":"chief_accountant","minimum":1}]}}`,
		`{"sample":{"chain":[{"role":"accounting_officer","minimum":1}]}}`,
		`{"sample":{"bands":[{"from":"0","chain":[]}]}}`,
	} {
		_, err := loadMutated(t, func(m map[string]any) { m["accounting"].(map[string]any)["approvals"] = json.RawMessage(schedule) })
		if err == nil {
			t.Errorf("accepted %s", schedule)
		}
	}
	p, err := loadMutated(t, func(m map[string]any) {
		m["accounting"].(map[string]any)["approvals"] = json.RawMessage(`{"sample":{"chain":[{"role":"chief_accountant","minimum":2}]}}`)
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.AccountingApproval("unknown"); err == nil {
		t.Fatal("missing policy accepted")
	}
}
