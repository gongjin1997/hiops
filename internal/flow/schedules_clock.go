package flow

import (
	"time"
	_ "time/tzdata"

	"hiops/internal/httpx"
	"hiops/internal/release"
)

const scheduleLocalLayout = "2006-01-02T15:04"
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
	start, err := time.Parse(scheduleLocalLayout, localStart)
	startValid := err == nil && start.Format(scheduleLocalLayout) == localStart && start.Year() >= 2000 && start.Year() <= 9998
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
		return ScheduleCalendar{}, scheduleFieldsError(fe)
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
		candidateLocal := candidate.In(c.zone)
		_, boundary := local.ZoneBounds()
		if candidateLocal.Second() == 0 && candidateLocal.Format(scheduleLocalLayout) == wall.Format(scheduleLocalLayout) &&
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

func (c ScheduleCalendar) nextAfter(t time.Time) time.Time {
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

func (c ScheduleCalendar) lastAt(t time.Time) time.Time {
	if c.kind == "once" {
		slot := c.slot(c.start)
		if !slot.IsZero() && !slot.After(t) {
			return slot
		}
		return time.Time{}
	}
	if t.IsZero() {
		return time.Time{}
	}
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

type scheduleDue struct {
	eligible, skippedThrough, next time.Time
}

func (c ScheduleCalendar) due(next, now time.Time, policy string) scheduleDue {
	var d scheduleDue
	if next.IsZero() || next.After(now) {
		return d
	}
	latest := c.lastAt(now)
	if latest.Before(next) {
		latest = next
	}
	d.next = c.nextAfter(now)
	if policy == "skip" && now.Sub(latest) > scheduleGrace {
		d.skippedThrough = latest
		return d
	}
	d.eligible = latest
	if latest.After(next) {
		d.skippedThrough = c.lastAt(latest.Add(-time.Nanosecond))
		if d.skippedThrough.Before(next) {
			d.skippedThrough = next
		}
	}
	return d
}
