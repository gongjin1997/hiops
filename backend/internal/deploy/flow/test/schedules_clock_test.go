package flow_test

import (
	"hiops/internal/deploy/flow"
	"strings"
	"testing"
	"time"
)

func TestScheduleCalendarDST(t *testing.T) {
	if _, err := flow.NewScheduleCalendar("once", "America/New_York", "2025-03-09T02:30"); err == nil {
		t.Fatal("accepted a nonexistent civil time")
	}
	calendar, err := flow.NewScheduleCalendar("daily", "America/New_York", "2025-03-08T02:30")
	if err != nil {
		t.Fatal(err)
	}
	first := calendar.NextAfter(time.Time{})
	if first.Format(time.RFC3339) != "2025-03-08T07:30:00Z" || calendar.NextAfter(first).Format(time.RFC3339) != "2025-03-10T06:30:00Z" {
		t.Fatal("spring gap was not skipped")
	}
	calendar, err = flow.NewScheduleCalendar("daily", "America/New_York", "2025-11-02T01:30")
	if err != nil {
		t.Fatal(err)
	}
	first = calendar.NextAfter(time.Time{})
	if first.Format(time.RFC3339) != "2025-11-02T05:30:00Z" || calendar.NextAfter(first).Format(time.RFC3339) != "2025-11-03T06:30:00Z" {
		t.Fatal("fall overlap was not resolved once at its earliest instant")
	}
	if _, err := flow.NewScheduleCalendar("daily", "Local", "2025-11-02T01:30"); err == nil {
		t.Fatal("accepted an environment-dependent clock")
	}
}

func TestScheduleMisfireWindow(t *testing.T) {
	c, err := flow.NewScheduleCalendar("daily", "Asia/Tokyo", "2028-01-01T10:00")
	if err != nil {
		t.Fatal(err)
	}
	first := c.NextAfter(time.Time{})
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
			got := c.Due(first, tc.now, tc.policy)
			if !got.Eligible.Equal(tc.eligible) || !got.SkippedThrough.Equal(tc.through) || !got.Next.Equal(last.AddDate(0, 0, 1)) {
				t.Fatalf("due=%+v", got)
			}
		})
	}
}

func TestScheduleCalendarWeeklyFirstAndYearBoundary(t *testing.T) {
	// Regular cross-year weekly repeat (2025-12-29 Monday -> 2026-01-05 Monday in Asia/Shanghai).
	c, err := flow.NewScheduleCalendar("weekly", "Asia/Shanghai", "2025-12-29T09:15")
	if err != nil {
		t.Fatalf("NewScheduleCalendar weekly failed: %v", err)
	}
	first := c.NextAfter(time.Time{})
	if got := first.Format(time.RFC3339); got != "2025-12-29T01:15:00Z" {
		t.Fatalf("first = %s, want 2025-12-29T01:15:00Z", got)
	}
	// Any instant strictly before first (different weekday or 1ns before) yields first.
	for _, probe := range []time.Time{
		time.Date(2025, 12, 20, 0, 0, 0, 0, time.UTC),
		first.Add(-time.Nanosecond),
	} {
		if got := c.NextAfter(probe); !got.Equal(first) {
			t.Fatalf("NextAfter(%s) = %s, want first %s", probe.Format(time.RFC3339Nano), got.Format(time.RFC3339Nano), first.Format(time.RFC3339))
		}
	}
	second := c.NextAfter(first)
	if got := second.Format(time.RFC3339); got != "2026-01-05T01:15:00Z" {
		t.Fatalf("second = %s, want 2026-01-05T01:15:00Z", got)
	}
	// Mid-week probe between week 0 and week 1 resolves to week 1.
	mid := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	if got := c.NextAfter(mid); !got.Equal(second) {
		t.Fatalf("NextAfter(mid-week) = %s, want %s", got.Format(time.RFC3339), second.Format(time.RFC3339))
	}

	// Local year differs from UTC year at 2025-12-31T23:45 in America/Los_Angeles (2026-01-01T07:45Z).
	la, err := flow.NewScheduleCalendar("weekly", "America/Los_Angeles", "2025-12-31T23:45")
	if err != nil {
		t.Fatalf("NewScheduleCalendar LA cross-year failed: %v", err)
	}
	laFirst := la.NextAfter(time.Time{})
	if got := laFirst.Format(time.RFC3339); got != "2026-01-01T07:45:00Z" {
		t.Fatalf("LA first = %s, want 2026-01-01T07:45:00Z", got)
	}
	laSecond := la.NextAfter(laFirst)
	if got := laSecond.Format(time.RFC3339); got != "2026-01-08T07:45:00Z" {
		t.Fatalf("LA second = %s, want 2026-01-08T07:45:00Z", got)
	}

	// Leap-year February crossing (2028-02-24 Thursday -> 2028-03-02 Thursday, and 2028-02-29 Tuesday -> 2028-03-07 Tuesday).
	leap, err := flow.NewScheduleCalendar("weekly", "Asia/Shanghai", "2028-02-24T08:30")
	if err != nil {
		t.Fatal(err)
	}
	leapFirst := leap.NextAfter(time.Time{})
	if got := leap.NextAfter(leapFirst).Format(time.RFC3339); got != "2028-03-02T00:30:00Z" {
		t.Fatalf("leap crossing = %s, want 2028-03-02T00:30:00Z", got)
	}
	leapDay, err := flow.NewScheduleCalendar("weekly", "Asia/Shanghai", "2028-02-29T08:30")
	if err != nil {
		t.Fatal(err)
	}
	if got := leapDay.NextAfter(leapDay.NextAfter(time.Time{})).Format(time.RFC3339); got != "2028-03-07T00:30:00Z" {
		t.Fatalf("leap day +1w = %s, want 2028-03-07T00:30:00Z", got)
	}

	// Upper year boundary (9998-12-28 -> next week in 9999 returns zero time cleanly).
	maxCal, err := flow.NewScheduleCalendar("weekly", "UTC", "9998-12-28T10:00")
	if err != nil {
		t.Fatal(err)
	}
	maxFirst := maxCal.NextAfter(time.Time{})
	if got := maxFirst.Format(time.RFC3339); got != "9998-12-28T10:00:00Z" {
		t.Fatalf("maxFirst = %s, want 9998-12-28T10:00:00Z", got)
	}
	if got := maxCal.NextAfter(maxFirst); !got.IsZero() {
		t.Fatalf("expected zero time past year 9998, got %s", got.Format(time.RFC3339))
	}
}

func TestScheduleCalendarWeeklyDST(t *testing.T) {
	// 1. Local calendar across spring-forward: Monday 09:00 repeats after 167h (not fixed 168h).
	springWall, err := flow.NewScheduleCalendar("weekly", "America/New_York", "2025-03-03T09:00")
	if err != nil {
		t.Fatal(err)
	}
	w0 := springWall.NextAfter(time.Time{})
	w1 := springWall.NextAfter(w0)
	if w0.Format(time.RFC3339) != "2025-03-03T14:00:00Z" || w1.Format(time.RFC3339) != "2025-03-10T13:00:00Z" {
		t.Fatalf("spring-forward Monday 09:00: w0=%s w1=%s", w0.Format(time.RFC3339), w1.Format(time.RFC3339))
	}
	if w1.Sub(w0) != 167*time.Hour {
		t.Fatalf("spring-forward interval = %v, want 167h", w1.Sub(w0))
	}

	// 2. Local calendar across fall-back: Monday 09:00 repeats after 169h (not fixed 168h).
	fallWall, err := flow.NewScheduleCalendar("weekly", "America/New_York", "2025-10-27T09:00")
	if err != nil {
		t.Fatal(err)
	}
	f0 := fallWall.NextAfter(time.Time{})
	f1 := fallWall.NextAfter(f0)
	if f0.Format(time.RFC3339) != "2025-10-27T13:00:00Z" || f1.Format(time.RFC3339) != "2025-11-03T14:00:00Z" {
		t.Fatalf("fall-back Monday 09:00: f0=%s f1=%s", f0.Format(time.RFC3339), f1.Format(time.RFC3339))
	}
	if f1.Sub(f0) != 169*time.Hour {
		t.Fatalf("fall-back interval = %v, want 169h", f1.Sub(f0))
	}

	// 3. Spring-forward gap on target weekday skips that week (2025-03-09 02:30 nonexistent).
	gapCal, err := flow.NewScheduleCalendar("weekly", "America/New_York", "2025-03-02T02:30")
	if err != nil {
		t.Fatal(err)
	}
	g0 := gapCal.NextAfter(time.Time{})
	gNext := gapCal.NextAfter(g0)
	if g0.Format(time.RFC3339) != "2025-03-02T07:30:00Z" || gNext.Format(time.RFC3339) != "2025-03-16T06:30:00Z" {
		t.Fatalf("spring gap week not skipped: g0=%s gNext=%s", g0.Format(time.RFC3339), gNext.Format(time.RFC3339))
	}
	// Starting directly on the gap Sunday skips week 0 and starts on the following Sunday.
	gapStart, err := flow.NewScheduleCalendar("weekly", "America/New_York", "2025-03-09T02:30")
	if err != nil {
		t.Fatalf("weekly on spring gap day must be accepted and skip that week: %v", err)
	}
	if got := gapStart.NextAfter(time.Time{}).Format(time.RFC3339); got != "2025-03-16T06:30:00Z" {
		t.Fatalf("gapStart first = %s, want 2025-03-16T06:30:00Z", got)
	}

	// 4. Fall-back overlap fires once at its earliest instant (EDT 05:30Z), never twice (EST 06:30Z).
	overlapCal, err := flow.NewScheduleCalendar("weekly", "America/New_York", "2025-10-26T01:30")
	if err != nil {
		t.Fatal(err)
	}
	o0 := overlapCal.NextAfter(time.Time{})
	o1 := overlapCal.NextAfter(o0)
	o2 := overlapCal.NextAfter(o1)
	if o0.Format(time.RFC3339) != "2025-10-26T05:30:00Z" ||
		o1.Format(time.RFC3339) != "2025-11-02T05:30:00Z" ||
		o2.Format(time.RFC3339) != "2025-11-09T06:30:00Z" {
		t.Fatalf("fall overlap weekly sequence wrong: o0=%s o1=%s o2=%s",
			o0.Format(time.RFC3339), o1.Format(time.RFC3339), o2.Format(time.RFC3339))
	}
	// Even probing between the first 01:30 (05:30Z) and second 01:30 (06:30Z) must advance to Nov 9.
	betweenOverlap := time.Date(2025, 11, 2, 6, 0, 0, 0, time.UTC)
	if got := overlapCal.NextAfter(betweenOverlap); !got.Equal(o2) {
		t.Fatalf("NextAfter(between overlap) = %s, want %s", got.Format(time.RFC3339), o2.Format(time.RFC3339))
	}
	overlapStart, err := flow.NewScheduleCalendar("weekly", "America/New_York", "2025-11-02T01:30")
	if err != nil {
		t.Fatal(err)
	}
	osFirst := overlapStart.NextAfter(time.Time{})
	if osFirst.Format(time.RFC3339) != "2025-11-02T05:30:00Z" || overlapStart.NextAfter(osFirst).Format(time.RFC3339) != "2025-11-09T06:30:00Z" {
		t.Fatalf("overlapStart sequence wrong: first=%s next=%s", osFirst.Format(time.RFC3339), overlapStart.NextAfter(osFirst).Format(time.RFC3339))
	}
}

func TestScheduleWeeklyMisfireWindow(t *testing.T) {
	c, err := flow.NewScheduleCalendar("weekly", "Asia/Tokyo", "2028-01-01T10:00")
	if err != nil {
		t.Fatal(err)
	}
	first := c.NextAfter(time.Time{})
	week2 := first.AddDate(0, 0, 14)
	week3 := first.AddDate(0, 0, 21)
	week4 := first.AddDate(0, 0, 28)

	// Not yet due returns zero decision.
	if got := c.Due(first, first.Add(-time.Second), "latest"); !got.Eligible.IsZero() || !got.SkippedThrough.IsZero() || !got.Next.IsZero() {
		t.Fatalf("expected zero due before next, got %+v", got)
	}

	for _, tc := range []struct {
		name     string
		now      time.Time
		policy   string
		eligible time.Time
		through  time.Time
		next     time.Time
	}{
		{"single week on time", first, "skip", first, time.Time{}, first.AddDate(0, 0, 7)},
		{"single week missed skip", first.Add(time.Minute + time.Second), "skip", time.Time{}, first, first.AddDate(0, 0, 7)},
		{"multi-week grace inclusive", week3.Add(time.Minute), "skip", week3, week2, week4},
		{"multi-week all missed", week3.Add(time.Minute + time.Second), "skip", time.Time{}, week3, week4},
		{"multi-week coalesced latest", week3.Add(3 * time.Hour), "latest", week3, week2, week4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := c.Due(first, tc.now, tc.policy)
			if !got.Eligible.Equal(tc.eligible) || !got.SkippedThrough.Equal(tc.through) || !got.Next.Equal(tc.next) {
				t.Fatalf("due=%+v want eligible=%s through=%s next=%s",
					got, tc.eligible.Format(time.RFC3339), tc.through.Format(time.RFC3339), tc.next.Format(time.RFC3339))
			}
		})
	}

	// Multi-week misfire across a DST spring-forward gap week skips the nonexistent week in skippedThrough.
	dstCal, err := flow.NewScheduleCalendar("weekly", "America/New_York", "2025-03-02T02:30")
	if err != nil {
		t.Fatal(err)
	}
	dstW0 := dstCal.NextAfter(time.Time{}) // 2025-03-02T07:30:00Z
	dstW2 := dstCal.NextAfter(dstW0)       // 2025-03-16T06:30:00Z (Mar 9 skipped)
	dstW3 := dstCal.NextAfter(dstW2)       // 2025-03-23T06:30:00Z
	gotLatest := dstCal.Due(dstW0, dstW2.Add(2*time.Hour), "latest")
	if !gotLatest.Eligible.Equal(dstW2) || !gotLatest.SkippedThrough.Equal(dstW0) || !gotLatest.Next.Equal(dstW3) {
		t.Fatalf("DST gap misfire latest=%+v want eligible=%s through=%s next=%s",
			gotLatest, dstW2.Format(time.RFC3339), dstW0.Format(time.RFC3339), dstW3.Format(time.RFC3339))
	}
	gotSkip := dstCal.Due(dstW0, dstW2.Add(time.Minute+time.Second), "skip")
	if !gotSkip.Eligible.IsZero() || !gotSkip.SkippedThrough.Equal(dstW2) || !gotSkip.Next.Equal(dstW3) {
		t.Fatalf("DST gap misfire skip=%+v want eligible=0 through=%s next=%s",
			gotSkip, dstW2.Format(time.RFC3339), dstW3.Format(time.RFC3339))
	}
}

func TestScheduleCalendarValidationAndOnce(t *testing.T) {
	// Invalid kind, timezone, and localStart boundaries must remain rejected.
	for _, tc := range []struct {
		name, kind, tz, localStart string
	}{
		{"empty kind", "", "Asia/Shanghai", "2026-01-01T09:00"},
		{"unsupported kind monthly", "monthly", "Asia/Shanghai", "2026-01-01T09:00"},
		{"uppercase kind", "WEEKLY", "Asia/Shanghai", "2026-01-01T09:00"},
		{"empty timezone", "weekly", "", "2026-01-01T09:00"},
		{"local timezone", "weekly", "Local", "2026-01-01T09:00"},
		{"unknown timezone", "weekly", "Mars/Olympus", "2026-01-01T09:00"},
		{"overlong timezone", "weekly", strings.Repeat("a", 101), "2026-01-01T09:00"},
		{"empty localStart", "weekly", "Asia/Shanghai", ""},
		{"space separator", "weekly", "Asia/Shanghai", "2026-01-01 09:00"},
		{"seconds not allowed", "weekly", "Asia/Shanghai", "2026-01-01T09:00:00"},
		{"invalid calendar day", "weekly", "Asia/Shanghai", "2025-02-29T09:00"},
		{"year below 2000", "weekly", "Asia/Shanghai", "1999-12-31T23:59"},
		{"year above 9998", "weekly", "Asia/Shanghai", "9999-01-01T00:00"},
		{"once on DST gap", "once", "America/New_York", "2025-03-09T02:30"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := flow.NewScheduleCalendar(tc.kind, tc.tz, tc.localStart); err == nil {
				t.Fatalf("expected error for (%q, %q, %q)", tc.kind, tc.tz, tc.localStart)
			}
		})
	}

	// Preserve once semantics: single fire, no subsequent run, grace/skip/latest consistent.
	onceCal, err := flow.NewScheduleCalendar("once", "Asia/Shanghai", "2026-05-01T10:30")
	if err != nil {
		t.Fatal(err)
	}
	onceFirst := onceCal.NextAfter(time.Time{})
	if onceFirst.Format(time.RFC3339) != "2026-05-01T02:30:00Z" || !onceCal.NextAfter(onceFirst).IsZero() {
		t.Fatalf("once schedule wrong: first=%s next=%s", onceFirst.Format(time.RFC3339), onceCal.NextAfter(onceFirst).Format(time.RFC3339))
	}
	if got := onceCal.Due(onceFirst, onceFirst.Add(time.Minute), "skip"); !got.Eligible.Equal(onceFirst) || !got.SkippedThrough.IsZero() || !got.Next.IsZero() {
		t.Fatalf("once grace inclusive=%+v", got)
	}
	if got := onceCal.Due(onceFirst, onceFirst.Add(time.Minute+time.Second), "skip"); !got.Eligible.IsZero() || !got.SkippedThrough.Equal(onceFirst) || !got.Next.IsZero() {
		t.Fatalf("once missed skip=%+v", got)
	}
	if got := onceCal.Due(onceFirst, onceFirst.Add(2*time.Hour), "latest"); !got.Eligible.Equal(onceFirst) || !got.SkippedThrough.IsZero() || !got.Next.IsZero() {
		t.Fatalf("once missed latest=%+v", got)
	}
}

func TestScheduleCivilTimeChanges(t *testing.T) {
	for _, tc := range []struct{ zone, start, first, next string }{
		// The clock moves by half an hour in both directions on Lord Howe Island.
		{"Australia/Lord_Howe", "2025-04-06T01:45", "2025-04-05T14:45:00Z", "2025-04-06T15:15:00Z"},
		{"Australia/Lord_Howe", "2025-10-05T02:15", "2025-10-05T15:15:00Z", "2025-10-06T15:15:00Z"},
		// Samoa skipped 30 December 2011 when it moved across the date line.
		{"Pacific/Apia", "2011-12-29T08:00", "2011-12-29T18:00:00Z", "2011-12-30T18:00:00Z"},
		{"America/New_York", "2040-12-31T23:30", "2041-01-01T04:30:00Z", "2041-01-02T04:30:00Z"},
	} {
		c, err := flow.NewScheduleCalendar("daily", tc.zone, tc.start)
		if err != nil {
			t.Fatal(err)
		}
		first := c.NextAfter(time.Time{})
		next := c.NextAfter(first)
		d := c.Due(first, next, "latest")
		if first.Format(time.RFC3339) != tc.first || next.Format(time.RFC3339) != tc.next || !d.Eligible.Equal(next) || !d.SkippedThrough.Equal(first) || !d.Next.After(next) {
			t.Errorf("%s %s first=%v next=%v due=%+v", tc.zone, tc.start, first, next, d)
		}
	}
}

func BenchmarkScheduleDue(b *testing.B) {
	c, err := flow.NewScheduleCalendar("daily", "America/New_York", "2025-03-07T02:30")
	if err != nil {
		b.Fatal(err)
	}
	first := c.NextAfter(time.Time{})
	now := first.AddDate(0, 0, 3)
	b.ReportAllocs()
	for b.Loop() {
		c.Due(first, now, "latest")
	}
}
