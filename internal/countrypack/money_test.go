package countrypack

import "testing"

// TestParseMoneyMinor proves exact decimal parsing and precision rejection.
func TestParseMoneyMinor(t *testing.T) {
	t.Parallel()
	_ = t.Context()

	tests := []struct {
		name    string
		in      string
		want    int64
		wantErr bool
	}{
		{name: "whole", in: "100000", want: 10000000},
		{name: "two decimals", in: "100000.00", want: 10000000},
		{name: "one decimal", in: "5.5", want: 550},
		{name: "zero", in: "0.00", want: 0},
		{name: "excess precision", in: "1.001", wantErr: true},
		{name: "empty", in: "", wantErr: true},
		{name: "negative", in: "-1", wantErr: true},
		{name: "letters", in: "abc", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_ = t.Context()
			got, err := parseMoneyMinor(tt.in, 2)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("parseMoneyMinor(%q) = %d, want error", tt.in, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseMoneyMinor(%q) error = %v", tt.in, err)
			}
			if got != tt.want {
				t.Fatalf("parseMoneyMinor(%q) = %d, want %d", tt.in, got, tt.want)
			}
		})
	}
}
