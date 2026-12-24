package service

import (
	"testing"
	"time"

	"github.com/basketikun/chatgpt2api/internal/repository"
)

func stamp(at time.Time) *string {
	value := at.UTC().Format(time.RFC3339)
	return &value
}

func TestRefreshKeepaliveSchedule(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	old, recent := stamp(now.Add(-72*time.Hour)), stamp(now.Add(-time.Hour))
	for _, tc := range []struct {
		name string
		item repository.Account
		due  bool
	}{
		{"missing timestamp", repository.Account{}, true},
		{"three day boundary", repository.Account{LastRefreshAt: old}, true},
		{"recent refresh overrides creation", repository.Account{CreatedAt: *old, LastRefreshAt: recent}, false},
		{"fallback to creation", repository.Account{CreatedAt: *recent, LastRefreshAt: stringPointer("invalid")}, false},
		{"quota reset independent", repository.Account{ResetAfter: old, LastRefreshAt: recent}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if refreshKeepaliveDue(tc.item, now) != tc.due {
				t.Fatalf("expected due=%v", tc.due)
			}
		})
	}
}
