package calc

import "testing"

func TestParseSetOffOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		order   string
		want    string
		wantErr bool
	}{
		{"empty defaults to account order", "", SetOffOrderAccountOrder, false},
		{"account order", SetOffOrderAccountOrder, SetOffOrderAccountOrder, false},
		{"oldest due first", SetOffOrderOldestDueFirst, SetOffOrderOldestDueFirst, false},
		{"unknown order", "newest_first", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := ParseSetOffOrder(tc.order)
			if (err != nil) != tc.wantErr || got != tc.want {
				t.Fatalf("ParseSetOffOrder(%q) = %q, %v; want %q, error %t", tc.order, got, err, tc.want, tc.wantErr)
			}
		})
	}
}

func TestParseSetOffPlanInstalments(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		value   string
		want    string
		wantErr bool
	}{
		{"empty defaults to excluded", "", SetOffPlanInstalmentsExcluded, false},
		{"excluded", SetOffPlanInstalmentsExcluded, SetOffPlanInstalmentsExcluded, false},
		{"tail first", SetOffPlanInstalmentsTailFirst, SetOffPlanInstalmentsTailFirst, false},
		{"unknown rule", "head_first", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := ParseSetOffPlanInstalments(tc.value)
			if (err != nil) != tc.wantErr || got != tc.want {
				t.Fatalf("ParseSetOffPlanInstalments(%q) = %q, %v; want %q, error %t", tc.value, got, err, tc.want, tc.wantErr)
			}
		})
	}
}

func TestStatuteBarred(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		due     string
		on      string
		years   int
		want    bool
		wantErr bool
	}{
		{"older than five years", "2019-02-16", "2026-02-16", 5, true, false},
		{"younger than five years", "2025-02-16", "2026-02-16", 5, false, false},
		{"exact anniversary", "2021-02-16", "2026-02-16", 5, false, false},
		{"one day past five years", "2021-02-15", "2026-02-16", 5, true, false},
		{"due today with zero years", "2026-02-16", "2026-02-16", 0, false, false},
		{"due yesterday with zero years", "2026-02-15", "2026-02-16", 0, true, false},
		{"negative years", "2021-02-16", "2026-02-16", -1, false, true},
		{"invalid due day", "2026-02-30", "2026-02-16", 5, false, true},
		{"invalid reference day", "2021-02-16", "not-a-day", 5, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := StatuteBarred(tc.due, tc.on, tc.years)
			if (err != nil) != tc.wantErr || got != tc.want {
				t.Fatalf("StatuteBarred(%q, %q, %d) = %t, %v; want %t, error %t",
					tc.due, tc.on, tc.years, got, err, tc.want, tc.wantErr)
			}
		})
	}
}
