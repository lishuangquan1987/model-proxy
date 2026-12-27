package core

import "testing"

func TestEffortForBudget(t *testing.T) {
	cases := []struct {
		name    string
		budget  int
		allowed []string
		want    string
	}{
		{"zero", 0, nil, ""},
		{"unrestricted low", 1000, nil, "low"},
		{"unrestricted medium", 2048, nil, "medium"},
		{"unrestricted high", 16000, nil, "high"},
		{"unrestricted xhigh", 40000, nil, "xhigh"},
		{"unrestricted max", 100000, nil, "max"},
		{"allowed exact", 2048, []string{"low", "medium", "high"}, "medium"},
		{"nearest higher", 1000, []string{"high"}, "high"},
		{"tie keeps first allowed", 3000, []string{"low", "high"}, "low"},
		{"unknown allowed ignored", 100000, []string{"mystery", "xhigh"}, "xhigh"},
		{"only unknown allowed", 5000, []string{"mystery"}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := EffortForBudget(tc.budget, tc.allowed); got != tc.want {
				t.Fatalf("EffortForBudget(%d, %v) = %q, want %q", tc.budget, tc.allowed, got, tc.want)
			}
		})
	}
}
