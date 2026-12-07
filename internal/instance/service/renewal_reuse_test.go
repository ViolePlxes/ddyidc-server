package instance

import "testing"

// A small price drift keeps the customer on the same order; anything larger rebuilds it.
func TestRenewalReuseTolerance(t *testing.T) {
	cases := []struct {
		name     string
		previous int64
		next     int64
		want     bool
	}{
		{"identical", 4000, 4000, true},
		{"three percent up", 4000, 4120, true},
		{"five percent boundary", 4000, 4200, true},
		{"six percent up", 4000, 4240, false},
		{"new price lower by five percent", 4200, 4000, true},
		{"new price lower by twenty percent", 5000, 4000, false},
		{"zero new amount", 4000, 0, false},
		{"zero previous amount", 0, 4000, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := withinRenewalReuseTolerance(tc.previous, tc.next); got != tc.want {
				t.Fatalf("withinRenewalReuseTolerance(%d,%d) = %v, want %v", tc.previous, tc.next, got, tc.want)
			}
		})
	}
}
