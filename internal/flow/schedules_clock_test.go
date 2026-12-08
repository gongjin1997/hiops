package flow

import (
	"testing"
	"time"
)

func TestScheduleCalendarDST(t *testing.T) {
	if _, err := NewScheduleCalendar("once", "America/New_York", "2025-03-09T02:30"); err == nil {
		t.Fatal("accepted a nonexistent civil time")
	}
	calendar, err := NewScheduleCalendar("daily", "America/New_York", "2025-03-08T02:30")
	if err != nil {
		t.Fatal(err)
	}
	first := calendar.nextAfter(time.Time{})
	if first.Format(time.RFC3339) != "2025-03-08T07:30:00Z" || calendar.nextAfter(first).Format(time.RFC3339) != "2025-03-10T06:30:00Z" {
		t.Fatal("spring gap was not skipped")
	}
	calendar, err = NewScheduleCalendar("daily", "America/New_York", "2025-11-02T01:30")
	if err != nil {
		t.Fatal(err)
	}
	first = calendar.nextAfter(time.Time{})
	if first.Format(time.RFC3339) != "2025-11-02T05:30:00Z" || calendar.nextAfter(first).Format(time.RFC3339) != "2025-11-03T06:30:00Z" {
		t.Fatal("fall overlap was not resolved once at its earliest instant")
	}
	if _, err := NewScheduleCalendar("daily", "Local", "2025-11-02T01:30"); err == nil {
		t.Fatal("accepted an environment-dependent clock")
	}
}

func TestScheduleMisfireWindow(t *testing.T) {
	c, err := NewScheduleCalendar("daily", "Asia/Tokyo", "2028-01-01T10:00")
	if err != nil {
		t.Fatal(err)
	}
	first := c.nextAfter(time.Time{})
	last := first.AddDate(0, 0, 3)
	for _, tc := range []struct {
		name     string
		now      time.Time
		policy   string
		eligible time.Time
		through  time.Time
	}{
		{"grace inclusive", last.Add(time.Minute), "skip", last, last.AddDate(0, 0, -1)},
		{"all missed", last.Add(time.Minute + time.Second), "skip", time.Time{}, last},
		{"coalesced latest", last.Add(3 * time.Hour), "latest", last, last.AddDate(0, 0, -1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := c.due(first, tc.now, tc.policy)
			if !got.eligible.Equal(tc.eligible) || !got.skippedThrough.Equal(tc.through) || !got.next.Equal(last.AddDate(0, 0, 1)) {
				t.Fatalf("due=%+v", got)
			}
		})
	}
}
