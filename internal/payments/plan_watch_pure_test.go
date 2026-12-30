package payments

import (
	"testing"
	"time"
)

func watchItem(number int, due string, settled bool, settledOn string) planWatchInstalment {
	return planWatchInstalment{Number: number, DueDate: due, CapitalMinor: 10000,
		InterestMinor: 500, Settled: settled, SettledOn: settledOn}
}

func TestDecidePlanWatchRemindsAndWarns(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name          string
		state         string
		items         []planWatchInstalment
		day           string
		wantState     string
		wantWarning   int
		wantReminders []int
	}{
		{"active due today stays active", PlanStateActive,
			[]planWatchInstalment{watchItem(1, "2027-01-01", false, "")}, "2027-01-01",
			PlanStateActive, 0, nil},
		{"active overdue enters grace", PlanStateActive,
			[]planWatchInstalment{watchItem(1, "2027-01-01", false, "")}, "2027-01-02",
			PlanStateInGrace, 1, nil},
		{"active settled overdue stays active", PlanStateActive,
			[]planWatchInstalment{watchItem(1, "2027-01-01", true, "2027-01-01")}, "2027-01-02",
			PlanStateActive, 0, nil},
		{"active reminds seven days before", PlanStateActive,
			[]planWatchInstalment{watchItem(2, "2027-01-15", false, "")}, "2027-01-08",
			PlanStateActive, 0, []int{2}},
		{"settled instalment is not reminded", PlanStateActive,
			[]planWatchInstalment{watchItem(2, "2027-01-15", true, "2027-01-01")}, "2027-01-08",
			PlanStateActive, 0, nil},
		{"active warns and reminds on same day", PlanStateActive,
			[]planWatchInstalment{watchItem(1, "2027-01-01", false, ""),
				watchItem(2, "2027-01-15", false, "")}, "2027-01-08",
			PlanStateInGrace, 1, []int{2}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := decidePlanWatch(tc.state, tc.items, tc.day, 14, 7)
			if err != nil || got.NextState != tc.wantState {
				t.Fatalf("decision = %+v, %v; want state %s", got, err, tc.wantState)
			}
			if tc.wantWarning == 0 && got.Warning != nil {
				t.Fatalf("unexpected warning = %+v", got.Warning)
			}
			if tc.wantWarning != 0 && (got.Warning == nil || got.Warning.Number != tc.wantWarning) {
				t.Fatalf("warning = %+v, want instalment %d", got.Warning, tc.wantWarning)
			}
			assertWatchReminders(t, got.Reminders, tc.wantReminders)
		})
	}
}

func assertWatchReminders(t *testing.T, got []planWatchInstalment, want []int) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("reminders = %+v, want instalments %v", got, want)
	}
	for index, number := range want {
		if got[index].Number != number {
			t.Fatalf("reminder %d = %+v, want instalment %d", index, got[index], number)
		}
	}
}

func TestDecidePlanWatchRestoresOnlyInsideGrace(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		items     []planWatchInstalment
		day       string
		wantState string
	}{
		{"settled inside grace restores", []planWatchInstalment{
			watchItem(1, "2027-01-01", true, "2027-01-10")}, "2027-01-10", PlanStateActive},
		{"settled on grace boundary restores", []planWatchInstalment{
			watchItem(1, "2027-01-01", true, "2027-01-15")}, "2027-01-15", PlanStateActive},
		{"settled after grace stays in grace", []planWatchInstalment{
			watchItem(1, "2027-01-01", true, "2027-01-16")}, "2027-01-16", PlanStateInGrace},
		{"unsettled overdue stays in grace", []planWatchInstalment{
			watchItem(1, "2027-01-01", false, "")}, "2027-01-10", PlanStateInGrace},
		{"settled without day stays in grace", []planWatchInstalment{
			watchItem(1, "2027-01-01", true, "")}, "2027-01-10", PlanStateInGrace},
		{"future instalment does not block restore", []planWatchInstalment{
			watchItem(1, "2027-01-01", true, "2027-01-10"),
			watchItem(2, "2027-01-15", false, "")}, "2027-01-10", PlanStateActive},
		{"another overdue unsettled stays in grace", []planWatchInstalment{
			watchItem(1, "2027-01-01", true, "2027-01-10"),
			watchItem(2, "2027-01-05", false, "")}, "2027-01-10", PlanStateInGrace},
		{"none overdue stays in grace", []planWatchInstalment{
			watchItem(1, "2027-01-20", false, "")}, "2027-01-10", PlanStateInGrace},
		{"future reminder still sent in grace", []planWatchInstalment{
			watchItem(1, "2027-01-01", true, "2027-01-10"),
			watchItem(2, "2027-01-17", false, "")}, "2027-01-10", PlanStateActive},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := decidePlanWatch(PlanStateInGrace, tc.items, tc.day, 14, 7)
			if err != nil || got.NextState != tc.wantState {
				t.Fatalf("decision = %+v, %v; want state %s", got, err, tc.wantState)
			}
			if tc.name == "future reminder still sent in grace" && len(got.Reminders) != 1 {
				t.Fatalf("reminders = %+v, want one", got.Reminders)
			}
		})
	}
}

func TestDecidePlanWatchRejectsInvalidInput(t *testing.T) {
	t.Parallel()
	items := []planWatchInstalment{watchItem(1, "2027-01-01", false, "")}
	cases := []struct {
		name         string
		state        string
		items        []planWatchInstalment
		day          string
		graceDays    int
		reminderDays int
	}{
		{"invalid day", PlanStateActive, items, "01-01-2027", 14, 7},
		{"negative grace", PlanStateActive, items, "2027-01-01", -1, 7},
		{"zero reminder", PlanStateActive, items, "2027-01-01", 14, 0},
		{"invalid due day", PlanStateActive, []planWatchInstalment{watchItem(1, "bad", false, "")}, "2027-01-01", 14, 7},
		{"invalid settled day", PlanStateInGrace, []planWatchInstalment{watchItem(1, "2027-01-01", true, "bad")},
			"2027-01-10", 14, 7},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := decidePlanWatch(tc.state, tc.items, tc.day, tc.graceDays, tc.reminderDays); err == nil {
				t.Fatal("invalid plan watch input accepted")
			}
		})
	}
}

func TestPlanWatchPureHelpersRejectMalformedDays(t *testing.T) {
	t.Parallel()
	invalid := []planWatchInstalment{watchItem(1, "bad", false, "")}
	got, err := decidePlanWatch("draft", nil, "2027-01-01", 14, 7)
	if err != nil || got.NextState != "draft" {
		t.Fatalf("draft decision = %+v, %v", got, err)
	}
	if _, err := decidePlanWatch("other", invalid, "2027-01-01", 14, 7); err == nil {
		t.Fatal("reminder with invalid due day accepted")
	}
	if _, err := planGraceCleared(invalid, "2027-01-10", 14); err == nil {
		t.Fatal("grace check with invalid due day accepted")
	}
	settled := []planWatchInstalment{watchItem(1, "bad", true, "2027-01-10")}
	if _, err := planInstalmentWithinGrace(settled[0], 14); err == nil {
		t.Fatal("grace day with invalid due day accepted")
	}
	if _, err := planAddDays("bad", 1); err == nil {
		t.Fatal("invalid day shifted")
	}
	if err := (PlanWatch{}).publishPlanWarning(t.Context(), nil,
		Plan{Currency: " "}, watchItem(1, "2027-01-01", false, ""), 2, time.Time{}); err == nil {
		t.Fatal("malformed warning amount accepted")
	}
}

func TestPlanWatchAmountFormatsInstalmentTotal(t *testing.T) {
	t.Parallel()
	plan := Plan{Currency: "example"}
	got, err := planWatchAmount(plan, watchItem(1, "2027-01-01", false, ""), 2)
	if err != nil || got != "105.00" {
		t.Fatalf("amount = %q, %v; want 105.00", got, err)
	}
	invalid := Plan{Currency: " "}
	if _, err := planWatchAmount(invalid, watchItem(1, "2027-01-01", false, ""), 2); err == nil {
		t.Fatal("blank currency amount accepted")
	}
}
