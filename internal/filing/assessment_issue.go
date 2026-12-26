package filing

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/filing/formula"
)

// AssessmentIssue identifies a blocking rule without copying any captured values.
type AssessmentIssue struct {
	Rule    string `json:"rule"`
	Pointer string `json:"pointer"`
	Reason  string `json:"reason"`
}

func assessmentValues(pack *countrypack.Pack, def countrypack.ReturnDefinition,
	record assessmentVersionRecord, content ReturnVersionContent, inputs map[string]any, issues []api.FieldError,
) (map[string]any, []formula.RuleRow, []AssessmentIssue, error) {
	if record.channel != ReturnChannelCounter {
		if len(issues) > 0 {
			return nil, nil, nil, fmt.Errorf("stored content has %d invalid field(s)", len(issues))
		}
		computed, rules, err := formula.EvaluatePinned(FormulaDefinition(def), inputs, record.periodStart, formulaPolicy(pack))
		return computed, rules, nil, err
	}
	computed, rules, err := formula.EvaluateAvailablePinned(FormulaDefinition(def), inputs, record.periodStart, formulaPolicy(pack))
	if err != nil {
		return nil, nil, nil, err
	}
	validation, err := validateAvailableContent(def, pack, ReturnDraftContent{Fields: content.Fields, Schedules: content.Schedules}, inputs, computed, issues)
	if err != nil {
		return nil, nil, nil, err
	}
	return computed, rules, blockingIssues(def, validation.Issues), nil
}

func blockingIssues(def countrypack.ReturnDefinition, issues []api.FieldError) []AssessmentIssue {
	var failures []AssessmentIssue
	for _, issue := range issues {
		rule := issue.Reason
		for _, v := range def.Validations {
			if v.Reason == issue.Reason {
				rule = v.Kind
				break
			}
		}
		failures = append(failures, AssessmentIssue{Rule: rule, Pointer: issue.Pointer, Reason: issue.Reason})
	}
	return failures
}

func insertAssessmentIssues(ctx context.Context, tx pgx.Tx, v AssessmentView) error {
	for i, issue := range v.Issues {
		if _, err := tx.Exec(ctx, `INSERT INTO assessment_issue ("return",version_no,sequence,rule,pointer,reason)
   VALUES ($1,$2,$3,$4,$5,$6)`, v.Return, v.Version, i+1, issue.Rule, issue.Pointer, issue.Reason); err != nil {
			return fmt.Errorf("store blocking issue for %s/v%d: %w", v.Return, v.Version, err)
		}
	}
	return nil
}

func loadAssessmentIssues(ctx context.Context, q ViewQueryer, ref string, version int) ([]AssessmentIssue, error) {
	var issues []AssessmentIssue
	err := q.QueryRow(ctx, `SELECT jsonb_agg(jsonb_build_object('rule',rule,'pointer',pointer,'reason',reason) ORDER BY sequence)
  FROM assessment_issue WHERE "return"=$1 AND version_no=$2`, ref, version).Scan(&issues)
	if err != nil {
		return nil, fmt.Errorf("read assessment issues: %w", err)
	}
	if len(issues) == 0 {
		return nil, fmt.Errorf("failed assessment %s/v%d has no issues", ref, version)
	}
	return issues, nil
}
