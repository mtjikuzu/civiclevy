package payments

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

const (
	planTestError        = "plan set-off test failure"
	planTestPlanRef      = "PLAN-1"
	planTestLiabilityRef = "LIA-1"
	planTestPlanColumns  = 29
	planTestPlanSQL      = "FROM payments.plan"
	planTestInstSQL      = "FROM payments.plan_instalment"
	planTestLiabSQL      = "FROM payments.liability_fact"
	planTestSetOffSQL    = "FROM payments.refund_set_off"
)

type planTestTx struct {
	pgx.Tx
	query func(string) (pgx.Rows, error)
	row   func(string) pgx.Row
}

func (t planTestTx) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	return t.query(sql)
}

func (t planTestTx) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	return t.row(sql)
}

type planTestRows struct {
	pgx.Rows
	rows    [][]any
	index   int
	scanErr error
	rowErr  error
}

func (r *planTestRows) Close() {}

func (r *planTestRows) Next() bool {
	if r.index >= len(r.rows) {
		return false
	}
	r.index++
	return true
}

func (r *planTestRows) Err() error { return r.rowErr }

func (r *planTestRows) Scan(dest ...any) error {
	if r.scanErr != nil {
		return r.scanErr
	}
	row := r.rows[r.index-1]
	for index, raw := range row {
		if index >= len(dest) {
			break
		}
		if err := assignPlanTestScan(dest[index], raw); err != nil {
			return err
		}
	}
	return nil
}

func assignPlanTestScan(dest, raw any) error {
	target := reflect.ValueOf(dest)
	if target.Kind() != reflect.Pointer || target.IsNil() {
		return fmt.Errorf("plan test scan target %T is not a pointer", dest)
	}
	value := reflect.ValueOf(raw)
	if !value.IsValid() {
		target.Elem().SetZero()
		return nil
	}
	if value.Type().AssignableTo(target.Elem().Type()) {
		target.Elem().Set(value)
		return nil
	}
	if value.Type().ConvertibleTo(target.Elem().Type()) {
		target.Elem().Set(value.Convert(target.Elem().Type()))
		return nil
	}
	return fmt.Errorf("cannot assign %T to %s", raw, target.Elem().Type())
}

type planTestRow struct {
	state    string
	currency string
	err      error
}

func (r planTestRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) != planTestPlanColumns {
		return fmt.Errorf("unexpected plan row column count %d", len(dest))
	}
	for _, item := range dest {
		target := reflect.ValueOf(item)
		target.Elem().SetZero()
	}
	*dest[0].(*string) = planTestPlanRef
	*dest[5].(*string) = r.currency
	*dest[6].(*int) = 2
	*dest[15].(*string) = r.state
	*dest[21].(*[]string) = []string{planTestLiabilityRef}
	return nil
}

func planTestQuery(fail string, rows map[string][][]any) func(string) (pgx.Rows, error) {
	return func(sql string) (pgx.Rows, error) {
		if fail != "" && strings.Contains(sql, fail) {
			return nil, errors.New(planTestError)
		}
		for marker, values := range rows {
			if strings.Contains(sql, marker) {
				return &planTestRows{rows: values}, nil
			}
		}
		return &planTestRows{}, nil
	}
}

func planTestActiveRow(string) pgx.Row {
	return planTestRow{state: PlanStateActive, currency: "example"}
}

func TestPlanSetOffQueryErrorsAreReturned(t *testing.T) {
	t.Parallel()
	failure := errors.New(planTestError)
	planRows := map[string][][]any{planTestPlanSQL: {{planTestPlanRef}}}
	tx := planTestTx{
		row: func(string) pgx.Row { return planTestRow{err: failure} },
		query: func(string) (pgx.Rows, error) {
			return nil, failure
		},
	}
	if err := reducePlansForSetOff(t.Context(), tx, watchDay(t, watchBaseDay),
		[]string{planTestLiabilityRef}); err == nil || !strings.Contains(err.Error(), planTestError) {
		t.Fatalf("plan reference query error = %v", err)
	}
	tx.query = planTestQuery("", planRows)
	if err := reducePlansForSetOff(t.Context(), tx, watchDay(t, watchBaseDay),
		[]string{planTestLiabilityRef}); err == nil || !strings.Contains(err.Error(), planTestError) {
		t.Fatalf("plan reduction error = %v", err)
	}
}

func planTestInstalmentRows() [][]any {
	return [][]any{{watchPlanRef, 1, "2027-01-01", int64(10000), int64(500)}}
}

func planTestInstalmentRowsQuery() map[string][][]any {
	return map[string][][]any{planTestInstSQL: planTestInstalmentRows()}
}

func planTestSettlementScanQuery(sql string) (pgx.Rows, error) {
	if strings.Contains(sql, planTestInstSQL) {
		return &planTestRows{rows: planTestInstalmentRows()}, nil
	}
	return &planTestRows{rows: [][]any{{planTestLiabilityRef, "open"}},
		scanErr: errors.New(planTestError)}, nil
}

func planTestSettlementRowsQuery(sql string) (pgx.Rows, error) {
	if strings.Contains(sql, planTestInstSQL) {
		return &planTestRows{rows: planTestInstalmentRows()}, nil
	}
	return &planTestRows{rowErr: errors.New(planTestError)}, nil
}

func planTestSetOffCollectQuery(sql string) (pgx.Rows, error) {
	if strings.Contains(sql, planTestInstSQL) {
		return &planTestRows{rows: planTestInstalmentRows()}, nil
	}
	if strings.Contains(sql, planTestLiabSQL) {
		return &planTestRows{}, nil
	}
	return &planTestRows{rows: [][]any{{planTestLiabilityRef}},
		scanErr: errors.New(planTestError)}, nil
}

func TestReducePlanForSetOffReturnsLoaderFailures(t *testing.T) {
	t.Parallel()
	failure := errors.New(planTestError)
	settlementRows := planTestInstalmentRowsQuery()
	settlementRows[planTestLiabSQL] = [][]any{}
	cases := []struct {
		name  string
		row   func(string) pgx.Row
		query func(string) (pgx.Rows, error)
	}{
		{"lock", func(string) pgx.Row { return planTestRow{err: failure} }, planTestQuery("", nil)},
		{"instalments", planTestActiveRow, planTestQuery(planTestInstSQL, nil)},
		{"settlement query", planTestActiveRow, planTestQuery(planTestLiabSQL, planTestInstalmentRowsQuery())},
		{"settlement scan", planTestActiveRow, planTestSettlementScanQuery},
		{"settlement rows", planTestActiveRow, planTestSettlementRowsQuery},
		{"set-off query", planTestActiveRow, planTestQuery(planTestSetOffSQL, settlementRows)},
		{"set-off collect", planTestActiveRow, planTestSetOffCollectQuery},
		{"reduction", func(string) pgx.Row {
			return planTestRow{state: PlanStateActive, currency: " "}
		}, planTestQuery("", planTestInstalmentRowsQuery())},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tx := planTestTx{row: tc.row, query: tc.query}
			if err := reducePlanForSetOff(t.Context(), tx, planTestPlanRef,
				watchDay(t, watchBaseDay)); err == nil {
				t.Fatal("reduction succeeded")
			}
		})
	}
}

func TestPlanSetOffLoadersAcceptNoReferences(t *testing.T) {
	t.Parallel()
	settlements, err := loadPlanLiabilitySettlements(t.Context(), nil, nil)
	if err != nil || len(settlements) != 0 {
		t.Fatalf("empty settlements = %v, %v", settlements, err)
	}
	setOffs, err := loadPlanSetOffRefs(t.Context(), nil, nil)
	if err != nil || len(setOffs) != 0 {
		t.Fatalf("empty set-offs = %v, %v", setOffs, err)
	}
	const scanText = "scan-text"
	if assignPlanTestScan(1, scanText) == nil {
		t.Fatal("non-pointer scan assignment succeeded")
	}
	if err := assignPlanTestScan(new(string), scanText); err != nil {
		t.Fatalf("string scan assignment failed: %v", err)
	}
	if err := assignPlanTestScan(new(*string), nil); err != nil {
		t.Fatalf("nil scan assignment failed: %v", err)
	}
	if assignPlanTestScan(new(int), scanText) == nil {
		t.Fatal("string to int unexpectedly converted")
	}
}
