package flow

import (
	"time"
	_ "time/tzdata"

	"hiops/internal/httpx"
	"hiops/internal/release"
)

const ScheduleLocalLayout = "2006-01-02T15:04"
const scheduleGrace = time.Minute

type ScheduleCalendar struct {
	kind  string
	start time.Time
	zone  *time.Location
}

func parseScheduleCalendar(kind, timezone, localStart string, fe *httpx.FieldErrors) ScheduleCalendar {
	if kind != "once" && kind != "daily" && kind != "weekly" {
		fe.Add("kind", "计划规则应为执行一次、每日执行或每周执行")
	}
	var zone *time.Location
	if !release.ValidReleaseText(timezone, 100) || timezone == "Local" {
		fe.Add("timezone", "请输入明确的 IANA 时区，例如 Asia/Shanghai")
	} else {
		loaded, err := time.LoadLocation(timezone)
		if err != nil {
			fe.Add("timezone", "时区无法识别")
		} else {
			zone = loaded
		}
	}
	start, err := time.Parse(ScheduleLocalLayout, localStart)
	startValid := err == nil && start.Format(ScheduleLocalLayout) == localStart && start.Year() >= 2000 && start.Year() <= 9998
	if !startValid {
		fe.Add("localStart", "请输入有效的当地时间，精确到分钟")
		return ScheduleCalendar{}
	}
	if zone == nil {
		return ScheduleCalendar{}
	}
	c := ScheduleCalendar{kind: kind, start: start, zone: zone}
	if kind == "once" && c.slot(start).IsZero() {
		fe.Add("localStart", "当地时间不存在，请调整夏令时切换日的时间")
		return ScheduleCalendar{}
	}
	return c
}

func NewScheduleCalendar(kind, timezone, localStart string) (ScheduleCalendar, error) {
	var fe httpx.FieldErrors
	c := parseScheduleCalendar(kind, timezone, localStart, &fe)
	if fe.Any() {
		return ScheduleCalendar{}, fe.ReleaseError()
	}
	return c, nil
}

func civilDay(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// slot finds the earliest instant with this wall time. Enumerating timezone intervals
// avoids time.Date's unspecified choice at a daylight-saving overlap.
func (c ScheduleCalendar) slot(day time.Time) time.Time {
	wall := civilDay(day).Add(time.Duration(c.start.Hour())*time.Hour + time.Duration(c.start.Minute())*time.Minute)
	var earliest time.Time
	end := wall.Add(26 * time.Hour)
	for sample := wall.Add(-26 * time.Hour); sample.Before(end); {
		local := sample.In(c.zone)
		_, offset := local.Zone()
		candidate := wall.Add(-time.Duration(offset) * time.Second)
		// A candidate maps back to the requested wall time exactly when
		// its real offset matches the one used to compute it.
		_, actual := candidate.In(c.zone).Zone()
		_, boundary := local.ZoneBounds()
		if actual == offset &&
			(earliest.IsZero() || candidate.Before(earliest)) {
			earliest = candidate
		}
		if boundary.IsZero() || !boundary.After(sample) {
			break
		}
		sample = boundary
	}
	return earliest
}

func (c ScheduleCalendar) stepDays() int {
	if c.kind == "weekly" {
		return 7
	}
	return 1
}

// NextAfter finds the first scheduled instant strictly after t. Zero selects the first slot.
func (c ScheduleCalendar) NextAfter(t time.Time) time.Time {
	if c.kind == "once" {
		slot := c.slot(c.start)
		if !slot.IsZero() && slot.After(t) {
			return slot
		}
		return time.Time{}
	}
	first := civilDay(c.start)
	step := c.stepDays()
	d := first
	if !t.IsZero() {
		d = civilDay(t.In(c.zone)).AddDate(0, 0, -1)
		if d.Before(first) {
			d = first
		} else if step == 7 {
			delta := (int(first.Weekday()) - int(d.Weekday()) + 7) % 7
			d = d.AddDate(0, 0, delta)
		}
	}
	for d.Year() <= 9998 {
		if slot := c.slot(d); !slot.IsZero() && slot.After(t) {
			return slot
		}
		d = d.AddDate(0, 0, step)
	}
	return time.Time{}
}

// lastAt finds the most recent slot of a repeating schedule.
func (c ScheduleCalendar) lastAt(t time.Time) time.Time {
	first := civilDay(c.start)
	step := c.stepDays()
	d := civilDay(t.In(c.zone)).AddDate(0, 0, 1)
	maxDay := time.Date(9998, 12, 31, 0, 0, 0, 0, time.UTC)
	if d.After(maxDay) {
		d = maxDay
	}
	if step == 7 {
		delta := (int(d.Weekday()) - int(first.Weekday()) + 7) % 7
		d = d.AddDate(0, 0, -delta)
	}
	for !d.Before(first) {
		if slot := c.slot(d); !slot.IsZero() && !slot.After(t) {
			return slot
		}
		d = d.AddDate(0, 0, -step)
	}
	return time.Time{}
}

type ScheduleDue struct {
	Eligible, SkippedThrough, Next time.Time
}

// Due chooses at most one occurrence, keeping the last skipped slot for the history.
func (c ScheduleCalendar) Due(next, now time.Time, policy string) ScheduleDue {
	var d ScheduleDue
	if next.IsZero() || next.After(now) {
		return d
	}
	latest := next
	if c.kind != "once" {
		if last := c.lastAt(now); last.After(next) {
			latest = last
		}
		d.Next = c.NextAfter(now)
	}
	if policy == "skip" && now.Sub(latest) > scheduleGrace {
		d.SkippedThrough = latest
		return d
	}
	d.Eligible = latest
	if latest.After(next) {
		d.SkippedThrough = c.lastAt(latest.Add(-time.Nanosecond))
		if d.SkippedThrough.Before(next) {
			d.SkippedThrough = next
		}
	}
	return d
}
