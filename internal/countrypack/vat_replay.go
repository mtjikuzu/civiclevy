package countrypack

import (
	"cmp"
	"errors"
	"slices"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
)

// ErrReplayUnavailable means the historical basis cannot be verified.
var ErrReplayUnavailable = errors.New("VAT decision replay unavailable")

// VATRecord retains the evaluator inputs independently of mutable profile data.
// Only the codes of sibling choices can influence prerequisites.
type VATRecord struct {
	TaxDecision
	Day                string
	RowID              string
	Facts              TaxChoiceFacts
	Choice             TaxChoice
	AvailableTypes     []string
	Channel            string
	BackdateAuthorized bool
	Amendment          bool
}

// VATRecords collects decisions for a single write without changing the public preview.
type VATRecords []VATRecord

// Capture is an EvalOption for a command that persists eligibility decisions.
func (records *VATRecords) Capture(cfg *evalConfig) { cfg.records = records }

func (p *Pack) captureVAT(d TaxDecision, choice TaxChoice, facts TaxChoiceFacts, batch []TaxChoice, cfg evalConfig) {
	day := cmp.Or(cfg.evaluationDay, facts.Today)
	row, err := p.vatRows().Lookup(p, day)
	if err != nil {
		return
	}
	available := slices.Clone(cfg.availableTypes)
	if !cfg.preview {
		for _, sibling := range batch {
			available = append(available, sibling.Type)
		}
	}
	*cfg.records = append(*cfg.records, VATRecord{
		TaxDecision: d, Day: day, RowID: row.ID, Facts: facts, Choice: choice,
		AvailableTypes: available, Channel: cfg.evidenceChannel, BackdateAuthorized: cfg.backdateAuthorized, Amendment: cfg.amendment,
	})
}

// Replay uses only the archived edition and the original evaluation clock.
func (r VATRecord) Replay(data []byte, checksum string) (TaxDecision, error) {
	day, err := time.Parse(time.DateOnly, r.Day)
	if err != nil || len(data) == 0 {
		return TaxDecision{}, ErrReplayUnavailable
	}
	p, err := Load(data, clock.NewFixedClock(day))
	if err != nil || p.Checksum() != checksum || p.Edition != r.PackVersion {
		return TaxDecision{}, ErrReplayUnavailable
	}
	var records VATRecords
	got := p.evaluateChoice(r.Choice, r.Facts, nil, evalConfig{
		records: &records, evaluationDay: r.Day, evidenceChannel: r.Channel,
		availableTypes: r.AvailableTypes, backdateAuthorized: r.BackdateAuthorized, amendment: r.Amendment,
	})
	if len(records) != 1 || records[0].RowID != r.RowID || got.RuleID != r.RuleID || got.Outcome != r.Outcome || !slices.Equal(got.Reasons, r.Reasons) {
		return TaxDecision{}, ErrReplayUnavailable
	}
	return got, nil
}
