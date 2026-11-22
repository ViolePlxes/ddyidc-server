package service

import "testing"

func TestValidateRateLimitBounds(t *testing.T) {
	valid := []struct{ interval, queue int }{
		{2000, 60000},
		{0, 60000},
		{2000, 0},
		{600000, 600000},
	}
	for _, c := range valid {
		if err := validateRateLimit(c.interval, c.queue); err != nil {
			t.Fatalf("validateRateLimit(%d,%d)=%v want nil", c.interval, c.queue, err)
		}
	}
	invalid := []struct{ interval, queue int }{
		{-1, 60000},
		{600001, 60000},
		{2000, -1},
		{2000, 600001},
	}
	for _, c := range invalid {
		if err := validateRateLimit(c.interval, c.queue); err == nil {
			t.Fatalf("validateRateLimit(%d,%d) accepted out-of-range", c.interval, c.queue)
		}
	}
}
